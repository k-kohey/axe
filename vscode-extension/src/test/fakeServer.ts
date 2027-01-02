import * as fs from "node:fs";
import * as http from "node:http";
import type { AddressInfo } from "node:net";
import * as path from "node:path";
import type { Preview, PreviewRequest } from "../generated/preview";

export interface SentRequest {
	method: string;
	path: string;
	body?: unknown;
}

const web = path.join(__dirname, "../../../cmd/internal/preview/web");
const file = (name: string, type: string) => ({
	type: `${type}; charset=utf-8`,
	content: fs.readFileSync(path.join(web, name)),
});
/** What the real page needs. */
const pages: Record<string, { type: string; content: Buffer | string }> = {
	"": file("page.html", "text/html"),
	"page.css": file("page.css", "text/css"),
	"page.js": file("page.js", "text/javascript"),
	files: { type: "application/json", content: '{"files":[]}' },
	devices: { type: "application/json", content: '{"devices":[]}' },
};
/** As in http.go. */
const policy = {
	"Content-Security-Policy":
		"default-src 'none'; connect-src 'self'; img-src data:; script-src 'self'; style-src 'self'; frame-ancestors vscode-webview: vscode-file:",
	"Cross-Origin-Opener-Policy": "same-origin",
};

/** Behaves like the server of "axe preview serve", except that its previews do nothing by themselves. */
export class FakeServer {
	/** What clients have sent, without the connections for events. */
	requests: SentRequest[] = [];
	previews: Preview[] = [];
	/** Answers all requests with this error. */
	refusal?: { status: number; error: string };
	/** Holds back what requests do until the test has done something. */
	beforeChange: () => Promise<void> = async () => {};
	/** The same for the answers. */
	beforeAnswer: () => Promise<void> = async () => {};
	/** The query strings of the clients that get events. */
	listeners = new Map<http.ServerResponse, string>();

	private lastId = 0;
	private readonly server = http.createServer(async (req, res) => {
		const url = new URL(req.url ?? "", "http://127.0.0.1");
		const name = url.pathname.replace("/secret/", "");
		if (name === "events") {
			this.listeners.set(res, url.search);
			res.on("close", () => this.listeners.delete(res));
			res.writeHead(200, { "Content-Type": "text/event-stream" });
			this.send("previews", { previews: this.previews }, [res]);
			return;
		}
		const page = pages[name];
		if (page) {
			res.writeHead(200, { "Content-Type": page.type, ...policy });
			res.end(page.content);
			return;
		}
		let text = "";
		for await (const data of req.setEncoding("utf8")) text += data;
		const body = text ? JSON.parse(text) : undefined;
		const method = req.method ?? "";
		this.requests.push({ method, path: name, ...(body && { body }) });
		await this.beforeChange();
		const [status, answer] = this.refusal
			? [this.refusal.status, { error: this.refusal.error }]
			: this.handle(method, name, body);
		await this.beforeAnswer();
		res.writeHead(status as number);
		res.end(answer && JSON.stringify(answer));
	});

	async start(): Promise<void> {
		await new Promise<void>((resolve) =>
			this.server.listen(0, "127.0.0.1", resolve),
		);
	}

	stop(): void {
		this.server.closeAllConnections();
		this.server.close();
	}

	get url(): string {
		const { port } = this.server.address() as AddressInfo;
		return `http://127.0.0.1:${port}/secret/`;
	}

	/** The line with which axe starts. */
	get hello(): string {
		return `${JSON.stringify({ hello: { protocolVersion: 2, url: this.url } })}\n`;
	}

	private handle(
		method: string,
		path: string,
		body: unknown,
	): [number, unknown?] {
		const [, id, action] = path.split("/");
		if (!id) {
			const { deviceType = "", runtime } = body as PreviewRequest;
			const preview: Preview = {
				id: String(++this.lastId),
				...(body as PreviewRequest),
				deviceType: deviceType || "type.iPhone", // axe chooses one later
				runtime: runtime || "runtime.iOS",
				deviceName: deviceType.replace("type.", "") || "iPhone",
				deviceUdid: "",
				deviceSet: "",
				phase: "preparing",
				message: "",
				diagnostic: "",
				inputError: "",
				previewCount: 0,
				previewIndex: 0,
				previewTitles: [],
			};
			this.previews = [...this.previews, preview];
			this.sendPreviews();
			return [201, preview];
		}
		const preview = this.previews.find((p) => p.id === id);
		if (!preview) return [404, { error: "there is no such preview" }];
		if (method === "DELETE") {
			this.previews = this.previews.filter((p) => p !== preview);
			this.sendPreviews();
			return [204];
		}
		if (action === "input") return [204];
		if (method === "PATCH") this.change(id, body as PreviewRequest);
		if (method === "PATCH" && preview.phase === "stopped") {
			this.change(id, { phase: "preparing" });
		}
		if (action === "rebuild") this.change(id, { phase: "building" });
		return [200, this.previews.find((p) => p.id === id)];
	}

	/** Something happens to a preview. */
	change(id: string, state: Partial<Preview>): void {
		this.previews = this.previews.map((p) =>
			p.id === id ? { ...p, ...state } : p,
		);
		this.sendPreviews();
	}

	sendPreviews(): void {
		this.send("previews", { previews: this.previews });
	}

	send(event: string, data: object, to = [...this.listeners.keys()]): void {
		for (const res of to) {
			res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
		}
	}

	/** Returns the requests that arrived since the last call, each as "POST previews/1/next". */
	take(): string[] {
		return this.requests
			.splice(0)
			.map(({ method, path }) => `${method} ${path}`);
	}
}
