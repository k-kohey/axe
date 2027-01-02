// A stand-in for the "vscode" module, so that the unit tests run in plain Node. It covers only what
// the extension uses. The tests in integration/ run against the real one.
import { EventEmitter } from "node:events";
import type * as vscode from "vscode";

type Listener<T> = (value: T) => void;

class Signal<T> {
	private readonly emitter = new EventEmitter();
	readonly event = (listener: Listener<T>) => {
		this.emitter.on("fire", listener);
		return { dispose: () => this.emitter.off("fire", listener) };
	};
	fire(value: T): void {
		this.emitter.emit("fire", value);
	}
}

/** A notification or a list that waits for the user. */
export interface Question {
	kind: "info" | "warning" | "error" | "pick";
	text: string;
	choices: string[];
	/** Chooses by label. Without one, the user dismisses the question. */
	answer(choice?: string): void;
}

export class FakePanel {
	posted: Record<string, unknown>[] = [];
	disposed = false;
	private readonly messages = new Signal<unknown>();
	private readonly disposal = new Signal<void>();
	constructor(readonly options: unknown) {}
	readonly onDidDispose = this.disposal.event;
	readonly webview = {
		html: "",
		postMessage: async (message: Record<string, unknown>) => {
			if (this.disposed) throw new Error("Webview is disposed");
			this.posted.push(message);
			return true;
		},
		onDidReceiveMessage: this.messages.event,
	};

	/** Delivers a message as the page in the panel would send it. */
	send(message: unknown): void {
		this.messages.fire(message);
	}

	dispose(): void {
		if (this.disposed) return;
		this.disposed = true;
		this.disposal.fire();
	}
}

export class FakeTerminal {
	sent: string[] = [];
	visible = false;
	show(): void {
		this.visible = true;
	}
	sendText(text: string): void {
		this.sent.push(text);
	}
	close(): void {
		closedTerminal.fire(this);
	}
}

const activeEditor = new Signal<unknown>();
const changedTabs = new Signal<{ closed: { input: unknown }[] }>();
const closedTerminal = new Signal<FakeTerminal>();
const changedConfiguration = new Signal<{
	affectsConfiguration(section: string): boolean;
}>();
let commandHandlers = new Map<string, () => unknown>();
/** Notifications that the user has not answered, which can be hidden. */
let unanswered: Question[] = [];

function emptyState() {
	return {
		questions: [] as Question[],
		panels: [] as FakePanel[],
		terminals: [] as FakeTerminal[],
		/** Commands of VS Code itself that the extension ran. */
		executed: [] as unknown[][],
		output: "",
		statusBar: { text: "", tooltip: "", visible: false },
		settings: {} as Record<string, unknown>,
	};
}

/** What the user sees and does. Call reset() before each test. */
export const host = Object.assign(emptyState(), {
	reset(): void {
		Object.assign(host, emptyState());
		commandHandlers = new Map();
		unanswered = [];
		window.activeTextEditor = undefined;
		workspace.workspaceFolders = undefined;
	},

	openFile(
		path: string,
		text: string,
		languageId = "swift",
		scheme = "file",
	): void {
		const uri = { fsPath: path, scheme };
		window.activeTextEditor = {
			document: { languageId, uri, getText: () => text },
		};
		activeEditor.fire(window.activeTextEditor);
	},

	/** Moves the focus away from the editor, for example into the panel. */
	leaveEditor(): void {
		window.activeTextEditor = undefined;
		activeEditor.fire(undefined);
	},

	closeFile(path: string): void {
		changedTabs.fire({
			closed: [{ input: new TabInputText({ fsPath: path }) }],
		});
		host.leaveEditor();
	},

	runCommand(id: string): unknown {
		const handler = commandHandlers.get(id);
		if (!handler) throw new Error(`command '${id}' not found`);
		return handler();
	},

	changeSetting(name: string, value: unknown): void {
		host.settings[name] = value;
		changedConfiguration.fire({
			affectsConfiguration: (section) => name.startsWith(section),
		});
	},
});

function ask<T>(
	kind: Question["kind"],
	text: string,
	items: readonly T[],
	label: (item: T) => string,
): Promise<T | undefined> {
	return new Promise((resolve) => {
		const question: Question = {
			kind,
			text,
			choices: items.map(label),
			answer: (choice) => {
				unanswered = unanswered.filter((q) => q !== question);
				resolve(items.find((i) => label(i) === choice));
			},
		};
		if (kind !== "pick") {
			// VS Code shows the same notification only once, and dismisses the older one.
			for (const q of unanswered.filter((q) => isSame(q, question))) {
				q.answer();
				host.questions = host.questions.filter((other) => other !== q);
			}
			unanswered.push(question);
		}
		host.questions.push(question);
	});
}

const isSame = (a: Question, b: Question) =>
	a.kind === b.kind &&
	a.text === b.text &&
	a.choices.join() === b.choices.join();

const show =
	(kind: Question["kind"]) =>
	(text: string, ...items: string[]) =>
		ask(kind, text, items, (item) => item);

export const window = {
	activeTextEditor: undefined as unknown,
	tabGroups: { onDidChangeTabs: changedTabs.event },
	onDidChangeActiveTextEditor: activeEditor.event,
	onDidCloseTerminal: closedTerminal.event,
	showInformationMessage: show("info"),
	showWarningMessage: show("warning"),
	showErrorMessage: show("error"),
	showQuickPick: (
		items: vscode.QuickPickItem[],
		options: vscode.QuickPickOptions,
	) => ask("pick", options.placeHolder ?? "", items, (item) => item.label),
	createOutputChannel: () => ({
		append: (text: string) => {
			host.output += text;
		},
		appendLine: (text: string) => {
			host.output += `${text}\n`;
		},
		show() {},
		dispose() {},
	}),
	createStatusBarItem: () =>
		Object.assign(host.statusBar, {
			show: () => {
				host.statusBar.visible = true;
			},
			hide: () => {
				host.statusBar.visible = false;
			},
			dispose: () => {
				host.statusBar.visible = false;
			},
		}),
	createWebviewPanel: (
		_type: string,
		_title: string,
		_column: unknown,
		options: unknown,
	) => {
		const panel = new FakePanel(options);
		host.panels.push(panel);
		return panel;
	},
	createTerminal: () => {
		const terminal = new FakeTerminal();
		host.terminals.push(terminal);
		return terminal;
	},
};

export const commands = {
	registerCommand: (id: string, handler: () => unknown) => {
		commandHandlers.set(id, handler);
		return { dispose: () => commandHandlers.delete(id) };
	},
	executeCommand: async (...args: unknown[]) => {
		host.executed.push(args);
	},
};

export const workspace = {
	workspaceFolders: undefined as { uri: { fsPath: string } }[] | undefined,
	onDidChangeConfiguration: changedConfiguration.event,
	getConfiguration: (section: string) => ({
		get: (key: string, fallback: unknown) =>
			host.settings[`${section}.${key}`] ?? fallback,
		update: async (key: string, value: unknown) =>
			host.changeSetting(`${section}.${key}`, value),
	}),
};

export class TabInputText {
	constructor(readonly uri: { fsPath: string }) {}
}
/** Only the tests in integration/ have tabs of these kinds. */
export class TabInputTextDiff {}
export class TabInputWebview {}
export const ViewColumn = { Beside: -2 };
export const StatusBarAlignment = { Left: 1 };
export const ConfigurationTarget = { Global: 1 };
