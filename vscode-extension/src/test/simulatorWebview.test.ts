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
		webview.removeCard("a"); // must not reach the closed panel

		webview.show(() => closed++);
		assert.strictEqual(host.panels.length, 2);
		webview.dispose();
		assert.ok(panelOf(1).disposed);
		assert.strictEqual(closed, 2);
	});

	test("messages reach the page", () => {
		const webview = new SimulatorWebviewPanel(() => "");
		const event = { streamId: "a", inputStatus: { error: "" } };
		webview.postEvent(event); // before the panel opens
		webview.show();
		webview.addCard("a", "iPhone", "HogeView.swift");
		webview.postEvent(event);
		webview.setFile("a", "FugaView.swift");
		webview.removeCard("a");
		assert.deepStrictEqual(panelOf(0).posted, [
			{
				type: "addCard",
				streamId: "a",
				deviceName: "iPhone",
				fileName: "HogeView.swift",
			},
			{ type: "event", event },
			{ type: "setFile", streamId: "a", fileName: "FugaView.swift" },
			{ type: "removeCard", streamId: "a" },
		]);
	});

	test("only messages in the expected form get through", () => {
		const webview = new SimulatorWebviewPanel(() => "");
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
