import { spawn as nodeSpawn } from "node:child_process";
import * as path from "node:path";
import * as vscode from "vscode";
import {
	type AxeConfig,
	buildArgs,
	getConfig as defaultGetConfig,
} from "./config";
import { type Command, serializeCommand } from "./protocol";

// Longer than axe takes to shut down its simulators. Killed before that, it would leave them running.
const KILL_TIMEOUT_MS = 60_000;

export interface AxeProcess {
	/** Undefined if the process could not be started. */
	pid?: number;
	stdin: NodeJS.WritableStream | null;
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
	options: { cwd?: string; stdio: ["pipe", "pipe", "pipe"] },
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

export interface InputMessage {
	type: string;
	streamId: string;
	[key: string]: unknown;
}

export interface StreamInfo {
	file: string;
	deviceType: string;
	runtime: string;
}

export interface PreviewManagerDeps {
	spawn?: SpawnFn;
	getConfig?: () => AxeConfig;
	resolveExecutablePath?: () => Promise<string>;
	onStdoutLine?: (line: string) => void;
	/** Gets a description if axe ended by itself because of a failure. */
	onPreviewStop?: (failure?: string) => void;
}

export class PreviewManager {
	private process: AxeProcess | null = null;
	private starting: Promise<void> | null = null;
	private streams: Map<string, StreamInfo> = new Map();
	private outputChannel: OutputChannel;
	private statusBar: StatusBarLike;
	private spawnFn: SpawnFn;
	private getConfigFn: () => AxeConfig;
	private resolveExecutablePath?: () => Promise<string>;
	private onStdoutLine?: (line: string) => void;
	private onPreviewStop?: (failure?: string) => void;

	constructor(
		outputChannel: OutputChannel,
		statusBar: StatusBarLike,
		deps?: PreviewManagerDeps,
	) {
		this.outputChannel = outputChannel;
		this.statusBar = statusBar;
		this.spawnFn = deps?.spawn ?? (nodeSpawn as unknown as SpawnFn);
		this.getConfigFn = deps?.getConfig ?? defaultGetConfig;
		this.resolveExecutablePath = deps?.resolveExecutablePath;
		this.onStdoutLine = deps?.onStdoutLine;
		this.onPreviewStop = deps?.onPreviewStop;
	}

	/** Add a new preview stream. Lazily spawns the axe process on first call. */
	async addStream(
		streamId: string,
		file: string,
		deviceType: string,
		runtime: string,
	): Promise<void> {
		if (this.streams.has(streamId)) {
			return;
		}

		await this.openStream(streamId, { file, deviceType, runtime });
	}

	/** Remove a preview stream. Stops the process when the last stream is removed. */
	removeStream(streamId: string): void {
		if (!this.streams.has(streamId)) {
			return;
		}
		this.sendCommand({ streamId, removeStream: {} });
		this.streams.delete(streamId);

		if (this.streams.size === 0) {
			this.stopPreview();
		} else {
			this.showLastFile();
		}
	}

	/**
	 * Replace all existing streams with a single new stream.
	 * Sends RemoveStream commands for old streams and AddStream for the new one
	 * without stopping the process (avoids unnecessary restart during auto-switch).
	 */
	async replaceAllStreams(
		streamId: string,
		file: string,
		deviceType: string,
		runtime: string,
	): Promise<void> {
		// Send RemoveStream for all existing streams.
		for (const [sid] of this.streams) {
			this.sendCommand({ streamId: sid, removeStream: {} });
		}
		this.streams.clear();

		await this.openStream(streamId, { file, deviceType, runtime });
	}

	private async openStream(streamId: string, info: StreamInfo): Promise<void> {
		this.streams.set(streamId, info);
		try {
			await this.ensureProcess();
		} catch (err) {
			this.streams.delete(streamId);
			throw err;
		}
		// The user can remove the stream while the process starts.
		if (!this.streams.has(streamId)) {
			return;
		}
		this.sendCommand({ streamId, addStream: info });
		this.showLastFile();
	}

	private showLastFile(): void {
		for (const { file } of [...this.streams.values()].slice(-1)) {
			this.statusBar.showRunning(path.basename(file));
		}
	}

	private async ensureProcess(): Promise<void> {
		if (this.process) {
			return;
		}
		this.starting ??= this.spawnProcess().finally(() => {
			this.starting = null;
		});
		await this.starting;
	}

	/** Send a nextPreview command for a specific stream. */
	nextPreview(streamId: string): void {
		this.sendCommand({ streamId, nextPreview: {} });
	}

	/** Force a rebuild + relaunch for a specific stream. */
	forceRebuild(streamId: string): void {
		this.sendCommand({ streamId, forceRebuild: {} });
	}

	/** Stop the axe process and clear all streams. */
	stopPreview(): void {
		this.streams.clear();
		const proc = this.process;
		if (!proc) {
			return;
		}
		this.process = null;
		this.statusBar.hide();
		this.onPreviewStop?.();

		const killTimer = setTimeout(() => proc.kill("SIGKILL"), KILL_TIMEOUT_MS);
		proc.once("exit", () => clearTimeout(killTimer));
		proc.kill("SIGTERM");
		// axe waits for the next command, also after SIGTERM. It only ends when there can be none.
		proc.stdin?.end();
	}

	// sendCommand writes a protocol Command to the axe process stdin.
	private sendCommand(cmd: Command): void {
		if (!this.process?.stdin) {
			return;
		}
		this.process.stdin.write(`${serializeCommand(cmd)}\n`);
	}

	// sendInput converts a WebView InputMessage to a protocol Command and sends it.
	sendInput(msg: InputMessage): void {
		if (!this.process?.stdin) {
			return;
		}
		if (!msg.streamId) {
			return;
		}
		const cmd: Command = { streamId: msg.streamId };
		switch (msg.type) {
			case "touchDown":
				cmd.input = { touchDown: { x: msg.x as number, y: msg.y as number } };
				break;
			case "touchMove":
				cmd.input = { touchMove: { x: msg.x as number, y: msg.y as number } };
				break;
			case "touchUp":
				cmd.input = { touchUp: { x: msg.x as number, y: msg.y as number } };
				break;
			case "text":
				cmd.input = { text: { value: msg.value as string } };
				break;
			default:
				return;
		}
		this.sendCommand(cmd);
	}

	get isRunning(): boolean {
		return this.process !== null;
	}

	get streamCount(): number {
		return this.streams.size;
	}

	dispose(): void {
		this.stopPreview();
	}

	private async spawnProcess(): Promise<void> {
		const config = this.getConfigFn();
		const executablePath = this.resolveExecutablePath
			? await this.resolveExecutablePath()
			: config.executablePath;
		if (this.streams.size === 0) {
			return; // Everything was closed in the meantime.
		}
		const args = buildArgs(config);
		const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;

		this.outputChannel.appendLine(`> ${executablePath} ${args.join(" ")}`);
		this.outputChannel.show(true);

		this.process = this.spawnFn(executablePath, args, {
			cwd,
			stdio: ["pipe", "pipe", "pipe"],
		});

		this.process.stdin?.on("error", (err: Error) => {
			this.outputChannel.appendLine(`[axe stdin] ${err.message}`);
		});

		// setEncoding keeps characters whole that are split between two chunks.
		let partialLine = "";
		this.process.stdout?.setEncoding("utf8");
		this.process.stdout?.on("data", (data: string) => {
			const lines = (partialLine + data).split("\n");
			partialLine = lines.pop() ?? "";
			for (const line of lines) {
				this.onStdoutLine?.(line);
			}
		});

		this.process.stderr?.setEncoding("utf8");
		this.process.stderr?.on("data", (data: string) => {
			this.outputChannel.append(data);
		});

		const proc = this.process;
		const onEnd = (failure?: string) => {
			if (failure) {
				this.outputChannel.appendLine(`[axe] ${failure}`);
			}
			if (this.process !== proc) {
				return; // Stopped on purpose.
			}
			this.process = null;
			this.streams.clear();
			if (failure) {
				this.statusBar.showError();
			} else {
				this.statusBar.hide();
			}
			this.onPreviewStop?.(failure);
		};

		proc.on("error", (err: Error) => {
			if (proc.pid === undefined) {
				onEnd(err.message); // Node emits no "exit" then.
			} else {
				this.outputChannel.appendLine(`[axe error] ${err.message}`);
			}
		});
		proc.on("exit", (code: number | null, signal: string | null) => {
			if (signal) {
				onEnd(`terminated by ${signal}`);
			} else {
				onEnd(code ? `exited with code ${code}` : undefined);
			}
		});
	}
}
