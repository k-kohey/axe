import * as assert from "node:assert";
import * as path from "node:path";
import * as vscode from "vscode";
import { FakeAxe, fakeDevices } from "../fakeAxe";
import { waitFor } from "../waitFor";

// The unit tests use a fake of the "vscode" module. This one shows that the extension also works
// with the real module.
suite("extension in VS Code", () => {
	let axe: FakeAxe;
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
		await setExecutablePath(axe.path);
	});

	teardown(async () => {
		await setExecutablePath(undefined);
		axe.remove();
	});

	test("previews a file", async () => {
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
			"the command for the chosen simulator",
			async () => {
				// Accepts the device and then the runtime, once the lists are open.
				await vscode.commands.executeCommand(
					"workbench.action.acceptSelectedQuickOpenItem",
				);
				return axe.commands().length > 0;
			},
			15_000,
		);
		assert.deepStrictEqual(axe.commands()[0].addStream, {
			file: file.fsPath,
			deviceType: fakeDevices[0].identifier,
			runtime: fakeDevices[0].runtimes[0].identifier,
		});

		await waitFor("the panel", previewTab);
	});
});
