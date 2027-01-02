import * as assert from "node:assert";
import * as path from "node:path";
import * as vscode from "vscode";
import { FakeAxe } from "../fakeAxe";
import { FakeServer } from "../fakeServer";
import { waitFor } from "../waitFor";
import { clickIntoPage, evaluate, press } from "./input";

// The unit tests use a fake of the "vscode" module. These show that the extension also works with the
// real module, from the first file to the end of the CLI process, and with what only VS Code itself
// does: it moves the focus, hides questions, and shows the page of axe in a frame.
suite("extension in VS Code", () => {
	let axe: FakeAxe;
	let server: FakeServer;
	const run = vscode.commands.executeCommand;
	const setExecutablePath = (value?: string) =>
		vscode.workspace
			.getConfiguration("axe")
			.update("executablePath", value, vscode.ConfigurationTarget.Global);
	const previewTab = () =>
		vscode.window.tabGroups.all
			.flatMap((group) => group.tabs)
			.find((tab) => tab.label.startsWith("Preview "));

	setup(async () => {
		axe = new FakeAxe();
		server = new FakeServer();
		await server.start();
		axe.setHello(server.hello);
		await setExecutablePath(axe.path);
	});

	teardown(async () => {
		await run("workbench.action.closeAllEditors");
		await run("notifications.clearAll");
		await setExecutablePath(undefined);
		await waitFor("the end of the CLI", () => axe.ended);
		server.stop();
		axe.remove();
	});

	const { One, Two } = vscode.ViewColumn;
	const fileOf = (name: string) =>
		vscode.Uri.file(path.join(path.dirname(axe.path), `${name}.swift`));
	async function write(name: string): Promise<vscode.Uri> {
		const text = Buffer.from(`#Preview { ${name}() }`);
		await vscode.workspace.fs.writeFile(fileOf(name), text);
		return fileOf(name);
	}
	const open = async (name: string, viewColumn = One) =>
		vscode.window.showTextDocument(await write(name), {
			viewColumn,
			preview: false,
		});
	const activeFile = () =>
		vscode.window.activeTextEditor?.document.uri.fsPath ?? "";

	/** Opens a file, and waits until its tab shows the page of axe. */
	async function preview(name: string): Promise<void> {
		await open(name);
		await waitForPage(name);
		assert.deepStrictEqual(server.requests.splice(0), [
			{
				method: "POST",
				path: "previews",
				body: { file: fileOf(name).fsPath },
			},
		]);
	}
	async function waitForPage(name: string): Promise<void> {
		await waitFor("the tab", () =>
			previewTab()?.label.startsWith(`Preview ${name}.swift`),
		);
		const pages = () =>
			server.previews.map(({ id }) => `?frames=${id}`).slice(-1);
		await waitFor(
			"the page",
			() => [...server.listeners.values()].includes(pages()[0]),
			15_000,
		);
	}
	const pause = (ms: number) =>
		new Promise((resolve) => setTimeout(resolve, ms));

	const hasFocus = () => evaluate(server.url, "document.hasFocus()");
	async function clickOnPage(): Promise<void> {
		await waitFor(
			"the focus in the page",
			async () => {
				// The first click may only bring the window of the tests to the front.
				await run("workbench.action.focusFirstEditorGroup");
				await waitFor("the focus in the editor", activeFile);
				await pause(300); // VS Code does not tell the extension about a click before that
				await clickIntoPage();
				for (let i = 0; i < 10; i++) {
					const isInEditor = vscode.window.activeTextEditor !== undefined;
					if (!isInEditor && (await hasFocus())) return true;
					await pause(100); // until VS Code has passed the focus on, and tells it
				}
				return false;
			},
			15_000,
		);
	}

	// The first one, because there is only one question in a window.
	test("asks again after a question was hidden, and then not anymore", async () => {
		await open("HogeView");
		await run("notifications.hideToasts");
		await open("PiyoView");
		await waitFor(
			"the other file",
			() => activeFile() === fileOf("PiyoView").fsPath,
		);
		await waitFor("the tab", async () => {
			await run("notification.acceptPrimaryAction"); // only one question
			return previewTab();
		});
		await waitForPage("PiyoView");
		await open("FugaView");
		await waitForPage("FugaView");
		assert.deepStrictEqual(server.requests, [
			{
				method: "POST",
				path: "previews",
				body: { file: fileOf("PiyoView").fsPath },
			},
			{
				method: "PATCH",
				path: "previews/1",
				body: { file: fileOf("FugaView").fsPath },
			},
		]);
	});

	test("previews a file and ends the CLI with the tab", async () => {
		await preview("HogeView");
		assert.strictEqual(axe.ended, false);
		await vscode.window.tabGroups.close(previewTab() as vscode.Tab);
		await waitFor("the end of the CLI", () => axe.ended);
	});

	test("keys in the page reach the app and VS Code", async () => {
		await preview("HogeView");
		await clickOnPage();
		await press("a");
		await waitFor("the request", () => server.requests.length);
		assert.deepStrictEqual(server.requests, [
			{
				method: "POST",
				path: "previews/1/input",
				body: { inputs: [{ text: { value: "a" } }] },
			},
		]);
		await press("w", { command: true });
		await waitFor("the end of the tab", () => !previewTab());
	});

	// Only on CI, as it replaces what a user has in the clipboard.
	const testOnCI = process.env.CI ? test : test.skip;
	testOnCI("copies from the page and pastes into it", async () => {
		const { clipboard } = vscode.env;
		await preview("HogeView");
		await clickOnPage();
		await clipboard.writeText("日本 a");
		await press("v", { command: true });
		await waitFor("the request", () => server.requests.length);
		await pause(300); // for a second one, which must not come
		assert.deepStrictEqual(
			server.requests.map(({ body }) => body),
			[{ inputs: [{ text: { value: "日本 a" } }] }],
		);

		server.change("1", { phase: "build_failed", diagnostic: "error: typo" });
		await waitFor("the error", () =>
			evaluate(server.url, `document.querySelector(".diagnostic").textContent`),
		);
		await press("a", { command: true });
		await press("c", { command: true });
		await waitFor("the copy", async () =>
			(await clipboard.readText()).includes("error: typo"),
		);
		await clipboard.writeText("");
	});

	test("the page gets the focus when the user goes to the tab", async () => {
		await preview("HogeView");
		await clickOnPage(); // the window has to be at the front
		await run("workbench.action.focusFirstEditorGroup");
		await waitFor("the focus in the editor", activeFile);
		await run("workbench.action.focusSecondEditorGroup");
		await waitFor("the focus in the page", hasFocus);
	});

	test("shows a file beside another one, and brings back a hidden tab", async () => {
		await preview("HogeView");
		await run("axe.showPreviewInNewTab");
		await waitFor("the other preview", () => server.previews.length === 2);
		await open("PiyoView");
		await waitFor(
			"the change",
			() => server.previews[1].file === fileOf("PiyoView").fsPath,
		);
		const tabs = () =>
			vscode.window.tabGroups.all.map(({ activeTab }) => activeTab?.label);
		const expected = ["Hoge", "Piyo"].map(
			(name) => `Preview ${name}View.swift (iPhone)`,
		);
		await waitFor(
			"both tabs",
			() => tabs().join() === ["PiyoView.swift", ...expected].join(),
		);

		const notes = vscode.Uri.file(`${axe.path}.hello`); // any file without a preview
		await vscode.window.showTextDocument(notes, { viewColumn: Two });
		assert.notStrictEqual(tabs()[1], expected[0]);
		await open("HogeView");
		await waitFor("the hidden tab", () => tabs()[1] === expected[0]);
		assert.strictEqual(activeFile(), fileOf("HogeView").fsPath);
	});

	test("files that the user opens from the page do not cover it", async () => {
		/** Opens a file after a click on the first page. Like the explorer and Cmd-P, that names no group. */
		async function openFromPage(name: string): Promise<void> {
			const file = await write(name);
			await clickOnPage();
			await run("vscode.open", file);
			await waitFor("the editor", () => activeFile() === file.fsPath);
			await waitFor(
				"the change",
				() => server.previews[0].file === file.fsPath,
			);
		}
		const tabs = () =>
			vscode.window.tabGroups.all
				.map(({ activeTab }) => activeTab?.label)
				.join();
		await preview("HogeView");
		await openFromPage("PiyoView");
		await waitFor(
			`the file and its preview instead of ${tabs()}`,
			() => tabs() === "PiyoView.swift,Preview PiyoView.swift (iPhone)",
		);

		await run("axe.showPreviewInNewTab");
		await waitFor("the other preview", () => server.previews.length === 2);
		await openFromPage("FugaView");
		const previews = ["Fuga", "Piyo"].map(
			(name) => `Preview ${name}View.swift (iPhone)`,
		);
		await waitFor(
			`the file and both previews instead of ${tabs()}`,
			() => tabs() === ["FugaView.swift", ...previews].join(),
		);
	});

	test("files that the user opens from the page of a new tab do not cover that", async () => {
		await preview("HogeView");
		await clickOnPage();
		await run("axe.showPreviewInNewTab"); // takes over the focus
		await waitFor("the other preview", () => server.previews.length === 2);
		await waitFor("the focus", () => {
			const { viewColumn } = vscode.window.tabGroups.activeTabGroup;
			return viewColumn === vscode.ViewColumn.Three;
		});
		await run("vscode.open", await write("FugaView"));
		const expected = ["FugaView.swift", "Preview Hoge", "Preview Fuga"];
		const labels = () =>
			vscode.window.tabGroups.all.map((g) => g.activeTab?.label ?? "");
		await waitFor(`the file and both previews instead of ${labels()}`, () =>
			expected.every((label, i) => labels()[i]?.startsWith(label)),
		);
	});

	suite("the group of a preview", () => {
		const layout = () =>
			[...vscode.window.tabGroups.all]
				.sort((a, b) => a.viewColumn - b.viewColumn)
				.map(({ tabs }) =>
					tabs.map(({ label }) => label.replace(/View.swift.*/, "")).join("+"),
				)
				.join(" | ");
		const shows = (expected: string) =>
			waitFor(`"${expected}"`, () => layout() === expected).catch((err) => {
				throw new Error(`${err.message} instead of "${layout()}"`);
			});
		/** Goes to a group. The tests do not see the lock, which comes a moment later. */
		async function goTo(group: "First" | "Second" | "Third"): Promise<void> {
			await run(`workbench.action.focus${group}EditorGroup`);
			await pause(300);
		}
		const close = () => run("workbench.action.closeActiveEditor");
		/** Opens a file without naming a group. */
		const openSomewhere = async (name: string) =>
			run("vscode.open", await write(name));

		test("is not locked anymore when it is empty", async () => {
			await preview("HogeView");
			await goTo("Second");
			await goTo("First");
			await close();
			await shows("Preview Hoge");
			await close();
			await shows("");
			await pause(300);
			const notes = vscode.Uri.file(`${axe.path}.hello`); // any file without a preview
			await run("vscode.open", notes);
			await waitFor("the file", activeFile);
			assert.strictEqual(vscode.window.tabGroups.all.length, 1);
		});

		test("stays unlocked when the user has unlocked it", async () => {
			await preview("HogeView");
			await goTo("Second");
			await run("workbench.action.unlockEditorGroup");
			await goTo("First");
			await run("workbench.action.splitEditor");
			await shows("Hoge | Hoge | Preview Hoge");
			await goTo("Third");
			await openSomewhere("FugaView");
			await shows("Hoge | Hoge | Preview Fuga+Fuga");
		});

		test("is locked again after the user has moved the tab away and back", async () => {
			await preview("HogeView");
			await goTo("Second");
			await run("workbench.action.moveEditorToPreviousGroup");
			await shows("Hoge+Preview Hoge");
			await run("workbench.action.moveEditorToNextGroup");
			await shows("Hoge | Preview Hoge");
			await pause(300);
			await openSomewhere("FugaView");
			await shows("Hoge+Fuga | Preview Fuga");
		});

		test("is locked when only previews are left", async () => {
			await preview("HogeView");
			await run("axe.showPreviewInNewTab");
			await shows("Hoge | Preview Hoge | Preview Hoge");
			await close();
			await shows("Preview Hoge | Preview Hoge");
			await goTo("First");
			await goTo("Second");
			await openSomewhere("FugaView");
			await shows("Preview Hoge | Preview Fuga | Fuga");
		});
	});

	suite("the tab stays closed when it had the focus", () => {
		const closings = {
			"the last preview is gone": async () => {
				server.previews = [];
				server.sendPreviews();
			},
			"the user closes it": () => press("w", { command: true }),
		};
		/** Opens something in the group of the tab, and returns the file that is there without the tab. */
		const layouts = {
			"beside the file": async () => "HogeView",
			"above another file": async () => {
				await open("FugaView", Two);
				return "FugaView";
			},
			"above a diff": async () => {
				const [before, after] = [
					await write("OldView"),
					await write("FugaView"),
				];
				await run("vscode.diff", before, after, "diff", {
					viewColumn: Two,
					preview: false,
				});
				return "FugaView";
			},
		};
		for (const [reason, close] of Object.entries(closings)) {
			for (const [layout, arrange] of Object.entries(layouts)) {
				test(`because ${reason}, ${layout}`, async () => {
					await preview("HogeView");
					const next = await arrange();
					await open("HogeView"); // brings the tab to the front again
					await waitFor("the tab in front", () => previewTab()?.isActive);
					await waitForPage("HogeView");
					assert.strictEqual(previewTab()?.group.viewColumn, Two);
					assert.strictEqual(
						previewTab()?.group.tabs.length,
						next === "HogeView" ? 1 : 2,
					);
					await clickOnPage();
					server.requests = [];

					await close();
					await waitFor(
						`the focus in ${next}`,
						() => activeFile() === fileOf(next).fsPath,
					);
					await pause(500); // for what must not happen
					assert.strictEqual(previewTab(), undefined);
					assert.deepStrictEqual(server.requests, []);

					await preview("PiyoView");
				});
			}
		}
	});
});
