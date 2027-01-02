import { spawn as nodeSpawn } from "node:child_process";
import * as path from "node:path";
import { isDeepStrictEqual } from "node:util";
import * as vscode from "vscode";
import {
	AxeClient,
	parseHello,
	RefusedError,
	supportedProtocolVersion,
} from "./axeClient";
import {
	type AxeConfig,
	buildArgs,
	getConfig as defaultGetConfig,
} from "./config";
import type {
	Frame,
	Input,
	Preview,
	PreviewRequest,
} from "./generated/preview";
import type { DeviceSelection } from "./simulatorPicker";

// Longer than axe takes to shut down its simulators. Killed before that, it would leave them running.
const KILL_TIMEOUT_MS = 60_000;

export interface AxeProcess {
	/** Undefined if the process could not be started. */
	pid?: number;
	stdout: NodeJS.ReadableStream | null;
	stderr: NodeJS.ReadableStream | null;
	kill(signal?: string): boolean;
	on(event: "error", listener: (err: Error) => void): this;
	on(
		event: "exit",
		listener: (code: number | null, signal: string | null) => void,
	): this;
	on(event: string, listener: (...args: unknown[]) => void): this;
	once(event: "exit", listener: () => void): this;
	once(event: string, listener: (...args: unknown[]) => void): this;
}

export type SpawnFn = (
	command: string,
	args: string[],
	options: { cwd?: string; stdio: ["ignore", "pipe", "pipe"] },
) => AxeProcess;

export interface OutputChannel {
	appendLine(value: string): void;
	append(value: string): void;
	show(preserveFocus?: boolean): void;
}

export interface StatusBarLike {
	showRunning(fileName: string): void;
	showError(): void;
	hide(): void;
}

export interface PreviewManagerDeps {
	spawn?: SpawnFn;
	getConfig?: () => AxeConfig;
	resolveExecutablePath?: () => Promise<string>;
	/** Gets all previews whenever something about them has changed. */
	onChange?: (previews: Preview[]) => void;
	onFrame?: (frame: Frame) => void;
}

/** What belongs to one process of axe. */
interface Session {
	process: AxeProcess;
	/** Undefined until axe has told where its server is. */
	client?: AxeClient;
	/** The previews as axe has reported them last. */
	reported: Preview[];
	/**
	 * Those that axe has created, but not reported yet. A report from before, such as the first one,
	 * can arrive after the answer.
	 */
	created: Preview[];
	/** The files and devices that the user has chosen since, by the ID of the preview. */
	changes: Map<string, PreviewRequest>;
	/** The IDs of those that the user has closed. An event from before that can still contain them. */
	closed: Set<string>;
	/** The last request. One at a time keeps their order, which matters for touches. */
	queue: Promise<void>;
	/**
	 * While axe creates a preview, its reports wait in newer. Only the answer tells which one in
	 * them is the requested preview, which would appear twice.
	 */
	isCreating: boolean;
	newer?: Preview[];
}

/**
 * Runs "axe preview serve" as long as there are previews. axe keeps their state. This class adds
 * only what axe does not know yet: the previews that the user has asked for while it starts.
 */
export class PreviewManager {
	private session: Session | null = null;
	private starting: Promise<void> | null = null;
	/** Previews for which axe has not answered yet. Their IDs are not those of axe. */
	private requested: Preview[] = [];
	private lastRequested = 0;
	/** What the user has chosen by name. axe only knows the identifier. */
	private readonly deviceNames = new Map<string, string>();

	constructor(
		private readonly outputChannel: OutputChannel,
		private readonly statusBar: StatusBarLike,
		private readonly deps: PreviewManagerDeps = {},
	) {}

	/** What the user sees, the oldest first. */
	get previews(): Preview[] {
		return [...this.existing, ...this.requested].map((p) => ({
			...p,
			deviceName: this.deviceNames.get(p.deviceType) ?? p.deviceName,
		}));
	}

	/** The previews that axe has, with what the user has chosen for them. */
	private get existing(): Preview[] {
		if (!this.session) return [];
		const { reported, created, changes, closed } = this.session;
		return [...reported, ...created]
			.filter((p) => !closed.has(p.id))
			.map((p) => ({ ...p, ...changes.get(p.id) }));
	}

	/**
	 * Show a file on a device, in place of the previews with the given IDs and of an older one of
	 * the file. Rejects if there is no axe to start.
	 */
	async show(
		file: string,
		device: DeviceSelection,
		replaced: Iterable<string> = [],
	): Promise<void> {
		const ids = new Set(replaced);
		const old = this.previews.filter((p) => ids.has(p.id) || p.file === file);
		// An app that runs on the device goes on to the file, which is faster than a new start.
		const kept =
			old.find(
				(p) =>
					p.phase !== "stopped" &&
					p.deviceType === device.deviceType &&
					p.runtime === device.runtime,
			) ?? old[0];
		for (const { id } of old) {
			if (id !== kept.id) this.remove(id);
		}
		if (kept) {
			this.change(kept.id, file, device);
			return;
		}

		this.deviceNames.set(device.deviceType, device.name);
		const preview: Preview = {
			id: `new-${++this.lastRequested}`,
			file,
			deviceType: device.deviceType,
			runtime: device.runtime,
			deviceName: device.name,
			deviceUdid: "",
			deviceSet: "",
			phase: "preparing",
			message: "",
			diagnostic: "",
			inputError: "",
			previewCount: 0,
		};
		this.requested.push(preview);
		this.update();
		if (this.session) {
			this.create(this.session, preview);
			return;
		}
		try {
			this.starting ??= this.start().finally(() => {
				this.starting = null;
			});
			await this.starting;
		} catch (err) {
			this.requested = this.requested.filter((p) => p !== preview);
			this.update();
			throw err;
		}
	}

	/** Show another file in a preview, or the same one on another device. */
	change(id: string, file: string, device: DeviceSelection): void {
		this.deviceNames.set(device.deviceType, device.name);
		const { deviceType, runtime } = device;
		const request = { file, deviceType, runtime };
		const requested = this.requested.find((p) => p.id === id);
		if (requested) {
			Object.assign(requested, request); // create sends it
		} else if (this.session) {
			this.sendChange(this.session, id, request);
		}
		this.update();
	}

	/** Asks axe for another file or device. Until axe reports it, the preview has it already for the user. */
	private sendChange(
		session: Session,
		id: string,
		request: PreviewRequest,
	): void {
		session.changes.set(id, request);
		this.enqueue(session, async (client) => {
			try {
				await client.request("PATCH", `previews/${id}`, request);
			} catch (err) {
				if (session.changes.get(id) === request) session.changes.delete(id);
				if (session === this.session) this.update();
				throw err;
			}
		});
	}

	/** Close a preview. axe ends with the last one. */
	remove(id: string): void {
		if (this.requested.some((p) => p.id === id)) {
			this.requested = this.requested.filter((p) => p.id !== id);
		} else {
			this.session?.closed.add(id);
			this.send("DELETE", `previews/${id}`);
		}
		this.update();
		this.stopIfUnused();
	}

	/** Show the next #Preview of the file. */
	next(id: string): void {
		if (this.existing.some((p) => p.id === id && p.phase !== "stopped")) {
			this.send("POST", `previews/${id}/next`);
		}
	}

	/** Build the app again and start it, also after an error. */
	rebuild(id: string): void {
		if (this.existing.some((p) => p.id === id)) {
			this.send("POST", `previews/${id}/rebuild`);
		}
	}

	/** Forward a touch or a key to the app. */
	sendInput(id: string, input: Input): void {
		this.send("POST", `previews/${id}/input`, { inputs: [input] });
	}

	get isRunning(): boolean {
		return this.session !== null;
	}

	/** End axe and close all previews. */
	stop(): void {
		const { session } = this;
		this.session = null;
		this.requested = [];
		if (!session) {
			return;
		}
		this.statusBar.hide();
		this.update();

		const { process } = session;
		const killTimer = setTimeout(
			() => process.kill("SIGKILL"),
			KILL_TIMEOUT_MS,
		);
		process.once("exit", () => clearTimeout(killTimer));
		process.kill("SIGTERM");
	}

	dispose(): void {
		this.stop();
	}

	private stopIfUnused(): void {
		if (this.previews.length === 0) {
			this.stop();
		}
	}

	/** Tells the user what there is now. */
	private update(): void {
		const { previews } = this;
		if (this.session && previews.length > 0) {
			this.statusBar.showRunning(
				path.basename(previews[previews.length - 1].file),
			);
		}
		this.deps.onChange?.(previews);
	}

	/** Runs a request after all earlier ones. */
	private enqueue(
		session: Session,
		run: (client: AxeClient) => Promise<unknown>,
	): void {
		const { client } = session;
		if (!client) {
			return; // There are only requested previews, which hello creates.
		}
		session.queue = session.queue
			.then(() => run(client))
			.then(
				() => {},
				(err) => this.report(session, err),
			);
	}

	private send(method: string, path: string, body?: object): void {
		if (this.session) {
			this.enqueue(this.session, (client) =>
				client.request(method, path, body),
			);
		}
	}

	/** Tells why a request has failed, unless that is because axe was stopped. */
	private report(session: Session, err: Error): void {
		if (session !== this.session) {
			return;
		}
		this.outputChannel.appendLine(`[axe] ${err.message}`);
		// Touches and keys can still arrive when the preview has just ended, or be too many at once.
		if (err instanceof RefusedError && [404, 409, 503].includes(err.status)) {
			return;
		}
		void vscode.window.showErrorMessage(`axe: ${err.message}`);
	}

	/** Asks axe for a preview that the user has requested. */
	private create(session: Session, preview: Preview): void {
		this.enqueue(session, async (client) => {
			if (!this.requested.includes(preview)) {
				return; // The user has closed it in the meantime.
			}
			const request = requestOf(preview);
			session.isCreating = true;
			const created = await client
				.request("POST", "previews", request)
				.catch((err) => this.report(session, err)); // before axe ends without a preview
			session.isCreating = false;
			if (session === this.session) {
				this.replaceRequested(session, preview, request, created as Preview);
			}
		});
	}

	/** Goes on with what axe has created for a requested preview, or without it if axe has refused. */
	private replaceRequested(
		session: Session,
		preview: Preview,
		request: PreviewRequest,
		created?: Preview,
	): void {
		const wasClosed = !this.requested.includes(preview);
		this.requested = this.requested.filter((p) => p !== preview);
		if (created) {
			const { id } = created;
			session.created.push(created);
			// What the user has done since the request.
			if (wasClosed) {
				this.remove(id);
			} else if (!isDeepStrictEqual(requestOf(preview), request)) {
				this.sendChange(session, id, requestOf(preview));
			}
		}
		takeReport(session, session.newer ?? session.reported);
		session.newer = undefined;
		this.update();
		this.stopIfUnused();
	}

	private async start(): Promise<void> {
		const config = (this.deps.getConfig ?? defaultGetConfig)();
		const executablePath = this.deps.resolveExecutablePath
			? await this.deps.resolveExecutablePath()
			: config.executablePath;
		if (this.requested.length === 0) {
			return; // Everything was closed in the meantime.
		}
		const args = buildArgs(config);
		const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;

		this.outputChannel.appendLine(`> ${executablePath} ${args.join(" ")}`);
		this.outputChannel.show(true);

		const spawn = this.deps.spawn ?? (nodeSpawn as unknown as SpawnFn);
		// axe up to 0.0.18 reads commands from stdin. Without any, it ends by itself.
		const process = spawn(executablePath, args, {
			cwd,
			stdio: ["ignore", "pipe", "pipe"],
		});
		const session: Session = {
			process,
			reported: [],
			created: [],
			changes: new Map(),
			closed: new Set(),
			queue: Promise.resolve(),
			isCreating: false,
		};
		this.session = session;
		this.update();

		// setEncoding keeps characters whole that are split between two chunks.
		let partialLine = "";
		process.stdout?.setEncoding("utf8");
		process.stdout?.on("data", (data: string) => {
			const lines = (partialLine + data).split("\n");
			partialLine = lines.pop() ?? "";
			for (const line of lines) {
				this.readLine(session, line);
			}
		});

		process.stderr?.setEncoding("utf8");
		process.stderr?.on("data", (data: string) => {
			this.outputChannel.append(data);
		});

		process.on("error", (err: Error) => {
			if (process.pid === undefined) {
				this.ended(session, err.message); // Node emits no "exit" then.
			} else {
				this.outputChannel.appendLine(`[axe error] ${err.message}`);
			}
		});
		process.on("exit", (code: number | null, signal: string | null) => {
			this.ended(
				session,
				signal ? `terminated by ${signal}` : `exited with code ${code}`,
			);
		});
	}

	private readLine(session: Session, line: string): void {
		const hello = parseHello(line);
		if (!hello) {
			this.outputChannel.appendLine(
				`[axe] Unrecognized output: ${line.substring(0, 200)}`,
			);
			return;
		}
		if (session !== this.session) {
			return;
		}
		const { protocolVersion, url } = hello;
		if (!url) {
			const failure = "it is older than this extension. Please update the CLI";
			this.ended(session, failure);
			session.process.kill("SIGTERM");
			return;
		}
		if (protocolVersion !== supportedProtocolVersion) {
			void vscode.window.showWarningMessage(
				`axe CLI protocol version (${protocolVersion}) differs from extension (${supportedProtocolVersion}). Some features may not work correctly. Please update the axe CLI or extension.`,
			);
		}

		session.client = new AxeClient(url);
		session.client.listen({
			onPreviews: ({ previews }) => {
				if (session.isCreating) {
					session.newer = previews;
					return;
				}
				takeReport(session, previews);
				if (session === this.session) this.update();
			},
			onFrame: (frame) => {
				if (session === this.session) this.deps.onFrame?.(frame);
			},
			onEnd: () => {
				if (session === this.session) {
					this.outputChannel.appendLine("[axe] The connection has ended");
					// axe ends by itself then, unless the connection has never reached it. The panel would not change
					// anymore.
					session.process.kill("SIGTERM");
				}
			},
		});
		for (const preview of this.requested) {
			this.create(session, preview);
		}
	}

	/** The process is gone, or of no use. */
	private ended(session: Session, failure: string): void {
		this.outputChannel.appendLine(`[axe] ${failure}`);
		if (session !== this.session) {
			return; // Stopped on purpose.
		}
		this.session = null;
		this.requested = [];
		this.statusBar.showError();
		void vscode.window.showErrorMessage(
			`axe stopped: ${failure}. See the output "SwiftUI Preview with axe".`,
		);
		this.update();
	}
}

function takeReport(session: Session, previews: Preview[]): void {
	session.reported = previews;
	session.created = session.created.filter(
		({ id }) => !previews.some((p) => p.id === id),
	);
	for (const preview of previews) {
		const change = session.changes.get(preview.id);
		if (isDeepStrictEqual(change, requestOf(preview))) {
			session.changes.delete(preview.id);
		}
	}
}

function requestOf({ file, deviceType, runtime }: Preview): PreviewRequest {
	return { file, deviceType, runtime };
}
