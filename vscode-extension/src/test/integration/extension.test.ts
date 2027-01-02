import * as assert from "node:assert";
import * as path from "node:path";
import * as vscode from "vscode";
import { FakeAxe, fakeDevices } from "../fakeAxe";
import { FakeServer } from "../fakeServer";
import { waitFor } from "../waitFor";

// The unit tests use a fake of the "vscode" module. This one shows that the extension also works
// with the real module, from the first file to the end of the CLI process.
suite("extension in VS Code", () => {
	let axe: FakeAxe;
	let server: FakeServer;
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
		await setExecutablePath(undefined);
		server.stop();
		axe.remove();
	});

	test("previews a file and ends the CLI with the panel", async () => {
		const file = vscode.Uri.file(
			path.join(path.dirname(axe.path), "HogeView.swift"),
		);
		await vscode.workspace.fs.writeFile(
			file,
			Buffer.from("#Preview { HogeView() }"),
		);
		await vscode.window.showTextDocument(file);
		await vscode.commands.executeCommand("axe.showPreview");

		await waitFor(
			"the request for the chosen simulator",
			async () => {
				// Accepts the device and then the runtime, once the lists are open.
				await vscode.commands.executeCommand(
					"workbench.action.acceptSelectedQuickOpenItem",
				);
				return server.requests.length > 0;
			},
			15_000,
		);
		assert.deepStrictEqual(server.requests[0].body, {
			file: file.fsPath,
			deviceType: fakeDevices[0].identifier,
			runtime: fakeDevices[0].runtimes[0].identifier,
		});

		await waitFor("the panel", previewTab);
		assert.strictEqual(axe.ended, false);
		await vscode.window.tabGroups.close(previewTab() as vscode.Tab);
		await waitFor("the end of the CLI", () => axe.ended);
	});
});
