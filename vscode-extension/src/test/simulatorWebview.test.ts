import * as assert from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import * as vm from "node:vm";
import { SimulatorWebviewPanel } from "../simulatorWebview";
import { host } from "./fakeVscode";

const htmlPath = path.resolve(__dirname, "..", "..", "media", "simulator.html");

/** The parts of a DOM element that the script in simulator.html uses. */
class FakeElement {
	style: Record<string, string> = {};
	dataset: Record<string, string> = {};
	textContent = "";
	src = "";
	readonly classes = new Set<string>();
	readonly children = new Map<string, FakeElement>();
	classList = {
		add: (name: string) => this.classes.add(name),
		remove: (name: string) => this.classes.delete(name),
		toggle: (name: string, on: boolean) =>
			on ? this.classes.add(name) : this.classes.delete(name),
	};
	addEventListener(): void {}
	querySelector(selector: string): FakeElement {
		const child = this.children.get(selector) ?? new FakeElement();
		this.children.set(selector, child);
		return child;
	}
}

/** Runs the script of simulator.html with one card, and returns the card and a way to post to it. */
function openCard(): { card: FakeElement; post: (message: object) => void } {
	const script = /<script>([\s\S]*)<\/script>/.exec(
		fs.readFileSync(htmlPath, "utf-8"),
	);
	assert.ok(script);
	const card = new FakeElement();
	card.querySelector(".device-frame").style.display = "none";
	let isAdded = false;
	let listener: (event: { data: object }) => void = () => {};
	vm.runInNewContext(script[1], {
		acquireVsCodeApi: () => ({ postMessage() {} }),
		window: {
			addEventListener: (_type: string, l: typeof listener) => {
				listener = l;
			},
		},
		document: {
			addEventListener() {},
			getElementById: () => ({
				appendChild: () => {
					isAdded = true;
				},
				content: { cloneNode: () => ({ firstElementChild: card }) },
			}),
			querySelector: (selector: string) => {
				const child = selector.split(" ")[1];
				if (!isAdded) return null;
				return child ? card.querySelector(child) : card;
			},
		},
	});
	const post = (message: object) =>
		listener({ data: { streamId: "stream-a", ...message } });
	post({ type: "addCard" });
	return { card, post };
}

suite("simulator.html", () => {
	const buildFailed = "Build failed. Showing the previous preview.";

	test("a failed build keeps the previous preview on screen", () => {
		const { card, post } = openCard();
		const frame = card.querySelector(".device-frame");
		const label = card.querySelector(".status-mini");

		post({ type: "status", phase: "running" });
		post({ type: "frame", data: "" });
		assert.strictEqual(label.textContent, "LIVE");

		post({ type: "status", phase: "building" });
		assert.strictEqual(frame.style.display, "none");
		post({ type: "frame", data: "" });

		post({ type: "status", phase: "build_failed" });
		assert.strictEqual(frame.style.display, "");
		assert.strictEqual(label.textContent, buildFailed);
		assert.ok(!label.classes.has("loading"));

		post({ type: "frame", data: "" });
		assert.strictEqual(label.textContent, buildFailed);
	});

	test("the next success clears a failed build", () => {
		const { card, post } = openCard();
		const label = card.querySelector(".status-mini");

		post({ type: "status", phase: "build_failed" });
		post({ type: "status", phase: "running" });
		post({ type: "frame", data: "" });
		assert.strictEqual(label.textContent, "LIVE");
		assert.ok(!label.classes.has("failed"));
	});

	test("a failed build at launch waits for the first frame", () => {
		const { card, post } = openCard();
		const overlay = card.querySelector(".status-overlay");

		post({ type: "status", phase: "build_failed" });
		assert.strictEqual(
			card.querySelector(".device-frame").style.display,
			"none",
		);
		assert.notStrictEqual(overlay.style.display, "none");
		assert.strictEqual(
			card.querySelector(".status-text").textContent,
			buildFailed,
		);

		post({ type: "frame", data: "" });
		assert.strictEqual(overlay.style.display, "none");
	});
});

suite("SimulatorWebviewPanel", () => {
	setup(() => host.reset());
	const panelOf = (index: number) => host.panels[index];

	test("show opens one panel with the page", () => {
		const webview = new SimulatorWebviewPanel({ getWebviewHtml: () => "page" });
		webview.show();
		webview.show();
		assert.strictEqual(host.panels.length, 1);
		assert.strictEqual(panelOf(0).webview.html, "page");
	});

	test("closing it tells the owner, and show opens a new one", () => {
		const webview = new SimulatorWebviewPanel();
		let closed = 0;
		webview.show(() => closed++);
		panelOf(0).dispose();
		assert.strictEqual(closed, 1);
		webview.postStatus("a", "building"); // must not reach the closed panel

		webview.show(() => closed++);
		assert.strictEqual(host.panels.length, 2);
		webview.dispose();
		assert.ok(panelOf(1).disposed);
		assert.strictEqual(closed, 2);
	});

	test("messages reach the page", () => {
		const webview = new SimulatorWebviewPanel();
		webview.postFrame("a", "before the panel opens");
		webview.show();
		webview.addCard("a", "iPhone", "HogeView.swift");
		webview.postStatus("a", "building");
		webview.postFrame("a", "AAAA");
		webview.showNextButton("a");
		webview.removeCard("a");
		assert.deepStrictEqual(panelOf(0).posted, [
			{
				type: "addCard",
				streamId: "a",
				deviceName: "iPhone",
				fileName: "HogeView.swift",
			},
			{ type: "status", streamId: "a", phase: "building" },
			{ type: "frame", streamId: "a", data: "AAAA" },
			{ type: "showNextButton", streamId: "a" },
			{ type: "removeCard", streamId: "a" },
		]);
	});

	test("only messages in the expected form get through", () => {
		const webview = new SimulatorWebviewPanel();
		const received: unknown[] = [];
		webview.setMessageHandler((message) => received.push(message));
		webview.show();

		const streamId = "a";
		const valid = [
			{ type: "touchDown", streamId, x: 0, y: 1 },
			{ type: "touchMove", streamId, x: 0.5, y: 0.5 },
			{ type: "touchUp", streamId, x: 1, y: 0 },
			{ type: "text", streamId, value: "a" },
			{ type: "removeStream", streamId },
			{ type: "changeDevice", streamId },
			{ type: "nextPreview", streamId },
			{ type: "forceRebuild", streamId },
		];
		const invalid = [
			null,
			"removeStream",
			{ type: "removeStream" },
			{ type: "removeStream", streamId: 1 },
			{ type: "addStream", streamId },
			{ type: "text", streamId, value: { toString: "a" } },
			{ type: "touchDown", streamId, x: "0", y: 0 },
			{ type: "touchDown", streamId, x: 0, y: Number.NaN },
		];
		for (const message of [...invalid, ...valid]) panelOf(0).send(message);
		assert.deepStrictEqual(received, valid);
	});
});
