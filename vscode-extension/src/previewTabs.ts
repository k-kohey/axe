import { randomBytes } from "node:crypto";
import * as path from "node:path";
import { isDeepStrictEqual } from "node:util";
import * as vscode from "vscode";
import {
	type AxeServer,
	type OutputChannel,
	RefusedError,
	type ServerListener,
} from "./axeServer";
import { UserActionPendingError } from "./binaryResolver";
import type { Preview } from "./generated/preview";

const viewType = "axe.simulatorPreview";

/** Each page keeps one connection for events, of the six that Chromium opens to a server. The pages need one to send. */
const maxTabs = 5;

/** Whether a tab of VS Code shows a preview. */
export function isPreviewTab({ input }: vscode.Tab): boolean {
	return (
		input instanceof vscode.TabInputWebview && input.viewType.endsWith(viewType) // after a prefix of VS Code
	);
}

/** A tab with the page of axe, which shows one preview. */
interface Tab {
	readonly panel: vscode.WebviewPanel;
	/** The file that it shows, or is about to. */
	file: string;
	/** The file that axe has been asked for last. */
	asked?: string;
	isAsking: boolean;
	/** The ID of its preview, once axe has created that. */
	id?: string;
	/** The preview in the last event. One from before its creation can come after the answer. */
	reported?: Preview;
	/** Its first device, which the user can change on the page. */
	device?: Device;
	/** Whether its group has been locked. The user can have unlocked it since. */
	wasLocked?: boolean;
}

type Device = Pick<Preview, "deviceType" | "runtime">;

export interface StatusBarLike {
	showRunning(fileName: string): void;
	showError(): void;
	hide(): void;
}

export interface Axe {
	/** Finds the executable. That can take minutes, if the user has to install it first. */
	find(): Promise<string>;
	start(executablePath: string, listener: ServerListener): AxeServer;
}

/** The tabs with previews. axe runs as long as there is one. */
export class PreviewTabs {
	/** The one that was used last is at the end. */
	private tabs: Tab[] = [];
	private server?: Promise<AxeServer>;
	/** What axe has reported last. */
	private previews: Preview[] = [];
	/** The device that the user has chosen on the page, for when they open a tab again. */
	private chosenDevice?: Device;
	/** VS Code does not tell a panel that it is active if it has been from the start. */
	private readonly groupListeners = [
		vscode.window.tabGroups.onDidChangeTabGroups(() => this.lockGroup()),
		vscode.window.tabGroups.onDidChangeTabs((event) => this.tabsChanged(event)),
	];

	constructor(
		private readonly axe: Axe,
		private readonly statusBar: StatusBarLike,
		private readonly output: OutputChannel,
	) {}

	/** The tab for commands and for the files that the user opens: the one that was used last. */
	private get current(): Tab | undefined {
		return this.tabs.at(-1);
	}

	/** The file in the tab that was used last. */
	get file(): string | undefined {
		return this.current?.file;
	}

	/** Whether the user is in a tab with a preview. VS Code says at first that every new tab is active. */
	get isActive(): boolean {
		const isInEditor = vscode.window.activeTextEditor !== undefined;
		return !isInEditor && (this.current?.panel.active ?? false);
	}

	/** Shows a file in another tab, next to the current one. */
	open(file: string): void {
		if (this.tabs.length === maxTabs) {
			const message = `axe: ${maxTabs} previews are open, and VS Code cannot show more. Close one first.`;
			void vscode.window.showWarningMessage(message);
			return;
		}
		const column = this.current?.panel.viewColumn;
		const viewColumn = column ? column + 1 : vscode.ViewColumn.Beside;
		const panel = vscode.window.createWebviewPanel(
			viewType,
			`Preview ${path.basename(file)}`,
			// Who is in another tab with a preview goes on to this one. Otherwise VS Code would not tell when they use the other
			// one again.
			{ viewColumn, preserveFocus: !this.isActive },
			// Otherwise a tab would load the page again when it comes to the front, with the device in another size.
			{
				enableScripts: true,
				retainContextWhenHidden: true,
				localResourceRoots: [],
			},
		);
		panel.webview.html = "Starting axe…";
		const tab: Tab = { panel, file, isAsking: false };
		panel.onDidDispose(() => this.closed(tab));
		// The only message: the user pastes.
		panel.webview.onDidReceiveMessage(async () => {
			const text = await vscode.env.clipboard.readText();
			if (this.tabs.includes(tab)) void panel.webview.postMessage(text);
		});
		panel.onDidChangeViewState(() => {
			if (panel.active) this.use(tab);
			this.lockGroup();
		});
		this.tabs.push(tab);
		this.update();
		void this.ask(tab);
	}

	/** Shows a file in the tab that has it, else in the one that was used last, else in a new one. */
	show(file: string, { overEditor = false } = {}): void {
		const tab = this.find(file) ?? this.current;
		if (!tab) {
			this.open(file);
			return;
		}
		// Another file starts one that has stopped, too.
		const hasStopped = tab.reported?.phase === "stopped";
		if (hasStopped && tab.file === file) this.send(tab, "rebuild");
		// What the user has put over the current tab stays when they only come back to its file.
		const isCurrent = tab === this.current && tab.file === file;
		tab.file = file;
		this.use(tab);
		if (!isCurrent || overEditor) this.bringToFront(tab, overEditor);
		void this.ask(tab);
	}

	/** Goes on to the tab that shows a file, if there is another one. */
	select(file: string): void {
		const tab = this.find(file);
		if (!tab || tab === this.current) return;
		this.use(tab);
		this.bringToFront(tab, false);
	}

	/** Goes on to the next #Preview of the file. */
	next(): void {
		this.send(this.current, "next");
	}

	/** Builds the app again and starts it, also after an error. */
	rebuild(): void {
		this.send(this.current, "rebuild");
	}

	dispose(): void {
		for (const listener of this.groupListeners) listener.dispose();
		this.closeAll();
	}

	/** Of several tabs with the file, returns the one that was used last. */
	private find(file: string): Tab | undefined {
		return this.tabs.filter((tab) => tab.file === file).at(-1);
	}

	private use(tab: Tab): void {
		this.tabs = [...this.tabs.filter((other) => other !== tab), tab];
		this.update();
	}

	/** Makes a tab visible, but covers the editor in which the user is only if they want that. */
	private bringToFront({ panel }: Tab, overEditor: boolean): void {
		const column = vscode.window.activeTextEditor?.viewColumn;
		if (!panel.visible && (overEditor || panel.viewColumn !== column)) {
			panel.reveal(undefined, true);
		}
	}

	/**
	 * Keeps the files that the user opens next out of the group where they are, if it has only previews. VS Code would open
	 * them there, over the preview. This happens once: the user can unlock the group.
	 *
	 * A default for the setting "workbench.editor.autoLockGroups" would be simpler. But that of an extension replaces those
	 * of VS Code, which lock the groups of terminals, for example (at least up to 1.151).
	 *
	 * The command has no parameter for the group. It locks another one if the user leaves this one within milliseconds. VS
	 * Code 1.85 ignores it for the only group, where files can still cover a preview.
	 */
	private lockGroup(): void {
		const { all, activeTabGroup } = vscode.window.tabGroups;
		const tabsIn = ({ viewColumn }: vscode.TabGroup) =>
			this.tabs.filter(({ panel }) => panel.viewColumn === viewColumn);
		// After a change, VS Code tells about the groups first, and then about one panel after the other.
		const isComplete = all.every(
			(group) =>
				tabsIn(group).length === group.tabs.filter(isPreviewTab).length,
		);
		if (!isComplete || !activeTabGroup.tabs.every(isPreviewTab)) return;
		const tabs = tabsIn(activeTabGroup);
		const isNew = tabs.length > 0 && !tabs.some((tab) => tab.wasLocked);
		for (const tab of tabs) tab.wasLocked = true;
		if (isNew) runInGroup("lock");
	}

	private tabsChanged({ opened, closed }: vscode.TabChangeEvent): void {
		// A tab that the user moves to another group opens there, too.
		const labels = opened.filter(isPreviewTab).map(({ label }) => label);
		for (const tab of this.tabs) {
			if (labels.includes(tab.panel.title)) tab.wasLocked = false;
		}
		// VS Code keeps the last group, and its lock. Then the next file would open beside the empty group. A group where the
		// user is not stays locked, if it stays at all: with a file that they have put into it, or because of the setting
		// "workbench.editor.closeEmptyGroups".
		const { activeTabGroup } = vscode.window.tabGroups;
		if (closed.some(isPreviewTab) && activeTabGroup.tabs.length === 0) {
			runInGroup("unlock");
		}
		this.lockGroup();
	}

	private update(): void {
		if (this.file) this.statusBar.showRunning(path.basename(this.file));
		else this.statusBar.hide();
	}

	private start(): Promise<AxeServer> {
		const isUsed = () => server === this.server;
		const server = this.axe.find().then((executablePath) => {
			if (!isUsed()) throw new Error("nobody needs axe anymore");
			return this.axe.start(executablePath, {
				onPreviews: (previews) => {
					if (isUsed()) this.report(previews);
				},
				onEnd: (failure) => {
					if (!isUsed()) return;
					const output = 'See the output "SwiftUI Preview with axe"';
					this.fail(`axe stopped: ${failure}. ${output}.`);
				},
			});
		});
		server.catch((err) => {
			if (!isUsed()) return;
			if (err instanceof UserActionPendingError) this.closeAll();
			else this.fail(`Failed to start axe: ${err.message}`);
		});
		return server;
	}

	/** Gives up after axe has failed. Its page would not work anymore. */
	private fail(message: string): void {
		this.closeAll();
		this.statusBar.showError();
		void vscode.window.showErrorMessage(message);
	}

	/** Asks axe for the file of a tab, and for the next one if that changes in the meantime. */
	private async ask(tab: Tab): Promise<void> {
		if (tab.isAsking) return;
		tab.isAsking = true;
		this.server ??= this.start();
		try {
			const axe = await this.server;
			await axe.url; // until then, the user can still choose another file, or close the tab
			while (this.tabs.includes(tab) && tab.asked !== tab.file) {
				await this.askOnce(tab, axe);
			}
		} catch {
			// axe has not started. That has closed the tab.
		} finally {
			tab.isAsking = false;
		}
	}

	private async askOnce(tab: Tab, axe: AxeServer): Promise<void> {
		const { server } = this;
		const { file } = tab;
		try {
			if (tab.id) {
				await axe.request("PATCH", `previews/${tab.id}`, { file });
			} else {
				await this.create(tab, axe);
			}
			tab.asked = file;
		} catch (err) {
			if (server !== this.server) return; // axe has ended
			this.complain(err);
			const isLast = tab.file === file; // else the user wants another one by now
			if (tab.asked && isLast) {
				tab.file = tab.asked;
				this.update();
			} else if (!tab.asked && (isLast || tab.id)) {
				tab.panel.dispose(); // there is nothing to see: no preview, or no page for it
			}
		}
	}

	private async create(tab: Tab, axe: AxeServer): Promise<void> {
		// Without a device, axe takes the simulator that the user prefers. Who opens another tab can want another device.
		const device = this.tabs.length === 1 ? this.chosenDevice : undefined;
		const request = { file: tab.file, ...device };
		const answer = await axe.request("POST", "previews", request);
		tab.id = (answer as Preview).id;
		if (!this.tabs.includes(tab)) {
			await axe.request("DELETE", `previews/${tab.id}`);
			return;
		}
		this.report(this.previews); // the event can come before the answer
		await this.load(tab, axe);
	}

	/** Shows the page of axe in a tab. */
	private async load(tab: Tab, axe: AxeServer): Promise<void> {
		// The editor can be on another computer than axe (Remote - SSH). Not every kind of connection keeps a query.
		const address = vscode.Uri.parse(await axe.url);
		const external = await vscode.env.asExternalUri(address);
		const page = new URL(external.toString(true));
		page.searchParams.set("preview", String(tab.id));
		if (this.tabs.includes(tab)) tab.panel.webview.html = pageHtml(page);
	}

	private report(previews: Preview[]): void {
		this.previews = previews;
		for (const tab of [...this.tabs]) {
			const preview = previews.find(({ id }) => id === tab.id);
			if (preview) {
				tab.reported = preview;
				// Without one, axe has not chosen it yet, or cannot.
				if (preview.deviceType || preview.phase === "stopped") {
					tab.device ??= deviceOf(preview);
				}
				// The user can choose another file on the page, too.
				if (!tab.isAsking) tab.file = tab.asked = preview.file;
				const { file, deviceName } = preview;
				const device = deviceName && ` (${deviceName})`;
				tab.panel.title = `Preview ${path.basename(file)}${device}`;
			} else if (tab.reported) {
				tab.panel.dispose(); // another client has closed the preview
			}
		}
		this.update();
	}

	/** The user or this class has closed a tab. */
	private closed(tab: Tab): void {
		if (!this.tabs.includes(tab)) return;
		this.tabs = this.tabs.filter((other) => other !== tab);
		if (this.tabs.length === 0) {
			const device = tab.reported && deviceOf(tab.reported);
			if (tab.device && !isDeepStrictEqual(tab.device, device)) {
				this.chosenDevice = device;
			}
			this.closeAll();
		} else if (tab.id) {
			void this.request("DELETE", `previews/${tab.id}`);
		}
		this.update();
	}

	/** Ends axe and closes all tabs. */
	private closeAll(): void {
		const { server, tabs } = this;
		this.server = undefined;
		this.tabs = [];
		this.previews = [];
		server?.then(
			(axe) => axe.stop(),
			() => {}, // it has not started
		);
		for (const { panel } of tabs) panel.dispose();
		this.update();
	}

	private send(tab: Tab | undefined, action: string): void {
		if (tab?.id) void this.request("POST", `previews/${tab.id}/${action}`);
	}

	private async request(method: string, path: string): Promise<void> {
		const { server } = this;
		try {
			await (await server)?.request(method, path);
		} catch (err) {
			if (server === this.server) this.complain(err);
		}
	}

	private complain(err: unknown): void {
		const { message } = err as Error;
		this.output.appendLine(`[axe] ${message}`);
		// The preview can have just ended, or another client has closed it. Or axe is busy.
		if (err instanceof RefusedError && [404, 409, 503].includes(err.status)) {
			return;
		}
		void vscode.window.showErrorMessage(`axe: ${message}`);
	}
}

/** Locks or unlocks the group where the user is. */
const runInGroup = (action: "lock" | "unlock") =>
	void vscode.commands.executeCommand(`workbench.action.${action}EditorGroup`);

const deviceOf = ({ deviceType, runtime }: Preview): Device => ({
	deviceType,
	runtime,
});

/**
 * The content of a tab: the page of axe, its colors, and its keys. VS Code does not get keys from a frame, so its shortcuts
 * would not work while the focus is there. Nor does it paste there reliably (at least up to 1.151).
 */
function pageHtml(url: URL): string {
	const nonce = randomBytes(16).toString("hex");
	return `<!DOCTYPE html>
<html lang="en">
<head>
	<meta http-equiv="Content-Security-Policy" content="default-src 'none'; frame-src ${url.origin}; style-src 'nonce-${nonce}'; script-src 'nonce-${nonce}'">
	<style nonce="${nonce}">
		/* After Cmd-A, VS Code would select the frame, and then copy that over what the page has copied. */
		html, body { height: 100%; margin: 0; padding: 0; user-select: none; }
		iframe { display: block; width: 100%; height: 100%; border: 0; }
	</style>
</head>
<body>
	<iframe title="axe Preview"></iframe>
	<script nonce="${nonce}">
		const frame = document.querySelector("iframe");
		const showColors = () => {
			const isLight = /vscode-(high-contrast-)?light/.test(document.body.className);
			const src = ${JSON.stringify(url.href)} + (isLight ? "#light" : "#dark");
			if (frame.src !== src) frame.src = src; // another fragment does not load the page again
		};
		showColors();
		new MutationObserver(showColors).observe(document.body, { attributeFilter: ["class"] });
		// VS Code gives the focus to this page, whose keys nobody gets. During the event, Chromium would not pass it on.
		window.addEventListener("focus", () => setTimeout(() => frame.contentWindow.focus()));
		const extension = acquireVsCodeApi();
		window.addEventListener("message", ({ source, data }) => {
			if (source === frame.contentWindow) {
				window.dispatchEvent(new KeyboardEvent(data.type, data));
				if (data.isPaste) extension.postMessage("paste");
			} else {
				// The text from the clipboard. Only VS Code has access to this window besides the page.
				frame.contentWindow.postMessage(data, ${JSON.stringify(url.origin)});
			}
		});
	</script>
</body>
</html>`;
}
