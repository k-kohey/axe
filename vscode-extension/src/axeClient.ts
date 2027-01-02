import * as http from "node:http";
import type { Frame, Hello, Previews } from "./generated/preview";

/** The version of the requests and events that this extension knows. */
export const supportedProtocolVersion = 2;

// axe answers at once, because the extension never asks it to wait for a build.
const ANSWER_TIMEOUT_MS = 30_000;

/** Returns what the first line on stdout of "axe preview serve" says, or undefined for any other line. */
export function parseHello(line: string): Partial<Hello> | undefined {
	try {
		const { hello } = JSON.parse(line);
		return typeof hello === "object" && hello ? hello : undefined;
	} catch {
		return undefined;
	}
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

export interface Listener {
	onPreviews(previews: Previews): void;
	onFrame(frame: Frame): void;
	onEnd(): void;
}

/** Sends requests to "axe preview serve", whose openapi.json describes them. */
export class AxeClient {
	// Not fetch, which VS Code sends through the proxy of the user.
	private readonly agent = new http.Agent({ keepAlive: true });

	constructor(private readonly url: string) {}

	/** Returns the answer, or undefined if it is empty. */
	request(method: string, path: string, body?: object): Promise<unknown> {
		return new Promise((resolve, reject) => {
			const options = { method, agent: this.agent, timeout: ANSWER_TIMEOUT_MS };
			const request = http.request(new URL(path, this.url), options, (res) => {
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

	/** Passes on all events. axe ends with this connection, for example if VS Code crashes. */
	listen(listener: Listener): void {
		const url = new URL("events?owner=true", this.url);
		const request = http.get(url, { agent: false }, (res) => {
			let partial = "";
			res.setEncoding("utf8");
			res.on("data", (data: string) => {
				const events = (partial + data).split("\n\n");
				partial = events.pop() ?? "";
				for (const event of events) dispatch(event, listener);
			});
			res.on("error", () => {}); // "close" follows
			res.on("close", () => listener.onEnd());
		});
		request.on("error", () => listener.onEnd());
	}
}

/** Passes on a server-sent event of two lines: "event: " and "data: ". */
function dispatch(event: string, listener: Listener): void {
	const [name, data] = event
		.split("\n")
		.map((line) => line.slice(line.indexOf(" ") + 1));
	if (name === "previews") listener.onPreviews(JSON.parse(data));
	if (name === "frame") listener.onFrame(JSON.parse(data));
}
