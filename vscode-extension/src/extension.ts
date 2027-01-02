import * as fs from "node:fs";
import * as path from "node:path";
import * as vscode from "vscode";
import { BinaryResolver, UserActionPendingError } from "./binaryResolver";
import type { Preview } from "./generated/preview";
import { containsPreview } from "./previewDetector";
import { PreviewManager, type SpawnFn } from "./previewManager";
import { type DeviceSelection, selectDevice } from "./simulatorPicker";
import { SimulatorWebviewPanel } from "./simulatorWebview";
import { StatusBar } from "./statusBar";

/** The key for the sizes of the devices. They are the same in all projects. */
const sizesKey = "sizes";

let memory: vscode.Memento;
let previewManager: PreviewManager;
let statusBar: StatusBar;
let webviewPanel: SimulatorWebviewPanel;
let resolver: BinaryResolver;

let lastDevice: DeviceSelection | null = null;
/** The file that the user is being asked about. */
let askedFile: string | null = null;
let pendingFile: string | null = null;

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
	const editorListener = vscode.window.onDidChangeActiveTextEditor((editor) => {
		if (!editor) {
			return;
		}
		void handleEditor(editor);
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
	if (vscode.window.activeTextEditor) {
		void handleEditor(vscode.window.activeTextEditor);
	}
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

/**
 * Show a file that has previews.
 * Uses the last device selection for auto-start, and asks for one if there is none yet.
 *
 * When there are other previews, prompts the user to choose between
 * replacing all of them ("Clear & Add") or adding alongside ("Add").
 */
async function handleEditor(editor: vscode.TextEditor): Promise<void> {
	const doc = editor.document;
	if (doc.languageId !== "swift") {
		return;
	}
	if (!containsPreview(doc)) {
		return;
	}

	const file = doc.uri.fsPath;

	// Already previewing this file → no-op.
	if (isPreviewed(file)) {
		return;
	}

	// Only one dialog at a time: the file that the user opened last is next.
	if (askedFile) {
		pendingFile = file === askedFile ? null : file;
		return;
	}

	try {
		askedFile = file;
		while (askedFile && !isPreviewed(askedFile)) {
			pendingFile = null;
			await processFile(askedFile);
			askedFile = pendingFile;
		}
	} finally {
		askedFile = null;
	}
}

/**
 * Show the appropriate dialog for a file and act on the user's choice.
 * Returns early (without acting) when `pendingFile` becomes non-null,
 * meaning a newer file superseded this one while the dialog was open.
 */
async function processFile(file: string): Promise<void> {
	// No device selected yet → prompt the user to pick one.
	if (!lastDevice) {
		const fileName = path.basename(file);
		const choice = await vscode.window.showInformationMessage(
			`"${fileName}" contains #Preview. Select a simulator to start?`,
			"Select Simulator",
		);
		if (pendingFile !== null) {
			return;
		}
		if (choice !== "Select Simulator") {
			return;
		}
		await pickDeviceAndShow(file);
		return;
	}

	const { previews } = previewManager;
	if (previews.every(hasStopped)) {
		// Nothing runs — start fresh.
		await show(file, lastDevice, previews);
	} else {
		// There are other previews — ask the user.
		const fileName = path.basename(file);
		const choice = await vscode.window.showInformationMessage(
			`Preview: ${fileName}`,
			"Clear & Add",
			"Add",
		);
		if (pendingFile !== null) {
			return;
		}
		if (choice === "Clear & Add") {
			await show(file, lastDevice, previewManager.previews);
		} else if (choice === "Add") {
			await show(file, lastDevice);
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
	askedFile = null;
	pendingFile = null;
}
