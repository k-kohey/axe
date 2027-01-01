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

export interface SimulatorWebviewDeps {
	createWebviewPanel?: (
		viewType: string,
		title: string,
		showOptions:
			| vscode.ViewColumn
			| { viewColumn: vscode.ViewColumn; preserveFocus?: boolean },
		options?: vscode.WebviewPanelOptions & vscode.WebviewOptions,
	) => vscode.WebviewPanel;
	getWebviewHtml?: () => string;
}

export class SimulatorWebviewPanel {
	private panel: vscode.WebviewPanel | null = null;
	private createPanel: NonNullable<SimulatorWebviewDeps["createWebviewPanel"]>;
	private getHtml: NonNullable<SimulatorWebviewDeps["getWebviewHtml"]>;
	private onMessage?: (msg: WebViewMessage) => void;

	constructor(deps?: SimulatorWebviewDeps) {
		this.createPanel =
			deps?.createWebviewPanel ??
			((viewType, title, showOptions, options) =>
				vscode.window.createWebviewPanel(
					viewType,
					title,
					showOptions,
					options,
				));
		this.getHtml = deps?.getWebviewHtml ?? (() => "");
	}

	setMessageHandler(handler: (msg: WebViewMessage) => void): void {
		this.onMessage = handler;
	}

	show(onDispose?: () => void): void {
		if (this.panel) {
			return;
		}
		this.panel = this.createPanel(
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

	/** Show the Next button on a card (when previewCount > 1). */
	showNextButton(streamId: string): void {
		this.panel?.webview.postMessage({ type: "showNextButton", streamId });
	}

	dispose(): void {
		this.panel?.dispose();
		this.panel = null;
	}

	get visible(): boolean {
		return this.panel !== null;
	}
}
