import { spawn as nodeSpawn } from "node:child_process";
import * as vscode from "vscode";
import { type AxeProcess, AxeServer } from "./axeServer";
import { BinaryResolver } from "./binaryResolver";
import { buildArgs, getConfig } from "./config";
import { containsPreview } from "./previewDetector";
import { isPreviewTab, PreviewTabs } from "./previewTabs";
import { StatusBar } from "./statusBar";

export type SpawnFn = (
	command: string,
	args: string[],
	options: { cwd?: string; stdio: ["ignore", "pipe", "pipe"] },
) => AxeProcess;

let tabs: PreviewTabs;
/**
 * The file with a #Preview that the user is at, also while the focus is in a tab with a preview. When it comes back, that
 * does not open the file again.
 */
let currentFile: string | undefined;
/** Whether the user wants previews in this window. Then the files that they open show theirs. */
let isStarted = false;

/** VS Code passes only the context. Tests replace the process of axe. */
export function activate(
	context: vscode.ExtensionContext,
	spawn: SpawnFn = nodeSpawn as unknown as SpawnFn,
): void {
	const output = vscode.window.createOutputChannel("SwiftUI Preview with axe");
	const statusBar = new StatusBar();
	const resolver = new BinaryResolver();
	tabs = new PreviewTabs(
		{
			find: () => resolver.resolve(),
			start: (executablePath, listener) => {
				const args = buildArgs(getConfig());
				output.appendLine(`> ${executablePath} ${args.join(" ")}`);
				output.show(true);
				const process = spawn(executablePath, args, {
					cwd: vscode.workspace.workspaceFolders?.[0]?.uri.fsPath,
					// axe up to 0.0.18 reads commands from stdin. Without any, it ends by itself.
					stdio: ["ignore", "pipe", "pipe"],
				});
				return new AxeServer(process, output, listener);
			},
		},
		statusBar,
		output,
	);

	const command = (name: string, run: () => void) =>
		vscode.commands.registerCommand(`axe.${name}`, run);
	context.subscriptions.push(
		vscode.window.onDidChangeActiveTextEditor(handleEditor),
		vscode.window.tabGroups.onDidChangeTabs(handleClosedTabs),
		command("showPreview", () =>
			start((file) => tabs.show(file, { overEditor: true })),
		),
		command("showPreviewInNewTab", () => start((file) => tabs.open(file))),
		command("nextPreview", () => tabs.next()),
		command("rebuildPreview", () => tabs.rebuild()),
		vscode.workspace.onDidChangeConfiguration((e) => {
			if (e.affectsConfiguration("axe.executablePath")) resolver.clearCache();
		}),
		tabs,
		statusBar,
		output,
	);

	// The one that is already open.
	handleEditor(vscode.window.activeTextEditor);
}

/** Shows the file that the user is at, because they have asked for that. */
function start(show: (file: string) => void): void {
	const uri = vscode.window.activeTextEditor?.document.uri;
	const lastFile = tabs.isActive ? tabs.file : (currentFile ?? tabs.file);
	const file = uri?.scheme === "file" ? uri.fsPath : lastFile;
	if (!file) {
		void vscode.window.showInformationMessage(
			"Open a Swift file with a #Preview first.",
		);
		return;
	}
	isStarted = true;
	show(file);
}

/** Shows the preview of another file that the user opens. */
function handleEditor(editor: vscode.TextEditor | undefined): void {
	if (!editor || editor.document.uri.scheme === "output") {
		return; // The focus is in a tab with a preview, for example, and can come back.
	}
	const { document } = editor;
	const file =
		document.languageId === "swift" &&
		isInProject(document.uri) &&
		containsPreview(document)
			? document.uri.fsPath
			: undefined;
	if (!file) {
		currentFile = undefined;
	} else if (file === currentFile) {
		tabs.select(file); // the user may have been at another tab
	} else {
		currentFile = file;
		if (isStarted) tabs.show(file);
		else void offerPreview(file);
	}
}

/** Whether axe may be able to show a file. The one of a package that the project uses would only end the preview. */
function isInProject(uri: vscode.Uri): boolean {
	const { workspaceFolders, getWorkspaceFolder } = vscode.workspace;
	const isInFolder = !workspaceFolders || getWorkspaceFolder(uri);
	return uri.scheme === "file" && Boolean(isInFolder);
}

/** VS Code reports a closed tab before the editor to which it goes on. */
function handleClosedTabs({ closed }: vscode.TabChangeEvent): void {
	if (closed.some(isPreviewTab)) {
		// The user has not opened what was below the preview.
		const next = vscode.window.tabGroups.activeTabGroup.activeTab;
		currentFile = fileOf(next) ?? currentFile;
	} else if (closed.some((tab) => fileOf(tab) === currentFile)) {
		currentFile = undefined;
	}
}

/** The file of a tab whose editor becomes the active text editor. */
function fileOf(tab: vscode.Tab | undefined): string | undefined {
	const input = tab?.input;
	if (input instanceof vscode.TabInputText) {
		return input.uri.fsPath;
	}
	return input instanceof vscode.TabInputTextDiff
		? input.modified.fsPath
		: undefined;
}

/**
 * Asks whether to start, because that builds the app and starts a simulator.
 *
 * VS Code soon hides a question without an answer, and does not report that. So a question must not hold up the one about
 * the next file. Their text does not name the file, because VS Code replaces a question by another one with the same text.
 * Otherwise they would pile up while the user goes through the files. "This file" is the one that the user is at when they
 * answer.
 */
async function offerPreview(opened: string): Promise<void> {
	const choice = await vscode.window.showInformationMessage(
		"This file contains #Preview.",
		"Start Preview",
	);
	if (choice === "Start Preview") {
		isStarted = true;
		tabs.show(currentFile ?? opened); // the current one can be without a preview now
	}
}

/** VS Code disposes of the subscriptions itself. */
export function deactivate(): void {
	currentFile = undefined;
	isStarted = false;
}
