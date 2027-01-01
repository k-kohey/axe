import * as vscode from "vscode";

/** A touch or a key that the user sends to the app in the simulator. */
export type InputMessage =
	| {
			type: "touchDown" | "touchMove" | "touchUp";
			streamId: string;
			x: number;
			y: number;
	  }
	| { type: "text"; streamId: string; value: string };

/** A button of a card. */
export interface ActionMessage {
	type: "removeStream" | "changeDevice" | "nextPreview" | "forceRebuild";
	streamId: string;
}

export type WebViewMessage = InputMessage | ActionMessage;

/** Returns undefined for anything that the page of the extension would not send. */
export function parseMessage(data: unknown): WebViewMessage | undefined {
	const { type, streamId, x, y, value } = (data ?? {}) as Record<
		string,
		unknown
	>;
	if (typeof streamId !== "string") {
		return undefined;
	}
	switch (type) {
		case "touchDown":
		case "touchMove":
		case "touchUp":
			return Number.isFinite(x) && Number.isFinite(y)
				? { type, streamId, x: x as number, y: y as number }
				: undefined;
		case "text":
			return typeof value === "string" ? { type, streamId, value } : undefined;
		case "removeStream":
		case "changeDevice":
		case "nextPreview":
		case "forceRebuild":
			return { type, streamId };
		default:
			return undefined;
	}
}

export class SimulatorWebviewPanel {
	private panel: vscode.WebviewPanel | null = null;
	private onMessage?: (msg: WebViewMessage) => void;

	constructor(private readonly getHtml: () => string) {}

	setMessageHandler(handler: (msg: WebViewMessage) => void): void {
		this.onMessage = handler;
	}

	show(onDispose?: () => void): void {
		if (this.panel) {
			return;
		}
		this.panel = vscode.window.createWebviewPanel(
			"axe.simulatorPreview",
			"axe Preview",
			{ viewColumn: vscode.ViewColumn.Beside, preserveFocus: true },
			{ enableScripts: true, retainContextWhenHidden: true },
		);
		this.panel.webview.html = this.getHtml();
		this.panel.webview.onDidReceiveMessage((data: unknown) => {
			const message = parseMessage(data);
			if (message) {
				this.onMessage?.(message);
			}
		});
		this.panel.onDidDispose(() => {
			this.panel = null;
			onDispose?.();
		});
	}

	/** Add a new card to the grid. */
	addCard(streamId: string, deviceName: string, fileName: string): void {
		this.panel?.webview.postMessage({
			type: "addCard",
			streamId,
			deviceName,
			fileName,
		});
	}

	/** Change the file name on a card, whose stream goes on to another file. */
	setFile(streamId: string, fileName: string): void {
		this.panel?.webview.postMessage({ type: "setFile", streamId, fileName });
	}

	/** Remove a card from the grid. */
	removeCard(streamId: string): void {
		this.panel?.webview.postMessage({ type: "removeCard", streamId });
	}

	/** Update a card's preview frame. */
	postFrame(streamId: string, base64: string): void {
		this.panel?.webview.postMessage({ type: "frame", streamId, data: base64 });
	}

	/** Update a card's status overlay. */
	postStatus(streamId: string, phase: string): void {
		this.panel?.webview.postMessage({ type: "status", streamId, phase });
	}

	/** Show on a card why its stream has ended. */
	postError(streamId: string, text: string): void {
		this.panel?.webview.postMessage({ type: "error", streamId, text });
	}

	/** Show the Next button on a card, or hide it (when previewCount is 1). */
	showNextButton(streamId: string, visible: boolean): void {
		this.panel?.webview.postMessage({
			type: "showNextButton",
			streamId,
			visible,
		});
	}

	dispose(): void {
		this.panel?.dispose();
		this.panel = null;
	}
}
