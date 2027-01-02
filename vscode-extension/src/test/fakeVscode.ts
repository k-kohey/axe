// A stand-in for the "vscode" module, so that the unit tests run in plain Node. It covers only what
// the extension uses. The tests in integration/ run against the real one.
import { EventEmitter } from "node:events";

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

/** A notification that waits for the user. */
export interface Question {
	kind: "info" | "warning" | "error";
	text: string;
	choices: string[];
	/** Chooses by label. Without one, the user dismisses the question. */
	answer(choice?: string): void;
}

export class FakePanel {
	disposed = false;
	/** In front of the other tabs of its column. */
	visible = true;
	/** VS Code says so of every new one at first. */
	active = true;
	private readonly disposal = new Signal<void>();
	private readonly viewState = new Signal<void>();
	constructor(
		readonly viewType: string,
		public title: string,
		public viewColumn: number,
		readonly options: unknown,
	) {}
	readonly onDidDispose = this.disposal.event;
	readonly onDidChangeViewState = this.viewState.event;
	private readonly messages = new Signal<unknown>();
	readonly webview = {
		html: "",
		onDidReceiveMessage: this.messages.event,
		postMessage: async (message: unknown) => {
			if (this.disposed) throw new Error("Webview is disposed");
			this.posted.push(message);
			return true;
		},
	};
	/** What the content of the tab has got. */
	posted: unknown[] = [];

	/** The content of the tab sends a message. */
	send(message: unknown): void {
		this.messages.fire(message);
	}

	/** The address of the page in the tab. */
	get url(): URL | undefined {
		const [, url] = this.webview.html.match(/const src = (".*?")/) ?? [];
		return url ? new URL(JSON.parse(url)) : undefined;
	}

	reveal(_column: undefined, preserveFocus: boolean): void {
		if (!preserveFocus) throw new Error("The user types somewhere else");
		this.visible = true;
	}

	/** The user clicks into the panel. */
	click(): void {
		this.visible = true;
		host.leaveEditor();
		host.activate(this);
	}

	/** VS Code tells only about changes. */
	setActive(active: boolean): void {
		if (this.active === active) return;
		this.active = active;
		this.viewState.fire();
	}

	/** The user closes the tab, or the extension does. */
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
interface FakeTab {
	input: unknown;
	label: string;
}
interface FakeGroup {
	viewColumn: number;
	tabs: FakeTab[];
	activeTab?: FakeTab;
}
const changedTabs = new Signal<{ opened: FakeTab[]; closed: FakeTab[] }>();
const changedGroups = new Signal<void>();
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
		Object.assign(window.tabGroups, noGroups);
		workspace.workspaceFolders = undefined;
		env.remote = undefined;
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
			viewColumn: 1,
		};
		host.activate(undefined);
		activeEditor.fire(window.activeTextEditor);
	},

	/** Gives the focus to a tab with a preview, or to something else. */
	activate(active: FakePanel | undefined): void {
		for (const panel of host.panels) panel.setActive(panel === active);
	},

	/** Moves the focus away from the editor, for example into the panel. */
	leaveEditor(): void {
		window.activeTextEditor = undefined;
		activeEditor.fire(undefined);
	},

	/** VS Code tells about the groups. They contain panels and the paths of files. The user is in one of them. */
	setGroups(active: number, ...groups: (FakePanel | string)[][]): void {
		const all = groups.map((tabs, i) => ({
			viewColumn: i + 1,
			tabs: tabs.map(tabOf),
		}));
		Object.assign(window.tabGroups, { all, activeTabGroup: all[active - 1] });
		changedGroups.fire();
	},

	/** VS Code tells that tabs have been opened and closed, in the groups of setGroups(). */
	changeTabs(opened: FakePanel[], closed: (FakePanel | string)[]): void {
		changedTabs.fire({
			opened: opened.map(tabOf),
			closed: closed.map(tabOf),
		});
	},

	closeFile(path: string): void {
		host.changeTabs([], [path]);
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

const show =
	(kind: Question["kind"]) =>
	(text: string, ...choices: string[]): Promise<string | undefined> =>
		new Promise((resolve) => {
			const question: Question = {
				kind,
				text,
				choices,
				answer: (choice) => {
					unanswered = unanswered.filter((q) => q !== question);
					resolve(choices.find((c) => c === choice));
				},
			};
			// VS Code shows the same notification only once, and dismisses the older one.
			for (const q of unanswered.filter((q) => isSame(q, question))) {
				q.answer();
				host.questions = host.questions.filter((other) => other !== q);
			}
			unanswered.push(question);
			host.questions.push(question);
		});

const isSame = (a: Question, b: Question) =>
	a.kind === b.kind &&
	a.text === b.text &&
	a.choices.join() === b.choices.join();

const tabOf = (content: FakePanel | string): FakeTab =>
	typeof content === "string"
		? { input: new TabInputText({ fsPath: content }), label: content }
		: {
				input: new TabInputWebview(`mainThreadWebview-${content.viewType}`),
				label: content.title,
			};
const noGroups = {
	all: [] as FakeGroup[],
	activeTabGroup: { viewColumn: 1, tabs: [] } as FakeGroup,
};

export const window = {
	activeTextEditor: undefined as unknown,
	tabGroups: {
		onDidChangeTabs: changedTabs.event,
		onDidChangeTabGroups: changedGroups.event,
		...noGroups,
	},
	onDidChangeActiveTextEditor: activeEditor.event,
	onDidCloseTerminal: closedTerminal.event,
	showInformationMessage: show("info"),
	showWarningMessage: show("warning"),
	showErrorMessage: show("error"),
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
		type: string,
		title: string,
		show: { viewColumn: number; preserveFocus: boolean },
		options: unknown,
	) => {
		const { viewColumn, preserveFocus } = show;
		const column = viewColumn === ViewColumn.Beside ? 2 : viewColumn;
		const panel = new FakePanel(type, title, column, options);
		host.panels.push(panel);
		if (preserveFocus) queueMicrotask(() => panel.setActive(false));
		else panel.click();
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
	getWorkspaceFolder: (uri: { fsPath: string }) =>
		workspace.workspaceFolders?.find((folder) =>
			uri.fsPath.startsWith(`${folder.uri.fsPath}/`),
		),
	onDidChangeConfiguration: changedConfiguration.event,
	getConfiguration: (section: string) => ({
		get: (key: string, fallback: unknown) =>
			host.settings[`${section}.${key}`] ?? fallback,
		update: async (key: string, value: unknown) =>
			host.changeSetting(`${section}.${key}`, value),
	}),
};

export const env = {
	clipboard: { readText: async () => "from the clipboard" },
	/** The address under which the computer of the user reaches the one where the extension runs. */
	remote: undefined as string | undefined,
	asExternalUri: async (uri: URL) => {
		const { remote } = env;
		if (remote?.includes("://")) return new URL(uri.pathname, remote); // without the query
		const url = new URL(uri);
		if (remote) url.host = remote;
		return url;
	},
};
export const Uri = { parse: (text: string) => new URL(text) };

export class TabInputText {
	constructor(readonly uri: { fsPath: string }) {}
}
/** Only the tests in integration/ have tabs of this kind. */
export class TabInputTextDiff {}
export class TabInputWebview {
	constructor(readonly viewType: string) {}
}
export const ViewColumn = { Beside: -2 };
export const StatusBarAlignment = { Left: 1 };
export const ConfigurationTarget = { Global: 1 };
