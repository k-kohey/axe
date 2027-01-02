import * as vscode from "vscode";
import type { Frame, Input, Preview } from "./generated/preview";

/** A touch or a key that the user sends to the app in the simulator. */
export interface InputMessage {
	type: "input";
	id: string;
	input: Input;
}

/** A button of a card. */
export interface ActionMessage {
	type: "remove" | "changeDevice" | "next" | "rebuild";
	id: string;
}

/** The sizes that the user has given to the devices. Only the page knows what they mean. */
export interface SizesMessage {
	type: "sizes";
	sizes: object;
}

export type WebViewMessage = InputMessage | ActionMessage | SizesMessage;

/** Returns undefined for anything that the page of the extension would not send. */
export function parseMessage(data: unknown): WebViewMessage | undefined {
	const { type, id, x, y, value, sizes } = (data ?? {}) as Record<
		string,
		unknown
	>;
	if (type === "sizes") {
		return typeof sizes === "object" && sizes ? { type, sizes } : undefined;
	}
	if (typeof id !== "string") {
		return undefined;
	}
	switch (type) {
		case "touchDown":
		case "touchMove":
		case "touchUp":
			return Number.isFinite(x) && Number.isFinite(y)
				? { type: "input", id, input: { [type]: { x, y } } }
				: undefined;
		case "text":
			return typeof value === "string"
				? { type: "input", id, input: { text: { value } } }
				: undefined;
		case "remove":
		case "changeDevice":
		case "next":
		case "rebuild":
			return { type, id };
		default:
			return undefined;
	}
}

const viewType = "axe.simulatorPreview";

export function isPanelTab({ input }: vscode.Tab): boolean {
	return (
		input instanceof vscode.TabInputWebview && input.viewType.endsWith(viewType) // after a prefix of VS Code
	);
}

export class SimulatorWebviewPanel {
	private panel: vscode.WebviewPanel | null = null;
	private onMessage?: (msg: WebViewMessage) => void;

	constructor(private readonly getHtml: () => string) {}

	setMessageHandler(handler: (msg: WebViewMessage) => void): void {
		this.onMessage = handler;
	}

	show(onDispose?: () => void): void {
		if (this.panel) {
			return;
		}
		this.panel = vscode.window.createWebviewPanel(
			viewType,
			"axe Preview",
			{ viewColumn: vscode.ViewColumn.Beside, preserveFocus: true },
			{ enableScripts: true, retainContextWhenHidden: true },
		);
		this.panel.webview.html = this.getHtml();
		this.panel.webview.onDidReceiveMessage((data: unknown) => {
			const message = parseMessage(data);
			if (message) {
				this.onMessage?.(message);
			}
		});
		this.panel.onDidDispose(() => {
			this.panel = null;
			onDispose?.();
		});
	}

	/** Show a card for each preview, and no others. */
	showPreviews(previews: Preview[]): void {
		this.panel?.webview.postMessage({ type: "previews", previews });
	}

	/** Show what is on the screen of a preview. */
	showFrame(frame: Frame): void {
		this.panel?.webview.postMessage({ type: "frame", ...frame });
	}

	/** Restore the sizes that the page has posted before. */
	showSizes(sizes: object): void {
		this.panel?.webview.postMessage({ type: "sizes", sizes });
	}

	dispose(): void {
		this.panel?.dispose();
		this.panel = null;
	}
}
