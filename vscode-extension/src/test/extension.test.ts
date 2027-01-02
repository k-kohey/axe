import * as assert from "node:assert";
import { JSDOM } from "jsdom";
import type * as vscode from "vscode";
import { activate, deactivate } from "../extension";
import { FakeAxe } from "./fakeAxe";
import { FakeProcess } from "./fakeProcess";
import { FakeServer } from "./fakeServer";
import { env, host, type Question, workspace } from "./fakeVscode";
import { waitFor } from "./waitFor";

suite("extension", () => {
	const subscriptions: vscode.Disposable[] = [];
	let axe: FakeAxe;
	let server: FakeServer;
	let processes: FakeProcess[];
	let spawned: { command: string; args: string[] }[];

	// One for all tests, because macOS checks every new executable, which takes long.
	suiteSetup(() => {
		axe = new FakeAxe();
	});
	suiteTeardown(() => axe.remove());

	setup(async () => {
		host.reset();
		server = new FakeServer();
		await server.start();
		host.settings["axe.executablePath"] = axe.path;
		processes = [];
		spawned = [];
		start();
	});

	const start = () =>
		activate(
			{ subscriptions } as unknown as vscode.ExtensionContext,
			(command, args) => {
				spawned.push({ command, args });
				processes.push(new FakeProcess());
				current().stdout.write(server.hello);
				return current();
			},
		);
	function stop() {
		for (const disposable of subscriptions.splice(0)) disposable.dispose();
		deactivate();
	}

	teardown(() => {
		stop();
		for (const process of processes) process.exit(0);
		server.stop();
	});

	const settle = () => new Promise((resolve) => setImmediate(resolve));
	const nothingHappens = () =>
		new Promise((resolve) => setTimeout(resolve, 30));
	const fileOf = (name: string) => `/my app/${name}.swift`;
	const text = "import SwiftUI\n#Preview { HogeView() }";
	const open = (name: string) => host.openFile(fileOf(name), text);
	const current = () => processes[processes.length - 1];
	const panel = () => host.panels[host.panels.length - 1];

	/** Waits for a question to the user, and takes it off the screen. */
	async function question(text: RegExp): Promise<Question> {
		const find = () => host.questions.findIndex((q) => text.test(q.text));
		await waitFor(`the question ${text}`, () => find() >= 0);
		return host.questions.splice(find(), 1)[0];
	}
	const offer = /^This file contains #Preview/;
	const accept = async () => (await question(offer)).answer("Start Preview");

	/** Waits until axe shows these files, each in its tab. */
	const shown = (...names: string[]) =>
		waitFor(`previews of ${names}`, () => {
			const files = server.previews.map((p) => p.file);
			return (
				files.join() === names.map(fileOf).join() &&
				host.panels.filter((p) => !p.disposed && p.url).length === names.length
			);
		});

	/** Opens the first file of a window. */
	async function preview(name: string): Promise<void> {
		open(name);
		await accept();
		await shown(name);
		server.take();
	}

	test("starts with the file that is already open, and leaves nothing behind", async () => {
		stop();
		open("Hoge");
		start();
		await accept();
		await shown("Hoge");
		assert.strictEqual(host.statusBar.text, "$(eye) axe: Hoge.swift");
		assert.strictEqual(host.statusBar.visible, true);

		stop();
		await settle();
		assert.deepStrictEqual(current().signals, ["SIGTERM"]);
		assert.ok(panel().disposed);
		assert.strictEqual(host.statusBar.visible, false);
		open("Fuga");
		await settle();
		assert.deepStrictEqual(host.questions, []);
	});

	test("starts axe with the settings of the user", async () => {
		host.settings["axe.project"] = "/my app/App.xcodeproj";
		await preview("Hoge");
		const project = ["--project", "/my app/App.xcodeproj"];
		assert.deepStrictEqual(spawned, [
			{ command: axe.path, args: ["preview", "serve", ...project] },
		]);
	});

	suite("opening a file", () => {
		test("asks once, and then the tab goes on to each file", async () => {
			await preview("Hoge");
			open("Fuga");
			await shown("Fuga");
			assert.deepStrictEqual(server.take(), ["PATCH previews/1"]);
			assert.deepStrictEqual(host.questions, []);
			assert.strictEqual(processes.length, 1);
			assert.strictEqual(host.panels.length, 1);
		});

		test("starts nothing when the user dismisses the question", async () => {
			open("Hoge");
			(await question(offer)).answer();
			await settle();
			assert.strictEqual(processes.length, 0);
			assert.strictEqual(host.panels.length, 0);
		});

		test("does nothing for files without a new preview", async () => {
			await preview("Hoge");
			host.openFile("/my app/Text.swift", "struct Text {}");
			host.openFile("/my app/notes.md", text, "markdown");
			host.openFile("Untitled-1", text, "swift", "untitled");
			host.openFile("/my app/Fuga.swift", text, "swift", "git");
			host.leaveEditor();
			open("Hoge");
			await nothingHappens();
			assert.deepStrictEqual(server.take(), []);
			assert.deepStrictEqual(host.questions, []);
		});

		test("leaves out the ones of other projects, unless the user asks", async () => {
			workspace.workspaceFolders = [{ uri: { fsPath: "/my app" } }];
			await preview("Hoge");
			host.openFile("/other/Fuga.swift", text);
			await nothingHappens();
			assert.deepStrictEqual(server.take(), []);
			host.runCommand("axe.showPreview");
			await waitFor("the request", () => server.requests.length);
			assert.strictEqual(server.previews[0].file, "/other/Fuga.swift");
		});

		test("asks about the newest file when the user moves on", async () => {
			open("Hoge");
			open("Fuga");
			assert.strictEqual(host.questions.length, 1, "one question at a time");
			await accept();
			await shown("Fuga");
		});

		test("takes an answer for the file that the user is at", async () => {
			open("Hoge");
			const first = await question(offer);
			open("Fuga");
			host.questions = [];
			open("Piyo");
			await accept();
			first.answer("Start Preview"); // VS Code has dismissed it
			await shown("Piyo");

			stop();
			server.previews = [];
			host.questions = [];
			start();
			const answer = await question(offer);
			host.openFile("/my app/notes.md", "", "markdown");
			answer.answer("Start Preview");
			await shown("Piyo");
		});

		test("does not ask again when only the focus comes back", async () => {
			open("Hoge");
			(await question(offer)).answer();
			host.leaveEditor();
			open("Hoge");
			host.openFile("axe", "[axe] terminated", "Log", "output");
			open("Hoge");
			await settle();
			assert.deepStrictEqual(host.questions, []);

			host.closeFile(fileOf("Hoge"));
			open("Hoge");
			await question(offer);
		});
	});

	suite("the tab", () => {
		test("starts again with the next file after the user has closed it", async () => {
			await preview("Hoge");
			panel().dispose();
			await waitFor("the signal", () => current().signals.length);
			assert.deepStrictEqual(current().signals, ["SIGTERM"]);

			server.previews = [];
			open("Fuga");
			await shown("Fuga");
			assert.strictEqual(processes.length, 2);
			assert.strictEqual(host.panels.length, 2);
		});

		test("stays closed when the focus comes back from it", async () => {
			await preview("Hoge");
			panel().click();
			panel().dispose();
			open("Hoge");
			await nothingHappens();
			assert.strictEqual(processes.length, 1);
			assert.strictEqual(host.panels.length, 1);
		});

		test("does not cover what the user has put over it", async () => {
			await preview("Hoge");
			panel().visible = false;
			open("Hoge"); // the focus was in a webview
			host.openFile("/my app/Fuga.swift", "struct Fuga {}"); // has no preview
			open("Hoge");
			await nothingHappens();
			assert.ok(!panel().visible);
			// What it shows changes. The editor is in another column.
			Object.assign(panel(), { viewColumn: 2 });
			open("Piyo");
			assert.ok(panel().visible);
		});

		test("becomes current with its file, also when the user comes back to that", async () => {
			await preview("Hoge");
			host.runCommand("axe.showPreviewInNewTab");
			await shown("Hoge", "Hoge");
			open("Fuga"); // in the second one
			await shown("Hoge", "Fuga");
			server.take();
			host.panels[0].click();
			open("Fuga"); // only gets the focus
			host.runCommand("axe.nextPreview");
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.take(), ["POST previews/2/next"]);
		});
	});

	suite("commands", () => {
		test("show the file again, and start without a question", async () => {
			open("Hoge");
			host.runCommand("axe.showPreview");
			await shown("Hoge");
			server.take();
			panel().visible = false;
			host.runCommand("axe.showPreview");
			assert.ok(panel().visible);
			open("Fuga");
			await shown("Fuga");
			assert.deepStrictEqual(server.take(), ["PATCH previews/1"]);
		});

		test("open another tab, also while the focus is in one", async () => {
			await preview("Hoge");
			panel().click();
			host.runCommand("axe.showPreviewInNewTab");
			await shown("Hoge", "Hoge");
			host.runCommand("axe.rebuildPreview");
			await waitFor("the request", () => server.requests.length === 2);
			assert.deepStrictEqual(server.take(), [
				"POST previews",
				"POST previews/2/rebuild",
			]);
		});

		test("are about the preview that the user is at", async () => {
			await preview("Hoge");
			open("Fuga");
			await shown("Fuga");
			server.change("1", { file: fileOf("Piyo") }); // in the menu of the page
			await waitFor("the title", () => /Piyo/.test(panel().title));
			panel().click();
			host.runCommand("axe.showPreviewInNewTab");
			await shown("Piyo", "Piyo");
		});

		test("need a file", async () => {
			host.runCommand("axe.showPreview");
			await question(/Open a Swift file/);
			host.runCommand("axe.nextPreview");
			host.runCommand("axe.rebuildPreview");
			assert.strictEqual(processes.length, 0);
		});
	});

	suite("axe", () => {
		test("that crashes is an error in the status bar", async () => {
			await preview("Hoge");
			current().exit(2);
			await question(/axe stopped.*code 2/);
			assert.ok(panel().disposed);
			assert.strictEqual(host.statusBar.text, "$(error) axe: error");
			assert.strictEqual(host.statusBar.visible, true);
		});

		test("can move between two starts", async () => {
			await preview("Hoge");
			panel().dispose();
			server.previews = [];
			const other = new FakeAxe();
			host.changeSetting("axe.executablePath", other.path);
			open("Fuga");
			await shown("Fuga");
			assert.deepStrictEqual(
				spawned.map(({ command }) => command),
				[axe.path, other.path],
			);
			other.remove();
		});
	});

	suite("the content of the tab", () => {
		/** Runs the page around that of axe, as VS Code does. */
		async function load(theme: string) {
			await preview("Hoge");
			const { window } = new JSDOM(panel().webview.html, {
				runScripts: "outside-only",
			});
			const { document } = window;
			document.body.className = theme;
			const [script] = document.scripts;
			window.acquireVsCodeApi = () => ({
				postMessage: (message: unknown) => panel().send(message),
			});
			window.eval(script.text);
			const frame = document.querySelector("iframe") as HTMLIFrameElement;
			/** Delivers a message that this window has sent. */
			const receive = (from: unknown, data: unknown) => {
				const source = from as MessageEventSource;
				const event = new window.MessageEvent("message", { source, data });
				window.dispatchEvent(event);
			};
			return { window, document, frame, receive };
		}

		for (const [theme, color] of [
			["vscode-light", "light"],
			["vscode-dark", "dark"],
			["vscode-high-contrast", "dark"],
			["vscode-high-contrast vscode-high-contrast-light", "light"],
		]) {
			test(`has the colors of ${theme}`, async () => {
				const { document, frame } = await load(theme);
				const url = `${server.url}?preview=1`;
				assert.strictEqual(frame.src, `${url}#${color}`);
				document.body.className =
					color === "light" ? "vscode-dark" : "vscode-light";
				await settle();
				const other = color === "light" ? "dark" : "light";
				assert.strictEqual(frame.src, `${url}#${other}`);
			});
		}

		test("allows only the page of axe and its own script", async () => {
			const { document } = await load("vscode-dark");
			const policy = document.querySelector("meta")?.content ?? "";
			const { nonce } = document.scripts[0];
			assert.strictEqual(
				policy,
				`default-src 'none'; frame-src ${new URL(server.url).origin}; style-src 'nonce-${nonce}'; script-src 'nonce-${nonce}'`,
			);
			assert.match(nonce ?? "", /^\w{32}$/);
		});

		test("passes the keys of axe's page on to VS Code, and no others", async () => {
			const { window, frame, receive } = await load("vscode-dark");
			const keys: string[] = [];
			for (const type of ["keydown", "keyup"] as const) {
				window.addEventListener(type, (e) =>
					keys.push(`${type} ${e.key} ${e.code} ${e.metaKey} ${e.shiftKey}`),
				);
			}
			const init = { key: "v", code: "KeyV", metaKey: true, shiftKey: true };
			const data = { type: "keydown", ...init };
			const { contentWindow } = frame;
			if (contentWindow) contentWindow.postMessage = () => {};
			for (const from of [window, null, contentWindow]) receive(from, data);
			receive(contentWindow, { ...data, type: "keyup", shiftKey: false });
			assert.deepStrictEqual(keys, [
				"keydown v KeyV true true",
				"keyup v KeyV true false",
			]);
			assert.deepStrictEqual(panel().posted, []);
		});

		test("gives the text from the clipboard to the page of axe", async () => {
			const { frame, receive } = await load("vscode-dark");
			const contentWindow = frame.contentWindow as Window;
			const key = { type: "keydown", key: "v", metaKey: true };
			receive(contentWindow, { ...key, isPaste: false });
			await nothingHappens();
			assert.deepStrictEqual(panel().posted, []);
			receive(contentWindow, { ...key, isPaste: true });
			await waitFor("the text", () => panel().posted.length);
			const received: unknown[][] = [];
			contentWindow.postMessage = (...message: unknown[]) =>
				received.push(message);
			receive(null, panel().posted[0]); // VS Code hides its own window
			const { origin } = new URL(server.url);
			assert.deepStrictEqual(received, [["from the clipboard", origin]]);

			panel().send("paste");
			panel().dispose();
			await settle();
			assert.strictEqual(panel().posted.length, 1);
		});

		test("gives the focus to the page of axe", async () => {
			const { window, frame } = await load("vscode-dark");
			let hasFocus = false;
			(frame.contentWindow as Window).focus = () => {
				hasFocus = true;
			};
			window.dispatchEvent(new window.FocusEvent("focus"));
			await waitFor("the focus", () => hasFocus);
		});

		test("comes from the address that the user's computer reaches", async () => {
			env.remote = "127.0.0.1:7777"; // Remote - SSH forwards the port
			await preview("Hoge");
			assert.strictEqual(
				panel().url?.href,
				"http://127.0.0.1:7777/secret/?preview=1",
			);
			assert.match(panel().webview.html, /frame-src http:\/\/127.0.0.1:7777;/);

			env.remote = "https://hoge.example";
			host.runCommand("axe.showPreviewInNewTab");
			await shown("Hoge", "Hoge");
			assert.strictEqual(
				panel().url?.href,
				"https://hoge.example/secret/?preview=2",
			);
		});
	});
});
