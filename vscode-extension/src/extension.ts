import * as fs from "node:fs";
import * as path from "node:path";
import * as vscode from "vscode";
import { BinaryResolver, UserActionPendingError } from "./binaryResolver";
import type { Preview } from "./generated/preview";
import { containsPreview } from "./previewDetector";
import { PreviewManager, type SpawnFn } from "./previewManager";
import { type DeviceSelection, selectDevice } from "./simulatorPicker";
import { isPanelTab, SimulatorWebviewPanel } from "./simulatorWebview";
import { StatusBar } from "./statusBar";

/** The key for the sizes of the devices. They are the same in all projects. */
const sizesKey = "sizes";

let memory: vscode.Memento;
let previewManager: PreviewManager;
let statusBar: StatusBar;
let webviewPanel: SimulatorWebviewPanel;
let resolver: BinaryResolver;

let lastDevice: DeviceSelection | null = null;
/**
 * The file with a #Preview that the user is at, also while the focus is in the panel. When it comes back,
 * that does not open the file again.
 */
let currentFile: string | undefined;

/** VS Code passes only the context. Tests replace the process of axe. */
export function activate(
	context: vscode.ExtensionContext,
	spawn?: SpawnFn,
): void {
	const outputChannel = vscode.window.createOutputChannel(
		"SwiftUI Preview with axe",
	);
	statusBar = new StatusBar();
	memory = context.globalState;

	resolver = new BinaryResolver();

	webviewPanel = new SimulatorWebviewPanel(() =>
		fs.readFileSync(
			path.join(context.extensionPath, "media", "simulator.html"),
			"utf-8",
		),
	);

	previewManager = new PreviewManager(outputChannel, statusBar, {
		spawn,
		resolveExecutablePath: () => resolver.resolve(),
		onChange: (previews) => {
			webviewPanel.showPreviews(previews);
			if (previews.length === 0) {
				webviewPanel.dispose();
			}
		},
		onFrame: (frame) => webviewPanel.showFrame(frame),
	});

	webviewPanel.setMessageHandler((msg) => {
		switch (msg.type) {
			case "remove":
				previewManager.remove(msg.id);
				break;
			case "changeDevice":
				void handleChangeDevice(msg.id);
				break;
			case "next":
				previewManager.next(msg.id);
				break;
			case "rebuild":
				previewManager.rebuild(msg.id);
				break;
			case "sizes":
				void memory.update(sizesKey, msg.sizes);
				break;
			case "input":
				previewManager.sendInput(msg.id, msg.input);
				break;
		}
	});

	// Handle active editor changes — auto-start preview for #Preview files.
	const editorListener =
		vscode.window.onDidChangeActiveTextEditor(handleEditor);
	// VS Code reports a closed tab before the editor to which it goes on.
	const tabListener = vscode.window.tabGroups.onDidChangeTabs(({ closed }) => {
		if (closed.some(isPanelTab)) {
			// The user has not opened what was below the panel.
			const next = vscode.window.tabGroups.activeTabGroup.activeTab;
			currentFile = fileOf(next) ?? currentFile;
		} else if (closed.some((tab) => fileOf(tab) === currentFile)) {
			currentFile = undefined;
		}
	});

	// Register showPreview command — explicit device picker.
	const showPreviewCmd = vscode.commands.registerCommand(
		"axe.showPreview",
		() => {
			const editor = vscode.window.activeTextEditor;
			if (!editor) {
				return;
			}
			const file = editor.document.uri.fsPath;
			pickDeviceAndShow(file);
		},
	);

	// Register nextPreview command — go on in all previews.
	const nextPreviewCmd = vscode.commands.registerCommand(
		"axe.nextPreview",
		() => {
			for (const { id } of previewManager.previews) {
				previewManager.next(id);
			}
		},
	);

	// Register rebuildPreview command — in all previews.
	const rebuildPreviewCmd = vscode.commands.registerCommand(
		"axe.rebuildPreview",
		() => {
			for (const { id } of previewManager.previews) {
				previewManager.rebuild(id);
			}
		},
	);

	// Clear resolver cache when executablePath changes.
	const configListener = vscode.workspace.onDidChangeConfiguration((e) => {
		if (e.affectsConfiguration("axe.executablePath")) {
			resolver.clearCache();
		}
	});

	context.subscriptions.push(
		editorListener,
		tabListener,
		showPreviewCmd,
		nextPreviewCmd,
		rebuildPreviewCmd,
		configListener,
		{
			dispose: () => {
				previewManager.dispose();
				webviewPanel.dispose();
				statusBar.dispose();
				outputChannel.dispose();
			},
		},
	);

	// Check the currently active editor on activation.
	handleEditor(vscode.window.activeTextEditor);
}

const hasStopped = (preview: Preview) => preview.phase === "stopped";

function isPreviewed(file: string): boolean {
	return previewManager.previews.some((p) => p.file === file && !hasStopped(p));
}

/** Show device picker using the resolved binary. */
async function pickDevice(): Promise<DeviceSelection | undefined> {
	let execPath: string;
	try {
		execPath = await resolver.resolve();
	} catch (err) {
		if (!(err instanceof UserActionPendingError)) {
			vscode.window.showErrorMessage(`Failed to resolve axe binary: ${err}`);
		}
		return undefined;
	}
	const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
	return selectDevice(execPath, cwd);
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

/** Offer a preview when the user opens another file that has one. */
function handleEditor(editor: vscode.TextEditor | undefined): void {
	if (!editor || editor.document.uri.scheme === "output") {
		return; // The focus is in the panel, for example, and can come back.
	}
	const { document } = editor;
	const file =
		document.languageId === "swift" && containsPreview(document)
			? document.uri.fsPath
			: undefined;
	if (file === currentFile) {
		return;
	}
	currentFile = file;
	if (file && !isPreviewed(file)) {
		void offerPreview(file);
	}
}

/**
 * Show a file on the last device, and ask for one if there is none yet.
 *
 * When there are other previews, prompts the user to choose between
 * replacing all of them ("Clear & Add") or adding alongside ("Add").
 *
 * VS Code soon hides a question without an answer, and does not report that. So a question must not hold
 * up the one about the next file. Their texts do not name the file, because VS Code replaces a question
 * by another one with the same text. Otherwise they would pile up while the user goes through the files.
 * "This file" is the one that the user is at when they answer.
 */
async function offerPreview(opened: string): Promise<void> {
	const thisFile = () => currentFile ?? opened; // that can be one without a preview now
	// No device selected yet → prompt the user to pick one.
	if (!lastDevice) {
		const choice = await vscode.window.showInformationMessage(
			"This file contains #Preview. Select a simulator to start?",
			"Select Simulator",
		);
		if (choice === "Select Simulator") {
			await pickDeviceAndShow(thisFile());
		}
		return;
	}

	const { previews } = previewManager;
	if (previews.every(hasStopped)) {
		// Nothing runs — start fresh.
		await show(opened, lastDevice, previews);
	} else {
		// There are other previews — ask the user.
		const choice = await vscode.window.showInformationMessage(
			"Preview this file?",
			"Clear & Add",
			"Add",
		);
		if (choice === "Clear & Add") {
			await show(thisFile(), lastDevice, previewManager.previews);
		} else if (choice === "Add") {
			await show(thisFile(), lastDevice);
		}
		// Cancel → no-op.
	}
}

/** Show device picker and then the file. */
async function pickDeviceAndShow(file: string): Promise<void> {
	const device = await pickDevice();
	if (!device) {
		return;
	}
	lastDevice = device;

	await show(file, device);
}

/** Handle "Change Device" button from WebView card. */
async function handleChangeDevice(id: string): Promise<void> {
	const find = (isWanted: (preview: Preview) => boolean) =>
		previewManager.previews.find(isWanted);
	const file = find((p) => p.id === id)?.file;
	const device = await pickDevice();
	// By the time the user has chosen, the card can be gone, or have the ID that axe has given it.
	const preview = find((p) => p.id === id) ?? find((p) => p.file === file);
	if (!device || !preview) {
		return;
	}
	lastDevice = device;
	previewManager.change(preview.id, preview.file, device);
}

/** Show a file in the panel, in place of other previews and of an older one of the file. */
async function show(
	file: string,
	device: DeviceSelection,
	replaced: Preview[] = [],
): Promise<void> {
	webviewPanel.show(() => previewManager.stop()); // once the user closes it
	webviewPanel.showSizes(memory.get(sizesKey, {}));
	try {
		await previewManager.show(
			file,
			device,
			replaced.map(({ id }) => id),
		);
	} catch (err) {
		// There is no axe to start.
		if (!(err instanceof UserActionPendingError)) {
			vscode.window.showErrorMessage(`Failed to start preview: ${err}`);
		}
	}
}

export function deactivate(): void {
	// Resource disposal (previewManager, webviewPanel, statusBar, outputChannel)
	// is handled by context.subscriptions. Only reset module-level state here.
	lastDevice = null;
	currentFile = undefined;
}
