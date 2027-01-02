import * as assert from "node:assert";
import * as path from "node:path";
import * as vscode from "vscode";
import { FakeAxe, fakeDevices } from "../fakeAxe";
import { FakeServer } from "../fakeServer";
import { waitFor } from "../waitFor";
import { clickIntoPanel } from "./click";

// The unit tests use a fake of the "vscode" module. These show that the extension also works with the
// real module, from the first file to the end of the CLI process, and with what only VS Code itself
// does: it moves the focus, and it hides questions.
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
			.find((tab) => tab.label === "axe Preview");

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

	/** Opens a file and shows it, on the first simulator. */
	async function preview(name: string): Promise<void> {
		await open(name);
		await waitFor(
			"the request for the file",
			async () => {
				// The first test has to choose: it accepts the device and then the runtime, once the lists are open.
				if (!hasChosen) {
					hasChosen = true;
					void run("axe.showPreview");
				}
				await run("workbench.action.acceptSelectedQuickOpenItem");
				return server.requests.length > 0;
			},
			15_000,
		);
		assert.deepStrictEqual(server.requests.splice(0), [
			{
				method: "POST",
				path: "previews",
				body: {
					file: fileOf(name).fsPath,
					deviceType: fakeDevices[0].identifier,
					runtime: fakeDevices[0].runtimes[0].identifier,
				},
			},
		]);
		await waitFor("the panel", previewTab);
	}
	let hasChosen = false; // The extension remembers the simulator.

	const pause = (ms: number) =>
		new Promise((resolve) => setTimeout(resolve, ms));

	test("previews a file and ends the CLI with the panel", async () => {
		await preview("HogeView");
		assert.strictEqual(axe.ended, false);
		await vscode.window.tabGroups.close(previewTab() as vscode.Tab);
		await waitFor("the end of the CLI", () => axe.ended);
	});

	suite("the panel stays closed when it had the focus", () => {
		const closings = {
			"the last preview is gone": async () => {
				server.previews = [];
				server.sendPreviews();
			},
			"the user closes it": () => run("workbench.action.closeActiveEditor"),
		};
		/** Opens something in the group of the panel, and returns the file that is there without the panel. */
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
					await run("workbench.action.focusSecondEditorGroup");
					await run("workbench.action.openEditorAtIndex1");
					await waitFor("the panel in front", () => previewTab()?.isActive);
					assert.strictEqual(previewTab()?.group.viewColumn, Two);
					assert.strictEqual(
						previewTab()?.group.tabs.length,
						next === "HogeView" ? 1 : 2,
					);
					await waitFor(
						"the focus in the panel",
						async () => {
							// The first click may only bring the window of the tests to the front.
							await run("workbench.action.focusFirstEditorGroup");
							await clickIntoPanel();
							for (let i = 0; i < 10 && vscode.window.activeTextEditor; i++) {
								await pause(100); // until VS Code tells it
							}
							return !vscode.window.activeTextEditor;
						},
						15_000,
					);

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

	test("asks again after a question was hidden", async () => {
		await preview("HogeView");
		await open("FugaView");
		await run("notifications.hideToasts");
		await open("PiyoView");
		await waitFor(
			"the other file",
			() => activeFile() === fileOf("PiyoView").fsPath,
		);
		await run("notification.acceptPrimaryAction"); // only one question
		await waitFor("the change of the file", () => server.requests.length);
		const [{ method, body }] = server.requests;
		assert.strictEqual(method, "PATCH");
		assert.strictEqual(
			(body as { file: string }).file,
			fileOf("PiyoView").fsPath,
		);
	});
});
