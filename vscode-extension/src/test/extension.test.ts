import * as assert from "node:assert";
import * as path from "node:path";
import type * as vscode from "vscode";
import { activate, deactivate } from "../extension";
import { FakeAxe } from "./fakeAxe";
import { FakeProcess } from "./fakeProcess";
import { host, type Question } from "./fakeVscode";
import { waitFor } from "./waitFor";

interface Card {
	streamId: string;
	fileName: string;
	deviceName: string;
	[state: string]: unknown;
}

suite("extension", () => {
	const context = {
		extensionPath: path.join(__dirname, "..", ".."),
		subscriptions: [] as vscode.Disposable[],
	};
	let axe: FakeAxe;
	let processes: FakeProcess[];
	let commandsOfSpawn: string[];

	// One for all tests, because macOS checks every new executable, which takes long.
	suiteSetup(() => {
		axe = new FakeAxe();
	});
	suiteTeardown(() => axe.remove());

	setup(() => {
		host.reset();
		axe.setDevices(
			JSON.stringify(
				["iPhone", "iPad"].map((name) => ({
					identifier: `type.${name}`,
					name,
					runtimes: [
						{ identifier: "runtime.18", name: "iOS 18" },
						{ identifier: "runtime.26", name: "iOS 26" },
					],
				})),
			),
		);
		host.settings["axe.executablePath"] = axe.path;
		processes = [];
		commandsOfSpawn = [];
		start();
	});

	const start = () =>
		activate(context as unknown as vscode.ExtensionContext, (command) => {
			commandsOfSpawn.push(command);
			processes.push(new FakeProcess());
			return processes[processes.length - 1];
		});
	function stop() {
		for (const disposable of context.subscriptions.splice(0)) {
			disposable.dispose();
		}
		deactivate();
	}

	teardown(() => {
		stop();
		for (const process of processes) process.exit(0);
	});

	const settle = () => new Promise((resolve) => setImmediate(resolve));
	const fileOf = (name: string) => `/my app/${name}.swift`;
	const open = (name: string) =>
		host.openFile(fileOf(name), "import SwiftUI\n#Preview { HogeView() }");

	/** Waits for a question to the user, and takes it off the screen. */
	async function question(text: RegExp): Promise<Question> {
		const find = () => host.questions.findIndex((q) => text.test(q.text));
		await waitFor(`the question ${text}`, () => find() >= 0);
		return host.questions.splice(find(), 1)[0];
	}

	async function pickSimulator(device = "iPhone", runtime = "iOS 18") {
		(await question(/device type/)).answer(device);
		(await question(/runtime/)).answer(runtime);
	}

	/** Runs "axe: Show Preview" for a file, and returns its streamId. */
	async function preview(name: string, device?: string): Promise<string> {
		open(name);
		for (const q of host.questions.splice(0)) q.answer();
		await settle();
		host.runCommand("axe.showPreview");
		await pickSimulator(device);
		await waitFor("the card", () => card(name));
		await settle();
		return card(name)?.streamId as string;
	}

	/** The cards that the page shows after the messages that it got. */
	function cards(): Card[] {
		const shown = new Map<unknown, Card>();
		for (const { type, streamId, ...rest } of panel()?.posted ?? []) {
			if (type === "addCard") {
				shown.set(streamId, { streamId, ...rest } as Card);
			} else if (type === "removeCard") {
				shown.delete(streamId);
			} else if (type === "setFile") {
				Object.assign(shown.get(streamId) ?? {}, rest);
			} else {
				const known = shown.get(streamId);
				if (known) known[type as string] = rest;
			}
		}
		return [...shown.values()];
	}
	const card = (name: string) =>
		cards().find((c) => c.fileName === `${name}.swift`);
	const fileNames = () => cards().map((c) => c.fileName);
	const panel = () => host.panels[host.panels.length - 1];
	const current = () => processes[processes.length - 1];
	const errors = () =>
		host.questions.filter((q) => q.kind === "error").map((q) => q.text);

	async function emit(event: object): Promise<void> {
		current().stdout.write(`${JSON.stringify(event)}\n`);
		await settle();
	}
	const fail = (streamId: string) =>
		emit({
			streamId,
			streamStopped: {
				reason: "build_error",
				message: "Build failed",
				diagnostic: "error: no such module",
			},
		});

	test("starts with the file that is already open, and leaves nothing behind", async () => {
		stop();
		open("Hoge");
		start();
		(await question(/Hoge\.swift/)).answer("Select Simulator");
		await pickSimulator();
		await waitFor("the process", () => current());
		await settle();

		stop();
		assert.ok(current().stdin.writableEnded);
		assert.ok(panel().disposed);
		assert.strictEqual(host.statusBar.visible, false);
		open("Fuga");
		await settle();
		assert.deepStrictEqual(host.questions, []);
	});

	suite("opening a file", () => {
		test("asks for a simulator once, and then uses it for other files", async () => {
			open("Hoge");
			(await question(/Hoge\.swift/)).answer("Select Simulator");
			await pickSimulator("iPad", "iOS 26");
			await waitFor("the process", () => current());
			await settle();
			const device = { deviceType: "type.iPad", runtime: "runtime.26" };
			const [{ addStream }] = current().commands();
			assert.deepStrictEqual(addStream, { file: fileOf("Hoge"), ...device });
			assert.strictEqual(card("Hoge")?.deviceName, "iPad");

			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Add");
			await settle();
			const [added, ...others] = current().commands();
			assert.deepStrictEqual(added.addStream, {
				file: fileOf("Fuga"),
				...device,
			});
			assert.deepStrictEqual(others, []);
			assert.deepStrictEqual(fileNames(), ["Hoge.swift", "Fuga.swift"]);
			assert.strictEqual(processes.length, 1);
		});

		test("can replace the other previews", async () => {
			const old = await preview("Hoge");
			current().commands();
			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Clear & Add");
			await settle();
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
			const [removed, added] = current().commands();
			assert.deepStrictEqual(removed, { streamId: old, removeStream: {} });
			assert.strictEqual(added.streamId, card("Fuga")?.streamId);
		});

		const started = (streamId: string, previewCount = 1) =>
			emit({ streamId, streamStarted: { previewCount } });
		const fuga = { switchFile: { file: fileOf("Fuga") } };

		test("goes on to the file in a preview that runs", async () => {
			const other = await preview("Piyo", "iPad");
			const running = await preview("Hoge", "iPhone");
			await started(other);
			await started(running, 2);
			assert.deepStrictEqual(card("Hoge")?.showNextButton, { visible: true });
			current().commands();

			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Clear & Add");
			await settle();
			assert.deepStrictEqual(current().commands(), [
				{ streamId: other, removeStream: {} },
				{ streamId: running, ...fuga },
			]);
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
			assert.strictEqual(card("Fuga")?.streamId, running);
			await started(running);
			assert.deepStrictEqual(card("Fuga")?.showNextButton, { visible: false });

			open("Fuga");
			await settle();
			assert.deepStrictEqual(host.questions, [], "the file is previewed now");
		});

		test("starts again if the running preview cannot show the file", async () => {
			const old = await preview("Hoge");
			await started(old);
			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Clear & Add");
			await settle();
			current().commands();

			await emit({ streamId: old, streamStatus: { phase: "switch_failed" } });
			const [removed, added, ...others] = current().commands();
			assert.deepStrictEqual(removed, { streamId: old, removeStream: {} });
			assert.strictEqual(
				(added.addStream as { file: string }).file,
				fileOf("Fuga"),
			);
			assert.deepStrictEqual(others, []);
			assert.strictEqual(card("Fuga")?.streamId, added.streamId);
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
		});

		test("starts again on another simulator", async () => {
			const old = await preview("Hoge", "iPad");
			await started(old);
			const failed = await preview("Piyo", "iPhone");
			await fail(failed);
			current().commands();
			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Clear & Add");
			await settle();
			assert.ok(
				current()
					.commands()
					.every((c) => !("switchFile" in c)),
			);
			assert.strictEqual(card("Fuga")?.deviceName, "iPhone");
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
		});

		test("starts nothing when the user dismisses the question", async () => {
			open("Hoge");
			(await question(/Hoge\.swift/)).answer();
			await settle();
			assert.strictEqual(processes.length, 0);

			await preview("Hoge");
			open("Fuga");
			(await question(/Fuga\.swift/)).answer();
			await settle();
			assert.deepStrictEqual(fileNames(), ["Hoge.swift"]);
		});

		test("does not ask about files without a new preview", async () => {
			await preview("Hoge");
			host.openFile("/app/Text.swift", "struct Text {}");
			host.openFile("/app/notes.md", "#Preview", "markdown");
			host.leaveEditor();
			open("Hoge");
			await settle();
			assert.deepStrictEqual(host.questions, []);
		});

		test("asks about the newest file when the user moves on", async () => {
			open("Hoge");
			const hoge = await question(/Hoge\.swift/);
			open("Fuga");
			await settle();
			assert.deepStrictEqual(host.questions, [], "one question at a time");
			hoge.answer("Select Simulator");
			(await question(/Fuga\.swift/)).answer("Select Simulator");
			await pickSimulator();
			await waitFor("the card", () => card("Fuga"));

			open("Hoge");
			const again = await question(/Hoge\.swift/);
			open("Piyo");
			again.answer("Add");
			(await question(/Piyo\.swift/)).answer("Add");
			await settle();
			assert.deepStrictEqual(fileNames(), ["Fuga.swift", "Piyo.swift"]);
		});

		test("takes the answer when the user comes back to the file", async () => {
			open("Hoge");
			const asked = await question(/Hoge\.swift/);
			open("Fuga");
			open("Hoge");
			asked.answer("Select Simulator");
			await pickSimulator();
			await waitFor("the card", () => card("Hoge"));
		});
	});

	suite("the panel", () => {
		test("closing it ends axe, and the next file starts again", async () => {
			await preview("Hoge");
			panel().dispose();
			assert.ok(current().stdin.writableEnded);

			open("Fuga");
			await waitFor("another process", () => processes.length === 2);
			await settle();
			assert.strictEqual(host.panels.length, 2);
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
		});

		test("removing the last card closes it and ends axe", async () => {
			const hoge = await preview("Hoge");
			const fuga = await preview("Fuga");

			panel().send({ type: "removeStream", streamId: hoge });
			await emit({
				streamId: hoge,
				streamStopped: { reason: "removed", message: "", diagnostic: "" },
			});
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);
			assert.strictEqual(panel().disposed, false);
			assert.strictEqual(host.statusBar.text, "$(eye) axe: Fuga.swift");
			assert.strictEqual(host.statusBar.visible, true);

			panel().send({ type: "removeStream", streamId: fuga });
			await settle();
			assert.strictEqual(panel().disposed, true);
			assert.ok(current().stdin.writableEnded);
			assert.strictEqual(host.statusBar.visible, false);
		});

		test("its buttons and touches reach the stream", async () => {
			const streamId = await preview("Hoge");
			current().commands();
			panel().send({ type: "nextPreview", streamId });
			panel().send({ type: "forceRebuild", streamId });
			panel().send({ type: "touchDown", streamId, x: 0.5, y: 0.25 });
			panel().send({ type: "text", streamId, value: "a" });
			assert.deepStrictEqual(current().commands(), [
				{ streamId, nextPreview: {} },
				{ streamId, forceRebuild: {} },
				{ streamId, input: { touchDown: { x: 0.5, y: 0.25 } } },
				{ streamId, input: { text: { value: "a" } } },
			]);
		});

		test("the status bar names a file that is still shown", async () => {
			await preview("Hoge");
			const fuga = await preview("Fuga");
			panel().send({ type: "removeStream", streamId: fuga });
			await settle();
			assert.strictEqual(host.statusBar.text, "$(eye) axe: Hoge.swift");
		});

		test("another simulator replaces the card, not the panel", async () => {
			const old = await preview("Hoge");
			current().commands();
			panel().send({ type: "changeDevice", streamId: old });
			await pickSimulator("iPad", "iOS 26");
			await waitFor("the new card", () => card("Hoge")?.deviceName === "iPad");
			await settle();

			const [removed, added] = current().commands();
			assert.deepStrictEqual(removed, { streamId: old, removeStream: {} });
			assert.deepStrictEqual(added.addStream, {
				file: fileOf("Hoge"),
				deviceType: "type.iPad",
				runtime: "runtime.26",
			});
			assert.deepStrictEqual(fileNames(), ["Hoge.swift"]);
			assert.strictEqual(host.panels.length, 1);
			assert.strictEqual(processes.length, 1);

			open("Fuga");
			(await question(/Fuga\.swift/)).answer("Add");
			await settle();
			assert.strictEqual(card("Fuga")?.deviceName, "iPad");
		});

		test("a card that is gone before the choice of a simulator stays gone", async () => {
			const streamId = await preview("Hoge");
			panel().send({ type: "changeDevice", streamId });
			const device = await question(/device type/);
			panel().dispose();
			device.answer("iPad");
			(await question(/runtime/)).answer("iOS 26");
			await settle();
			assert.strictEqual(host.panels.length, 1);
			assert.strictEqual(processes.length, 1);
		});
	});

	suite("commands", () => {
		test("showing a file again replaces its card", async () => {
			const old = await preview("Hoge");
			const streamId = await preview("Hoge", "iPad");
			assert.notStrictEqual(streamId, old);
			assert.deepStrictEqual(fileNames(), ["Hoge.swift"]);
			assert.strictEqual(card("Hoge")?.deviceName, "iPad");
		});

		test("next and rebuild reach every stream", async () => {
			const ids = [await preview("Hoge"), await preview("Fuga")];
			current().commands();
			host.runCommand("axe.nextPreview");
			host.runCommand("axe.rebuildPreview");
			assert.deepStrictEqual(current().commands(), [
				...ids.map((streamId) => ({ streamId, nextPreview: {} })),
				...ids.map((streamId) => ({ streamId, forceRebuild: {} })),
			]);
		});

		for (const step of [/device type/, /runtime/]) {
			test(`nothing starts without a choice of ${step.source}`, async () => {
				open("Hoge");
				host.runCommand("axe.showPreview");
				if (step.source === "runtime") {
					(await question(/device type/)).answer("iPhone");
				}
				(await question(step)).answer();
				await settle();
				assert.strictEqual(processes.length, 0);
				assert.strictEqual(host.panels.length, 0);
				assert.deepStrictEqual(errors(), []);
			});
		}

		test("showing a preview needs a file", async () => {
			host.leaveEditor();
			host.runCommand("axe.showPreview");
			await settle();
			assert.deepStrictEqual(host.questions, []);
			assert.strictEqual(host.panels.length, 0);
		});

		test("the user learns why there are no simulators", async () => {
			open("Hoge");
			axe.setDevices("[]");
			host.runCommand("axe.showPreview");
			await question(/No available device types/);

			axe.setDevices("not json");
			host.runCommand("axe.showPreview");
			await question(/Failed to list available device types/);

			host.changeSetting("axe.executablePath", "/missing/axe");
			host.runCommand("axe.showPreview");
			await question(/Failed to list .*ENOENT/);
		});
	});

	suite("events of axe", () => {
		test("frames and progress appear on the card", async () => {
			const streamId = await preview("Hoge");
			await emit({ streamId, streamStatus: { phase: "building" } });
			assert.deepStrictEqual(card("Hoge")?.status, { phase: "building" });

			await emit({ streamId, frame: { device: "", file: "", data: "AAAA" } });
			assert.deepStrictEqual(card("Hoge")?.frame, { data: "AAAA" });
		});

		test("the Next button needs more than one preview", async () => {
			const streamId = await preview("Hoge");
			await emit({ streamId, streamStarted: { previewCount: 1 } });
			assert.deepStrictEqual(card("Hoge")?.showNextButton, { visible: false });
			await emit({ streamId, streamStarted: { previewCount: 2 } });
			assert.deepStrictEqual(card("Hoge")?.showNextButton, { visible: true });
		});

		test("a failed stream says why", async () => {
			const streamId = await preview("Hoge");
			await fail(streamId);
			assert.match(
				JSON.stringify(card("Hoge")),
				/Build failed.*error: no such module/,
			);
			assert.match(host.output, /error: no such module/);
		});

		test("the user learns about a crash", async () => {
			await preview("Hoge");
			current().exit(2);
			await question(/axe stopped.*code 2/);
			assert.deepStrictEqual(fileNames(), []);
			assert.strictEqual(host.statusBar.text, "$(error) axe: error");
			assert.strictEqual(host.statusBar.visible, true);
		});

		test("warns about another version of the protocol", async () => {
			await preview("Hoge");
			await emit({ hello: { protocolVersion: 1 } });
			assert.deepStrictEqual(host.questions, []);
			await emit({ hello: { protocolVersion: 2 } });
			await question(/protocol version \(2\)/);
		});

		test("other output goes to the output channel", async () => {
			await preview("Hoge");
			current().stdout.write("panic: oh no\n");
			await emit({ protocolError: { message: "invalid command" } });
			assert.match(host.output, /panic: oh no/);
			assert.match(host.output, /invalid command/);
		});

		test("a failed stream starts again with its file", async () => {
			await fail(await preview("Hoge"));
			open("Fuga");
			await waitFor("the card", () => card("Fuga"));
			assert.deepStrictEqual(fileNames(), ["Fuga.swift"]);

			await fail(card("Fuga")?.streamId as string);
			open("Hoge");
			await waitFor("the card", () => card("Hoge"));
			assert.deepStrictEqual(fileNames(), ["Hoge.swift"]);
		});

		test("the buttons of a failed stream start it again", async () => {
			const failed = await preview("Hoge");
			await fail(failed);
			current().commands();

			panel().send({ type: "forceRebuild", streamId: failed });
			await settle();
			const again = card("Hoge")?.streamId as string;
			const [, added] = current().commands();
			assert.strictEqual(added?.streamId, again);
			assert.deepStrictEqual(added.addStream, {
				file: fileOf("Hoge"),
				deviceType: "type.iPhone",
				runtime: "runtime.18",
			});

			await fail(again);
			panel().send({ type: "changeDevice", streamId: again });
			await pickSimulator("iPad");
			await waitFor("the new card", () => card("Hoge")?.deviceName === "iPad");
			assert.deepStrictEqual(fileNames(), ["Hoge.swift"]);
		});
	});

	test("uses a changed path of the executable for the next start", async () => {
		await preview("Hoge");
		panel().dispose();
		const other = new FakeAxe();
		host.changeSetting("axe.executablePath", other.path);
		await preview("Fuga");
		assert.deepStrictEqual(commandsOfSpawn, [axe.path, other.path]);
		other.remove();
	});
});
