import * as assert from "node:assert";
import { SimulatorWebviewPanel } from "../simulatorWebview";
import { host } from "./fakeVscode";

suite("SimulatorWebviewPanel", () => {
	setup(() => host.reset());
	const panelOf = (index: number) => host.panels[index];

	test("show opens one panel with the page", () => {
		const webview = new SimulatorWebviewPanel(() => "page");
		webview.show();
		webview.show();
		assert.strictEqual(host.panels.length, 1);
		assert.strictEqual(panelOf(0).webview.html, "page");
		assert.deepStrictEqual(panelOf(0).options, {
			enableScripts: true,
			retainContextWhenHidden: true, // or the cards are gone when the tab comes back
		});
	});

	test("closing it tells the owner, and show opens a new one", () => {
		const webview = new SimulatorWebviewPanel(() => "");
		let closed = 0;
		webview.show(() => closed++);
		panelOf(0).dispose();
		assert.strictEqual(closed, 1);
		webview.showPreviews([]); // must not reach the closed panel

		webview.show(() => closed++);
		assert.strictEqual(host.panels.length, 2);
		webview.dispose();
		assert.ok(panelOf(1).disposed);
		assert.strictEqual(closed, 2);
	});

	test("messages reach the page", () => {
		const webview = new SimulatorWebviewPanel(() => "");
		const frame = { id: "1", jpeg: "AAAA" };
		webview.showFrame(frame); // before the panel opens
		webview.show();
		webview.showPreviews([]);
		webview.showFrame(frame);
		webview.showSizes({ iPhone: 500 });
		assert.deepStrictEqual(panelOf(0).posted, [
			{ type: "previews", previews: [] },
			{ type: "frame", ...frame },
			{ type: "sizes", sizes: { iPhone: 500 } },
		]);
	});

	test("only messages in the expected form get through", () => {
		const webview = new SimulatorWebviewPanel(() => "");
		const received: unknown[] = [];
		webview.setMessageHandler((message) => received.push(message));
		webview.show();

		const id = "1";
		for (const message of [
			null,
			"remove",
			{ type: "remove" },
			{ type: "remove", id: 1 },
			{ type: "create", id },
			{ type: "text", id, value: { toString: "a" } },
			{ type: "sizes" },
			{ type: "touchDown", id, x: "0", y: 0 },
			{ type: "touchDown", id, x: 0, y: Number.NaN },
			{ type: "touchDown", id, x: 0, y: 1, extra: 1 },
			{ type: "touchMove", id, x: 0.5, y: 0.5 },
			{ type: "touchUp", id, x: 1, y: 0 },
			{ type: "text", id, value: "a" },
			{ type: "remove", id },
			{ type: "changeDevice", id },
			{ type: "next", id },
			{ type: "rebuild", id },
			{ type: "sizes", sizes: { iPhone: 500 } },
		]) {
			panelOf(0).send(message);
		}
		const input = (input: object) => ({ type: "input", id, input });
		assert.deepStrictEqual(received, [
			input({ touchDown: { x: 0, y: 1 } }),
			input({ touchMove: { x: 0.5, y: 0.5 } }),
			input({ touchUp: { x: 1, y: 0 } }),
			input({ text: { value: "a" } }),
			{ type: "remove", id },
			{ type: "changeDevice", id },
			{ type: "next", id },
			{ type: "rebuild", id },
			{ type: "sizes", sizes: { iPhone: 500 } },
		]);
	});
});
