import * as assert from "node:assert";
import * as path from "node:path";
import type * as vscode from "vscode";
import { activate, deactivate } from "../extension";
import type { Preview } from "../generated/preview";
import { FakeAxe } from "./fakeAxe";
import { FakeProcess } from "./fakeProcess";
import { FakeServer } from "./fakeServer";
import { host, type Question } from "./fakeVscode";
import { waitFor } from "./waitFor";

suite("extension", () => {
	const remembered = new Map<string, unknown>();
	const context = {
		extensionPath: path.join(__dirname, "..", ".."),
		subscriptions: [] as vscode.Disposable[],
		globalState: {
			get: (key: string, fallback: unknown) => remembered.get(key) ?? fallback,
			update: async (key: string, value: unknown) => {
				remembered.set(key, value);
			},
		},
	};
	let axe: FakeAxe;
	let server: FakeServer;
	let processes: FakeProcess[];
	let commandsOfSpawn: string[];

	// One for all tests, because macOS checks every new executable, which takes long.
	suiteSetup(() => {
		axe = new FakeAxe();
	});
	suiteTeardown(() => axe.remove());

	setup(async () => {
		host.reset();
		server = new FakeServer();
		await server.start();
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
			current().stdout.write(server.hello);
			return current();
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
		server.stop();
	});

	const selectSimulator = /Select a simulator/;
	const previewFile = /Preview this file/;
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

	/** Runs "axe: Show Preview" for a file, and returns the ID of its preview. */
	async function preview(name: string, device?: string): Promise<string> {
		open(name);
		for (const q of host.questions.splice(0)) q.answer();
		await settle();
		host.runCommand("axe.showPreview");
		await pickSimulator(device);
		await shown(name);
		server.take();
		return card(name)?.id as string;
	}

	/** The cards that the page shows. */
	function cards(): Preview[] {
		const messages = panel()?.posted ?? [];
		const last = messages.filter((m) => m.type === "previews").pop();
		return panel()?.disposed ? [] : ((last?.previews as Preview[]) ?? []);
	}
	const card = (name: string) => cards().find((c) => c.file === fileOf(name));
	/** Waits until axe shows these files, and the page too. */
	const shown = (...names: string[]) =>
		waitFor(`cards for ${names}`, () => {
			const list = (all: Preview[]) => all.map((p) => [p.id, p.file]).join();
			const files = server.previews.map((p) => p.file);
			return (
				files.join() === names.map(fileOf).join() &&
				list(cards()) === list(server.previews)
			);
		});
	const panel = () => host.panels[host.panels.length - 1];
	const current = () => processes[processes.length - 1];
	const errors = () =>
		host.questions.filter((q) => q.kind === "error").map((q) => q.text);
	const nothingHappens = () =>
		new Promise((resolve) => setTimeout(resolve, 30));

	/** Changes what axe reports about a preview. */
	async function change(id: string, state: Partial<Preview>): Promise<void> {
		server.change(id, state);
		const [[name, value]] = Object.entries(state);
		await waitFor("the change", () =>
			cards().some((c) => c.id === id && c[name as keyof Preview] === value),
		);
	}
	const fail = (id: string) =>
		change(id, { phase: "stopped", message: "Build failed" });

	test("starts with the file that is already open, and leaves nothing behind", async () => {
		stop();
		open("Hoge");
		start();
		(await question(selectSimulator)).answer("Select Simulator");
		await pickSimulator();
		await shown("Hoge");

		stop();
		assert.deepStrictEqual(current().signals, ["SIGTERM"]);
		assert.ok(panel().disposed);
		assert.strictEqual(host.statusBar.visible, false);
		open("Fuga");
		await settle();
		assert.deepStrictEqual(host.questions, []);
	});

	suite("opening a file", () => {
		test("asks for a simulator once, and then uses it for other files", async () => {
			open("Hoge");
			(await question(selectSimulator)).answer("Select Simulator");
			await pickSimulator("iPad", "iOS 26");
			await shown("Hoge");
			assert.strictEqual(card("Hoge")?.deviceName, "iPad");

			open("Fuga");
			(await question(previewFile)).answer("Add");
			await waitFor("the other file", () => server.previews.length === 2);
			const device = { deviceType: "type.iPad", runtime: "runtime.26" };
			assert.deepStrictEqual(
				server.requests.map((r) => r.body),
				[
					{ file: fileOf("Hoge"), ...device },
					{ file: fileOf("Fuga"), ...device },
				],
			);
			await shown("Hoge", "Fuga");
			assert.strictEqual(processes.length, 1);
		});

		test("can replace the other previews", async () => {
			await preview("Piyo", "iPad");
			open("Hoge");
			host.runCommand("axe.showPreview");
			await pickSimulator("iPhone");
			await shown("Piyo", "Hoge");
			server.take();

			for (const q of host.questions.splice(0)) q.answer();
			await settle();
			open("Fuga");
			(await question(previewFile)).answer("Clear & Add");
			await shown("Fuga");
			assert.deepStrictEqual(server.take(), [
				"DELETE previews/1",
				"PATCH previews/2",
			]);

			open("Fuga");
			await settle();
			assert.deepStrictEqual(host.questions, [], "the file is previewed now");
		});

		test("starts nothing when the user dismisses the question", async () => {
			open("Hoge");
			(await question(selectSimulator)).answer();
			await settle();
			assert.strictEqual(processes.length, 0);

			await preview("Hoge");
			open("Fuga");
			(await question(previewFile)).answer();
			await nothingHappens();
			assert.deepStrictEqual(server.take(), []);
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
			open("Fuga");
			(await question(selectSimulator)).answer("Select Simulator");
			await pickSimulator();
			await shown("Fuga");

			open("Hoge");
			open("Piyo");
			(await question(previewFile)).answer("Add");
			await shown("Fuga", "Piyo");
			assert.deepStrictEqual(host.questions, [], "one question at a time");

			open("Hoge");
			open("Foo");
			open("Hoge");
			(await question(previewFile)).answer("Add");
			await shown("Fuga", "Piyo", "Hoge");
		});

		test("does not ask again when only the focus comes back", async () => {
			open("Hoge");
			(await question(selectSimulator)).answer();
			host.leaveEditor();
			open("Hoge");
			host.openFile("axe", "[axe] terminated", "Log", "output");
			open("Hoge");
			await settle();
			assert.deepStrictEqual(host.questions, []);

			host.closeFile(fileOf("Hoge"));
			open("Hoge");
			await question(selectSimulator);
		});

		test("takes an answer for the file that the user is at", async () => {
			await preview("Hoge");
			open("Fuga");
			open("Hoge");
			(await question(previewFile)).answer("Clear & Add");
			await settle();
			assert.deepStrictEqual(
				server.previews.map((p) => p.file),
				[fileOf("Hoge")],
			);

			open("Fuga");
			host.openFile("/app/notes.md", "", "markdown");
			(await question(previewFile)).answer("Add");
			await shown("Hoge", "Fuga");
		});
	});

	suite("the panel", () => {
		test("closing it ends axe, and the next file starts again", async () => {
			await preview("Hoge");
			panel().dispose();
			assert.deepStrictEqual(current().signals, ["SIGTERM"]);

			server.previews = [];
			open("Fuga");
			await waitFor("another process", () => processes.length === 2);
			await shown("Fuga");
			assert.strictEqual(host.panels.length, 2);
		});

		test("stays closed when the focus comes back from it", async () => {
			await preview("Hoge");
			host.leaveEditor();
			panel().dispose();
			open("Hoge");
			await settle();
			assert.strictEqual(processes.length, 1);
			assert.strictEqual(host.panels.length, 1);
		});

		test("remembers the sizes of the devices", async () => {
			await preview("Hoge");
			panel().send({ type: "sizes", sizes: { iPhone: 500 } });
			panel().dispose();
			server.previews = [];
			open("Fuga");
			await shown("Fuga");
			assert.strictEqual(host.panels.length, 2);
			assert.deepStrictEqual(
				panel().posted.find((m) => m.type === "sizes"),
				{ type: "sizes", sizes: { iPhone: 500 } },
			);
		});

		test("removing the last card closes it and ends axe", async () => {
			const hoge = await preview("Hoge");
			open("Fuga");
			(await question(previewFile)).answer("Add");
			await shown("Hoge", "Fuga");

			panel().send({ type: "remove", id: hoge });
			await shown("Fuga");
			assert.strictEqual(panel().disposed, false);
			assert.strictEqual(host.statusBar.text, "$(eye) axe: Fuga.swift");
			assert.strictEqual(host.statusBar.visible, true);

			panel().send({ type: "remove", id: card("Fuga")?.id });
			assert.strictEqual(panel().disposed, true);
			assert.deepStrictEqual(current().signals, ["SIGTERM"]);
			assert.strictEqual(host.statusBar.visible, false);
		});

		test("its buttons and touches reach axe", async () => {
			const id = await preview("Hoge");
			panel().send({ type: "next", id });
			panel().send({ type: "rebuild", id });
			panel().send({ type: "touchDown", id, x: 0.5, y: 0.25 });
			await waitFor("the requests", () => server.requests.length === 3);
			const [, , touch] = server.requests;
			assert.deepStrictEqual(touch.body, {
				inputs: [{ touchDown: { x: 0.5, y: 0.25 } }],
			});
			assert.deepStrictEqual(server.take(), [
				`POST previews/${id}/next`,
				`POST previews/${id}/rebuild`,
				`POST previews/${id}/input`,
			]);
		});

		test("another simulator replaces the one of the card", async () => {
			const id = await preview("Hoge");
			panel().send({ type: "changeDevice", id });
			await pickSimulator("iPad", "iOS 26");
			await waitFor("the request", () => server.requests.length > 0);
			assert.strictEqual(card("Hoge")?.deviceName, "iPad");
			assert.deepStrictEqual(server.requests, [
				{
					method: "PATCH",
					path: `previews/${id}`,
					body: {
						file: fileOf("Hoge"),
						deviceType: "type.iPad",
						runtime: "runtime.26",
					},
				},
			]);
			assert.strictEqual(host.panels.length, 1);
			assert.strictEqual(processes.length, 1);

			open("Fuga");
			(await question(previewFile)).answer("Add");
			await shown("Hoge", "Fuga");
			assert.strictEqual(card("Fuga")?.deviceName, "iPad");
		});

		test("a card can get its ID from axe while the user chooses a simulator", async () => {
			let answer = () => {};
			server.beforeAnswer = () =>
				new Promise((resolve) => {
					answer = resolve;
				});
			open("Hoge");
			for (const q of host.questions.splice(0)) q.answer();
			await settle();
			host.runCommand("axe.showPreview");
			await pickSimulator();
			await waitFor("the request", () => server.requests.length > 0);
			panel().send({ type: "changeDevice", id: card("Hoge")?.id as string });
			const device = await question(/device type/);
			server.beforeAnswer = async () => {};
			answer();
			await shown("Hoge");
			device.answer("iPad");
			(await question(/runtime/)).answer("iOS 26");
			await waitFor("the device", () => card("Hoge")?.deviceName === "iPad");
		});

		test("a card that is gone before the choice of a simulator stays gone", async () => {
			const id = await preview("Hoge");
			panel().send({ type: "changeDevice", id });
			const device = await question(/device type/);
			panel().dispose();
			device.answer("iPad");
			(await question(/runtime/)).answer("iOS 26");
			await nothingHappens();
			assert.strictEqual(host.panels.length, 1);
			assert.strictEqual(processes.length, 1);
		});
	});

	suite("commands", () => {
		test("showing a file again replaces its card", async () => {
			const id = await preview("Hoge");
			host.runCommand("axe.showPreview");
			await pickSimulator("iPad");
			await waitFor("the request", () => server.requests.length > 0);
			assert.strictEqual(card("Hoge")?.deviceName, "iPad");
			assert.deepStrictEqual(server.take(), [`PATCH previews/${id}`]);
			await shown("Hoge");
		});

		test("next and rebuild reach every preview", async () => {
			await preview("Hoge");
			open("Fuga");
			(await question(previewFile)).answer("Add");
			await shown("Hoge", "Fuga");
			server.take();
			host.runCommand("axe.nextPreview");
			host.runCommand("axe.rebuildPreview");
			await waitFor("the requests", () => server.requests.length === 4);
			assert.deepStrictEqual(server.take(), [
				"POST previews/1/next",
				"POST previews/2/next",
				"POST previews/1/rebuild",
				"POST previews/2/rebuild",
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

	suite("what axe reports", () => {
		test("appears on the card", async () => {
			const id = await preview("Hoge");
			await change(id, { phase: "build_failed", diagnostic: "error: typo" });
			assert.strictEqual(card("Hoge")?.diagnostic, "error: typo");
			server.send("frame", { id, jpeg: "AAAA" });
			await waitFor("the frame", () =>
				panel().posted.some((m) => m.type === "frame"),
			);
			assert.deepStrictEqual(panel().posted.pop(), {
				type: "frame",
				id,
				jpeg: "AAAA",
			});
		});

		test("the user learns about a crash", async () => {
			await preview("Hoge");
			current().exit(2);
			await question(/axe stopped.*code 2/);
			assert.ok(panel().disposed);
			assert.strictEqual(host.statusBar.text, "$(error) axe: error");
			assert.strictEqual(host.statusBar.visible, true);
		});

		test("a preview that has stopped makes room for the next file", async () => {
			const id = await preview("Hoge");
			await fail(id);
			open("Fuga");
			await shown("Fuga");
			await fail(id);
			open("Hoge");
			await shown("Hoge");
			assert.deepStrictEqual(server.take(), [
				`PATCH previews/${id}`,
				`PATCH previews/${id}`,
			]);
		});

		test("the button of one that has stopped starts it again", async () => {
			const id = await preview("Hoge");
			await fail(id);
			host.runCommand("axe.nextPreview"); // has nothing to go on from
			panel().send({ type: "rebuild", id });
			await waitFor("the start", () => card("Hoge")?.phase === "building");
			assert.deepStrictEqual(server.take(), [`POST previews/${id}/rebuild`]);
		});
	});

	test("uses a changed path of the executable for the next start", async () => {
		await preview("Hoge");
		panel().dispose();
		server.previews = [];
		const other = new FakeAxe();
		host.changeSetting("axe.executablePath", other.path);
		await preview("Fuga");
		assert.deepStrictEqual(commandsOfSpawn, [axe.path, other.path]);
		other.remove();
	});
});
