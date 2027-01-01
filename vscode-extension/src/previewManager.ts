import { spawn as nodeSpawn } from "node:child_process";
import * as path from "node:path";
import * as vscode from "vscode";
import {
	type AxeConfig,
	buildArgs,
	getConfig as defaultGetConfig,
} from "./config";
import { type Command, type Input, serializeCommand } from "./protocol";
import type { InputMessage } from "./simulatorWebview";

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

	/**
	 * Add a preview stream, in place of the streams in replaced. Starts the axe process if none
	 * runs, and keeps it otherwise.
	 */
	async addStream(
		streamId: string,
		info: StreamInfo,
		replaced: Iterable<string> = [],
	): Promise<void> {
		for (const old of replaced) {
			this.closeStream(old);
		}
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

	/** Remove a preview stream. Stops the process when the last stream is removed. */
	removeStream(streamId: string): void {
		this.closeStream(streamId);
		if (this.streams.size === 0) {
			this.stopPreview();
		} else {
			this.showLastFile();
		}
	}

	private closeStream(streamId: string): void {
		if (this.streams.delete(streamId)) {
			this.sendCommand({ streamId, removeStream: {} });
		}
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

	/** Show another file in a stream, which keeps its simulator and its app. Ends the streams in replaced. */
	switchFile(
		streamId: string,
		file: string,
		replaced: Iterable<string> = [],
	): void {
		for (const old of replaced) {
			this.closeStream(old);
		}
		const stream = this.streams.get(streamId);
		if (!stream) {
			return;
		}
		// Last, as if it was added now.
		this.streams.delete(streamId);
		this.streams.set(streamId, { ...stream, file });
		this.sendCommand({ streamId, switchFile: { file } });
		this.showLastFile();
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
		// axe up to 0.0.17 ends only after it has read another command or the end of stdin.
		proc.stdin?.end();
	}

	// sendCommand writes a protocol Command to the axe process stdin.
	private sendCommand(cmd: Command): void {
		if (!this.process?.stdin) {
			return;
		}
		this.process.stdin.write(`${serializeCommand(cmd)}\n`);
	}

	/** Forward a touch or a key to the app of a stream. */
	sendInput(msg: InputMessage): void {
		const input: Input =
			msg.type === "text"
				? { text: { value: msg.value } }
				: { [msg.type]: { x: msg.x, y: msg.y } };
		this.sendCommand({ streamId: msg.streamId, input });
	}

	get isRunning(): boolean {
		return this.process !== null;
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
