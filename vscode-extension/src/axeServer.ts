import * as http from "node:http";
import * as vscode from "vscode";
import type { Hello, Preview, Previews } from "./generated/preview";

/** The version of the requests and events that this extension knows. */
export const supportedProtocolVersion = 2;

// axe answers at once, because the extension never asks it to wait for a build.
const ANSWER_TIMEOUT_MS = 30_000;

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

export interface OutputChannel {
	appendLine(value: string): void;
	append(value: string): void;
}

export interface ServerListener {
	/** Gets all previews at the start and whenever something about them has changed. */
	onPreviews(previews: Preview[]): void;
	/** axe has ended by itself, or is of no use. */
	onEnd(failure: string): void;
}

/** A request that axe has refused. */
export class RefusedError extends Error {
	constructor(
		readonly status: number,
		message: string,
	) {
		super(message);
	}
}

/** Returns what the first line on stdout of "axe preview serve" says, or undefined for any other line. */
function parseHello(line: string): Partial<Hello> | undefined {
	try {
		const { hello } = JSON.parse(line);
		return typeof hello === "object" && hello ? hello : undefined;
	} catch {
		return undefined;
	}
}

/** A process of "axe preview serve", whose openapi.json describes its requests and events. */
export class AxeServer {
	/** The address of its page. Rejects if axe ends before it has told that. */
	readonly url: Promise<string>;
	private resolveUrl: (url: string) => void = () => {};
	private rejectUrl: (err: Error) => void = () => {};
	private hasEnded = false;
	// Not fetch, which VS Code sends through the proxy of the user.
	private readonly agent = new http.Agent({ keepAlive: true });

	constructor(
		private readonly process: AxeProcess,
		private readonly output: OutputChannel,
		private readonly listener: ServerListener,
	) {
		this.url = new Promise((resolve, reject) => {
			this.resolveUrl = resolve;
			this.rejectUrl = reject;
		});
		this.url.catch(() => {}); // maybe nobody waits for it

		// setEncoding keeps characters whole that are split between two chunks.
		let partialLine = "";
		process.stdout?.setEncoding("utf8");
		process.stdout?.on("data", (data: string) => {
			const lines = (partialLine + data).split("\n");
			partialLine = lines.pop() ?? "";
			for (const line of lines) this.readLine(line);
		});
		process.stderr?.setEncoding("utf8");
		process.stderr?.on("data", (data: string) => output.append(data));

		process.on("error", (err: Error) => {
			if (process.pid === undefined) {
				this.end(err.message); // Node emits no "exit" then.
			} else {
				output.appendLine(`[axe error] ${err.message}`);
			}
		});
		process.on("exit", (code: number | null, signal: string | null) =>
			this.end(signal ? `terminated by ${signal}` : `exited with code ${code}`),
		);
	}

	/** Returns the answer, or undefined if it is empty. */
	async request(method: string, path: string, body?: object): Promise<unknown> {
		const url = new URL(path, await this.url);
		return new Promise((resolve, reject) => {
			const options = { method, agent: this.agent, timeout: ANSWER_TIMEOUT_MS };
			const request = http.request(url, options, (res) => {
				let text = "";
				res.setEncoding("utf8");
				res.on("data", (data: string) => {
					text += data;
				});
				res.on("error", reject);
				res.on("end", () => {
					try {
						const answer = text ? JSON.parse(text) : undefined;
						const status = res.statusCode ?? 0;
						if (status < 400) resolve(answer);
						else reject(new RefusedError(status, String(answer?.error)));
					} catch (err) {
						reject(err);
					}
				});
			});
			request.on("timeout", () =>
				request.destroy(new Error("axe does not answer")),
			);
			request.on("error", reject);
			request.end(body && JSON.stringify(body));
		});
	}

	/** Ends axe with all its previews. The listener gets nothing anymore. */
	stop(): void {
		if (this.hasEnded) return;
		this.hasEnded = true;
		this.rejectUrl(new Error("axe was stopped"));
		const { process } = this;
		const killTimer = setTimeout(
			() => process.kill("SIGKILL"),
			KILL_TIMEOUT_MS,
		);
		process.once("exit", () => clearTimeout(killTimer));
		process.kill("SIGTERM");
	}

	private end(failure: string): void {
		this.output.appendLine(`[axe] ${failure}`);
		if (this.hasEnded) return; // on purpose
		this.hasEnded = true;
		this.rejectUrl(new Error(failure));
		this.listener.onEnd(failure);
	}

	private readLine(line: string): void {
		const hello = parseHello(line);
		if (!hello) {
			const start = line.substring(0, 200);
			this.output.appendLine(`[axe] Unrecognized output: ${start}`);
			return;
		}
		if (this.hasEnded) return;
		const { protocolVersion, url } = hello;
		if (!url) {
			this.end("it is older than this extension. Please update the CLI");
			this.process.kill("SIGTERM");
			return;
		}
		if (protocolVersion !== supportedProtocolVersion) {
			void vscode.window.showWarningMessage(
				`axe CLI protocol version (${protocolVersion}) differs from extension (${supportedProtocolVersion}). Some features may not work correctly. Please update the axe CLI or extension.`,
			);
		}
		this.listen(url);
		this.resolveUrl(url);
	}

	/** Passes on the previews. axe ends with this connection, for example if VS Code crashes. */
	private listen(url: string): void {
		const onEnd = () => {
			if (this.hasEnded) return;
			this.output.appendLine("[axe] The connection has ended");
			// axe ends by itself then, unless the connection has never reached it. The tabs would not change anymore.
			this.process.kill("SIGTERM");
		};
		// The page gets the pictures itself.
		const events = new URL("events?owner=true&frames=none", url);
		const request = http.get(events, { agent: false }, (res) => {
			let partial = "";
			res.setEncoding("utf8");
			res.on("data", (data: string) => {
				const events = (partial + data).split("\n\n");
				partial = events.pop() ?? "";
				for (const event of events) this.passOn(event);
			});
			res.on("error", () => {}); // "close" follows
			res.on("close", onEnd);
		});
		request.on("error", onEnd);
	}

	/** Passes on a server-sent event of two lines: "event: " and "data: ". */
	private passOn(event: string): void {
		const [name, data] = event
			.split("\n")
			.map((line) => line.slice(line.indexOf(" ") + 1));
		if (name === "previews" && !this.hasEnded) {
			this.listener.onPreviews((JSON.parse(data) as Previews).previews);
		}
	}
}
