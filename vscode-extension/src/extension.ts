import * as crypto from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";
import * as vscode from "vscode";
import { BinaryResolver, UserActionPendingError } from "./binaryResolver";
import { containsPreview } from "./previewDetector";
import { PreviewManager, type SpawnFn } from "./previewManager";
import {
	isFrame,
	isHello,
	isProtocolError,
	isStreamStarted,
	isStreamStatus,
	isStreamStopped,
	parseEvent,
	supportedProtocolVersion,
} from "./protocol";
import { type DeviceSelection, selectDevice } from "./simulatorPicker";
import { SimulatorWebviewPanel } from "./simulatorWebview";
import { StatusBar } from "./statusBar";

let previewManager: PreviewManager;
let statusBar: StatusBar;
let webviewPanel: SimulatorWebviewPanel;
let resolver: BinaryResolver;

interface Card {
	file: string;
	device: DeviceSelection;
	/** The preview is on the screen, so the stream can go on to another file. */
	started: boolean;
	/** The stream has ended with an error, which the card still shows. */
	failed: boolean;
}

/** The cards in the panel by the ID of their stream. A file has at most one. */
const cards = new Map<string, Card>();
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
		onStdoutLine: (line) => {
			const event = parseEvent(line);
			if (!event) {
				outputChannel.appendLine(
					`[axe] Unrecognized output: ${line.substring(0, 200)}`,
				);
				return;
			}

			if (isHello(event)) {
				const v = event.hello.protocolVersion;
				outputChannel.appendLine(`[axe] CLI protocol version: ${v}`);
				if (v !== supportedProtocolVersion) {
					void vscode.window.showWarningMessage(
						`axe CLI protocol version (${v}) differs from extension (${supportedProtocolVersion}). Some features may not work correctly. Please update the axe CLI or extension.`,
					);
				}
			} else if (isProtocolError(event)) {
				outputChannel.appendLine(
					`[axe] Protocol error: ${event.protocolError.message}`,
				);
			} else if (isFrame(event)) {
				webviewPanel.postFrame(event.streamId, event.frame.data);
			} else if (isStreamStarted(event)) {
				const card = cards.get(event.streamId);
				if (card) {
					card.started = true;
				}
				webviewPanel.showNextButton(
					event.streamId,
					event.streamStarted.previewCount > 1,
				);
			} else if (isStreamStopped(event)) {
				outputChannel.appendLine(
					`[axe] Stream stopped: ${event.streamStopped.reason} - ${event.streamStopped.message}`,
				);
				if (event.streamStopped.diagnostic) {
					outputChannel.appendLine(event.streamStopped.diagnostic);
				}

				// Without a card, the user has removed the stream.
				const card = cards.get(event.streamId);
				if (card) {
					const msg = event.streamStopped.diagnostic
						? `${event.streamStopped.message}\n${event.streamStopped.diagnostic}`
						: event.streamStopped.message || event.streamStopped.reason;
					webviewPanel.postError(event.streamId, `Error: ${msg}`);
					card.failed = true;
				}
			} else if (isStreamStatus(event)) {
				const card = cards.get(event.streamId);
				if (card && event.streamStatus.phase === "switch_failed") {
					// A new stream builds the app again, and reports what is wrong if that does not help.
					void startStream(card.file, card.device, [event.streamId]);
				} else {
					webviewPanel.postStatus(event.streamId, event.streamStatus.phase);
				}
			}
		},
		onPreviewStop: (failure) => {
			if (failure) {
				void vscode.window.showErrorMessage(
					`axe stopped: ${failure}. See the output "SwiftUI Preview with axe".`,
				);
			}
			removeCards(cards.keys());
		},
	});

	webviewPanel.setMessageHandler((msg) => {
		switch (msg.type) {
			case "removeStream":
				previewManager.removeStream(msg.streamId);
				removeCards([msg.streamId]);
				if (cards.size === 0) {
					webviewPanel.dispose();
				}
				break;
			case "changeDevice":
				void handleChangeDevice(msg.streamId);
				break;
			case "nextPreview":
				previewManager.nextPreview(msg.streamId);
				break;
			case "forceRebuild":
				rebuild(msg.streamId);
				break;
			default:
				previewManager.sendInput(msg);
		}
	});

	// Handle active editor changes — auto-start preview for #Preview files.
	const editorListener = vscode.window.onDidChangeActiveTextEditor((editor) => {
		if (!editor) {
			return;
		}
		void handleEditor(editor);
	});

	// Register showPreview command — explicit device picker + addStream.
	const showPreviewCmd = vscode.commands.registerCommand(
		"axe.showPreview",
		() => {
			const editor = vscode.window.activeTextEditor;
			if (!editor) {
				return;
			}
			const file = editor.document.uri.fsPath;
			showDevicePickerAndAddStream(file);
		},
	);

	// Register nextPreview command — cycle preview in all active streams.
	const nextPreviewCmd = vscode.commands.registerCommand(
		"axe.nextPreview",
		() => {
			for (const streamId of cards.keys()) {
				previewManager.nextPreview(streamId);
			}
		},
	);

	// Register rebuildPreview command — force rebuild in all active streams.
	const rebuildPreviewCmd = vscode.commands.registerCommand(
		"axe.rebuildPreview",
		() => {
			for (const streamId of [...cards.keys()]) {
				rebuild(streamId);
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

function removeCards(streamIds: Iterable<string>): void {
	for (const streamId of streamIds) {
		cards.delete(streamId);
		webviewPanel.removeCard(streamId);
	}
}

function isPreviewed(file: string): boolean {
	return [...cards.values()].some((card) => card.file === file && !card.failed);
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

/** Build the app again. A failed stream is gone in axe, so it needs a new one. */
function rebuild(streamId: string): void {
	const card = cards.get(streamId);
	if (card?.failed) {
		void startStream(card.file, card.device, [streamId]);
	} else {
		previewManager.forceRebuild(streamId);
	}
}

/**
 * Auto-detect #Preview files and manage streams.
 * Uses the last device selection for auto-start, and asks for one if there is none yet.
 *
 * When other streams are active, prompts the user to choose between
 * replacing all streams ("Clear & Add") or adding alongside ("Add").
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
		await showDevicePickerAndAddStream(file);
		return;
	}

	if ([...cards.values()].every((card) => card.failed)) {
		// No active streams — start fresh.
		await startStream(file, lastDevice, cards.keys());
	} else {
		// Other streams are active — ask the user.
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
			await replaceStreams(file, lastDevice);
		} else if (choice === "Add") {
			await startStream(file, lastDevice);
		}
		// Cancel → no-op.
	}
}

/** Show device picker and add a stream for the given file. */
async function showDevicePickerAndAddStream(file: string): Promise<void> {
	const device = await pickDevice();
	if (!device) {
		return;
	}
	lastDevice = device;

	await startStream(file, device);
}

/** Handle "Change Device" button from WebView card. */
async function handleChangeDevice(streamId: string): Promise<void> {
	const device = await pickDevice();
	// The card can be gone by the time the user has chosen.
	const card = cards.get(streamId);
	if (!device || !card) {
		return;
	}
	lastDevice = device;
	await startStream(card.file, device, [streamId]);
}

/**
 * Show only the file. A preview that runs on the device goes on to it, because the app contains
 * the other files as well. A new stream would start the app again.
 */
async function replaceStreams(
	file: string,
	device: DeviceSelection,
): Promise<void> {
	const running = [...cards].find(
		([, card]) =>
			card.started &&
			!card.failed &&
			card.device.deviceType === device.deviceType &&
			card.device.runtime === device.runtime,
	);
	if (!running) {
		await startStream(file, device, cards.keys());
		return;
	}
	const [streamId, card] = running;
	const others = [...cards.keys()].filter((id) => id !== streamId);
	removeCards(others);
	card.file = file;
	webviewPanel.setFile(streamId, path.basename(file));
	previewManager.switchFile(streamId, file, others);
}

/** Show a new card for the file, in place of the cards in replaced and of an older one for the file. */
async function startStream(
	file: string,
	device: DeviceSelection,
	replaced: Iterable<string> = [],
): Promise<void> {
	const streamId = crypto.randomUUID();
	const old = new Set(replaced);
	for (const [id, card] of cards) {
		if (card.file === file) {
			old.add(id);
		}
	}
	removeCards(old);

	webviewPanel.show(() => {
		// WebView panel closed by user — stop all streams.
		previewManager.stopPreview();
		cards.clear();
	});
	webviewPanel.addCard(streamId, device.name, path.basename(file));
	cards.set(streamId, { file, device, started: false, failed: false });

	try {
		const { deviceType, runtime } = device;
		await previewManager.addStream(
			streamId,
			{ file, deviceType, runtime },
			old,
		);
	} catch (err) {
		// Process spawn failed — clean up the ghost card.
		removeCards([streamId]);
		if (!(err instanceof UserActionPendingError)) {
			vscode.window.showErrorMessage(`Failed to start preview: ${err}`);
		}
	}
}

export function deactivate(): void {
	// Resource disposal (previewManager, webviewPanel, statusBar, outputChannel)
	// is handled by context.subscriptions. Only reset module-level state here.
	cards.clear();
	lastDevice = null;
	askedFile = null;
	pendingFile = null;
}
