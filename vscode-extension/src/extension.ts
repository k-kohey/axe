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

// Track active streams: file → streamId.
const activeStreams = new Map<string, string>();
let lastDevice: DeviceSelection | null = null;
let dialogShowing = false;
let pendingFile: string | null = null;

function generateStreamId(): string {
	return crypto.randomUUID();
}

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

	webviewPanel = new SimulatorWebviewPanel({
		getWebviewHtml: () =>
			fs.readFileSync(
				path.join(context.extensionPath, "media", "simulator.html"),
				"utf-8",
			),
	});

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
				if (event.streamStarted.previewCount > 1) {
					webviewPanel.showNextButton(event.streamId);
				}
			} else if (isStreamStopped(event)) {
				outputChannel.appendLine(
					`[axe] Stream stopped: ${event.streamStopped.reason} - ${event.streamStopped.message}`,
				);
				if (event.streamStopped.diagnostic) {
					outputChannel.appendLine(event.streamStopped.diagnostic);
				}

				// "removed" is user-initiated — card already removed by untrackStream.
				if (event.streamStopped.reason !== "removed") {
					// CLI-side error — show error status on the card and remove from activeStreams.
					const msg = event.streamStopped.diagnostic
						? `${event.streamStopped.message}\n${event.streamStopped.diagnostic}`
						: event.streamStopped.message || event.streamStopped.reason;
					webviewPanel.postStatus(event.streamId, `Error: ${msg}`);

					deleteStreamFromMap(event.streamId);
				}
			} else if (isStreamStatus(event)) {
				webviewPanel.postStatus(event.streamId, event.streamStatus.phase);
			}
		},
		onPreviewStop: (failure) => {
			if (failure) {
				void vscode.window.showErrorMessage(
					`axe stopped: ${failure}. See the output "SwiftUI Preview with axe".`,
				);
			}
			// Process exited — clear all tracking and remove cards.
			for (const [, streamId] of activeStreams) {
				webviewPanel.removeCard(streamId);
			}
			activeStreams.clear();
		},
	});

	// Connect WebView input events (touch/text) to the preview process.
	webviewPanel.setInputHandler((msg) => {
		previewManager.sendInput(msg);
	});

	// Connect WebView control messages (removeStream, changeDevice, nextPreview, forceRebuild).
	webviewPanel.setWebViewMessageHandler((msg) => {
		if (msg.type === "removeStream" && msg.streamId) {
			untrackStream(msg.streamId);
		} else if (msg.type === "changeDevice" && msg.streamId) {
			void handleChangeDevice(msg.streamId);
		} else if (msg.type === "nextPreview" && msg.streamId) {
			previewManager.nextPreview(msg.streamId);
		} else if (msg.type === "forceRebuild" && msg.streamId) {
			previewManager.forceRebuild(msg.streamId);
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
			webviewPanel.resetDismissed();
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
			for (const [, streamId] of activeStreams) {
				previewManager.nextPreview(streamId);
			}
		},
	);

	// Register rebuildPreview command — force rebuild in all active streams.
	const rebuildPreviewCmd = vscode.commands.registerCommand(
		"axe.rebuildPreview",
		() => {
			for (const [, streamId] of activeStreams) {
				previewManager.forceRebuild(streamId);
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

/** Find the file path associated with a streamId. */
function findFileForStream(streamId: string): string | undefined {
	for (const [file, sid] of activeStreams) {
		if (sid === streamId) {
			return file;
		}
	}
	return undefined;
}

/** Remove a streamId from the activeStreams map (reverse lookup by streamId). */
function deleteStreamFromMap(streamId: string): void {
	for (const [file, sid] of activeStreams) {
		if (sid === streamId) {
			activeStreams.delete(file);
			break;
		}
	}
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

/** Remove a stream from PreviewManager, WebView, and activeStreams tracking. */
function untrackStream(streamId: string): void {
	previewManager.removeStream(streamId);
	webviewPanel.removeCard(streamId);
	deleteStreamFromMap(streamId);
	if (activeStreams.size === 0) {
		webviewPanel.dispose();
	}
}

/**
 * Auto-detect #Preview files and manage streams.
 * Uses the last device selection for auto-start. If no device has been
 * selected yet, this is a no-op (user must run "axe: Show Preview" first).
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
	if (activeStreams.has(file)) {
		return;
	}

	// If a dialog is already showing, queue this file so the loop picks it up.
	if (dialogShowing) {
		pendingFile = file;
		return;
	}

	dialogShowing = true;
	try {
		let currentFile = file;
		while (true) {
			pendingFile = null;
			await processFile(currentFile);

			if (pendingFile === null) {
				break;
			}
			// A newer file arrived while the dialog was showing — process it instead.
			currentFile = pendingFile;
			if (activeStreams.has(currentFile)) {
				break;
			}
		}
	} finally {
		dialogShowing = false;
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

	if (activeStreams.size === 0) {
		// No active streams — start fresh.
		await replaceWithNewStream(file, lastDevice);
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
			await replaceWithNewStream(file, lastDevice);
		} else if (choice === "Add") {
			await addStreamForFile(file, lastDevice);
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

	// If this file already has a stream, remove it first (replace with new device).
	const existing = activeStreams.get(file);
	if (existing) {
		untrackStream(existing);
	}

	await addStreamForFile(file, device);
}

/** Handle "Change Device" button from WebView card. */
async function handleChangeDevice(oldStreamId: string): Promise<void> {
	const file = findFileForStream(oldStreamId);
	if (!file) {
		return;
	}

	const device = await pickDevice();
	if (!device) {
		return;
	}
	lastDevice = device;

	untrackStream(oldStreamId);
	await addStreamForFile(file, device);
}

/**
 * Replace all existing streams with a single new stream.
 * Uses replaceAllStreams to avoid unnecessary process restart during auto-switch.
 */
async function replaceWithNewStream(
	file: string,
	device: DeviceSelection,
): Promise<void> {
	const streamId = generateStreamId();
	const fileName = path.basename(file);

	// Remove old cards from WebView.
	for (const [, sid] of activeStreams) {
		webviewPanel.removeCard(sid);
	}
	activeStreams.clear();

	webviewPanel.resetDismissed();
	webviewPanel.show(() => {
		previewManager.stopPreview();
		activeStreams.clear();
	});
	webviewPanel.addCard(streamId, device.name, fileName);
	activeStreams.set(file, streamId);

	try {
		await previewManager.replaceAllStreams(
			streamId,
			file,
			device.deviceType,
			device.runtime,
		);
	} catch (err) {
		webviewPanel.removeCard(streamId);
		activeStreams.delete(file);
		if (!(err instanceof UserActionPendingError)) {
			vscode.window.showErrorMessage(`Failed to start preview: ${err}`);
		}
	}
}

/** Add a stream for a file with the given device, updating WebView and tracking. */
async function addStreamForFile(
	file: string,
	device: DeviceSelection,
): Promise<void> {
	const streamId = generateStreamId();
	const fileName = path.basename(file);

	webviewPanel.resetDismissed();
	webviewPanel.show(() => {
		// WebView panel closed by user — stop all streams.
		previewManager.stopPreview();
		activeStreams.clear();
	});
	webviewPanel.addCard(streamId, device.name, fileName);
	activeStreams.set(file, streamId);

	try {
		await previewManager.addStream(
			streamId,
			file,
			device.deviceType,
			device.runtime,
		);
	} catch (err) {
		// Process spawn failed — clean up the ghost card.
		webviewPanel.removeCard(streamId);
		activeStreams.delete(file);
		if (!(err instanceof UserActionPendingError)) {
			vscode.window.showErrorMessage(`Failed to start preview: ${err}`);
		}
	}
}

export function deactivate(): void {
	// Resource disposal (previewManager, webviewPanel, statusBar, outputChannel)
	// is handled by context.subscriptions. Only reset module-level state here.
	activeStreams.clear();
	lastDevice = null;
	dialogShowing = false;
	pendingFile = null;
}
