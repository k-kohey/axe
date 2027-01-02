// The page that shows the previews: in VS Code with the extension behind it, and in a browser with
// bridge.js and axe itself.
import * as assert from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { type DOMWindow, JSDOM, VirtualConsole } from "jsdom";
import type { Event } from "../protocol";
import { parseMessage } from "../simulatorWebview";
import { waitFor } from "./waitFor";

const extension = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(
	path.join(extension, "media", "simulator.html"),
	"utf-8",
);
const bridge = fs.readFileSync(
	path.join(extension, "../cmd/internal/preview/web/bridge.js"),
	"utf-8",
);

/** Runs the page. Errors of its scripts fail the test. */
function load(source: string, prepare: (window: DOMWindow) => void): Page {
	const virtualConsole = new VirtualConsole();
	virtualConsole.on("jsdomError", (err) => {
		throw err;
	});
	const { window } = new JSDOM(source, {
		runScripts: "dangerously",
		pretendToBeVisual: true,
		url: "http://127.0.0.1:8123/",
		virtualConsole,
		beforeParse: prepare,
	});
	return new Page(window);
}

/** What the user sees and does. */
class Page {
	constructor(readonly window: DOMWindow) {}

	get document(): Document {
		return this.window.document;
	}

	find<T extends HTMLElement = HTMLElement>(selector: string): T {
		const element = this.document.querySelector<T>(selector);
		assert.ok(element, `there is no ${selector}`);
		return element;
	}

	isVisible(selector: string): boolean {
		return !this.find(selector).closest("[hidden]");
	}

	/** What goes on, or "" if nothing does. */
	get progress(): string {
		const text = this.document.querySelector(".busy .progress-text");
		return text?.textContent ?? "";
	}

	/** What is wrong, or "" if nothing is. */
	get problem(): string {
		const title = this.find(".problem-title").textContent ?? "";
		return this.isVisible(".problem") ? title : "";
	}

	/** Whether the picture is that of the running app, which takes touches. */
	get isLive(): boolean {
		return this.isVisible(".preview-image") && !this.progress;
	}

	mouse(type: string, x: number, y: number, timeStamp = 0): void {
		const image = this.find(".preview-image");
		image.getBoundingClientRect = () =>
			({ left: 10, top: 20, width: 100, height: 200 }) as DOMRect;
		const { MouseEvent } = this.window;
		const init = { clientX: x, clientY: y, cancelable: true };
		const event = new MouseEvent(type, init);
		Object.defineProperty(event, "timeStamp", { value: timeStamp });
		image.dispatchEvent(event);
	}

	touch(): void {
		this.mouse("mousedown", 10, 20);
		this.mouse("mouseup", 10, 20);
	}

	/** Presses a key as the browser does: a character goes into the field with the focus. */
	press(key: string, init: KeyboardEventInit = {}): void {
		const { KeyboardEvent } = this.window;
		const event = new KeyboardEvent("keydown", {
			key,
			bubbles: true,
			cancelable: true,
			...init,
		});
		(this.document.activeElement ?? this.document.body).dispatchEvent(event);
		if (!event.defaultPrevented && key.length === 1 && !init.metaKey) {
			this.insert(key);
		}
	}

	/** Puts text into the field with the focus, as the browser does for a key or the clipboard. */
	insert(text: string, isComposing = false): void {
		const field = this.document.activeElement;
		if (!(field instanceof this.window.HTMLTextAreaElement)) return;
		field.value = isComposing ? text : field.value + text;
		const { InputEvent } = this.window;
		field.dispatchEvent(
			new InputEvent("input", { bubbles: true, isComposing }),
		);
	}

	compose(type: "compositionstart" | "compositionend"): void {
		const { CompositionEvent } = this.window;
		this.document.activeElement?.dispatchEvent(
			new CompositionEvent(type, { bubbles: true }),
		);
	}

	click(selector: string): void {
		const { MouseEvent } = this.window;
		const button = this.find(selector);
		button.focus();
		button.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
	}

	choose(title: RegExp, label: string, group = ""): void {
		const menu = this.menu(title);
		const option = [...menu.options].find(
			(o) =>
				o.text === label && (!group || o.closest("optgroup")?.label === group),
		);
		assert.ok(
			option,
			`${label} is not in ${[...menu.options].map((o) => o.text)}`,
		);
		menu.focus();
		menu.value = option.value;
		menu.dispatchEvent(new this.window.Event("change", { bubbles: true }));
	}

	menu(title: RegExp): HTMLSelectElement {
		const menus = [...this.document.querySelectorAll("select")];
		const menu = menus.find((m) => title.test(m.title));
		assert.ok(menu, `no menu ${title}`);
		return menu;
	}
}

const running = (diagnostic = "") => ({
	streamStatus: { phase: "running", diagnostic },
});
const status = (phase: string, diagnostic = "") => ({
	streamStatus: { phase, diagnostic },
});
const frame = (data = "AAAA") => ({ frame: { device: "", file: "", data } });

suite("simulator.html", () => {
	/** Opens the page in VS Code with one card. */
	function openCard() {
		const sent: unknown[] = [];
		const page = load(html, (window) => {
			window.acquireVsCodeApi = () => ({
				postMessage: (message: unknown) =>
					sent.push(JSON.parse(JSON.stringify(message))),
			});
		});
		const post = (message: object) =>
			page.window.dispatchEvent(
				new page.window.MessageEvent("message", { data: message }),
			);
		const add = (streamId: string) =>
			post({ type: "addCard", streamId, fileName: "HogeView.swift" });
		const show = (event: Omit<Event, "streamId">, streamId = "a") =>
			post({ type: "event", event: { streamId, ...event } });
		add("a");
		return { page, sent, post, add, show };
	}

	test("shows the progress until the app is on screen", () => {
		const { page, show } = openCard();
		assert.match(page.progress, /Preparing/);
		for (const [phase, label] of [
			["booting", /Starting the simulator/],
			["building", /Building/],
			["running", /Opening/],
		] as const) {
			show(status(phase));
			assert.match(page.progress, label);
			assert.ok(!page.isVisible(".preview-image"));
		}
		show(frame());
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "");
	});

	test("does not wait forever for another version of axe", () => {
		const { page, show } = openCard();
		show(status("degraded"));
		show(frame());
		assert.ok(page.isLive);

		const withoutDiagnostic = {
			phase: "build_failed",
		} as Event["streamStatus"];
		show({ streamStatus: withoutDiagnostic });
		assert.strictEqual(page.problem, "Build failed");
		assert.ok(!page.isVisible(".diagnostic"));
		assert.ok(page.isLive);
	});

	test("the picture stays during a reload", () => {
		const { page, show } = openCard();
		const image = page.find<HTMLImageElement>(".preview-image");
		show(running());
		show(frame("AAAA"));
		show(status("installing"));
		assert.match(page.progress, /Installing/);
		show(frame("BBBB")); // the home screen
		assert.match(page.progress, /Installing/);
		assert.ok(page.isVisible(".preview-image"));
		assert.match(image.src, /AAAA$/);
		show(running());
		show(frame());
		assert.ok(page.isLive);
	});

	test("a failed build keeps the previous preview on screen, and tells why", () => {
		const { page, show, sent } = openCard();
		show(running());
		show(frame());
		show(status("building"));

		const error = "note: 1\nHogeView.swift:5: error: <i>no such</i> module\n";
		show(status("build_failed", error));
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "Build failed");
		assert.ok(page.isVisible(".diagnostic"));
		assert.strictEqual(page.find(".diagnostic").textContent, error);
		const errors = page.document.querySelectorAll(".diagnostic b");
		assert.deepStrictEqual(
			[...errors].map((e) => e.textContent),
			["HogeView.swift:5: error: <i>no such</i> module\n"],
		);
		page.click(".problem .btn-rebuild");
		assert.deepStrictEqual(sent, [{ type: "forceRebuild", streamId: "a" }]);

		show(running());
		show(frame());
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "");
	});

	test("an app that cannot show the preview stays on screen with the reason", () => {
		const { page, show } = openCard();
		show(running());
		show(frame());
		show(running("HogeModel is missing"));
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "The preview has a problem");
		assert.match(page.find(".problem-text").textContent ?? "", /HogeModel/);
		assert.ok(!page.isVisible(".diagnostic"), "one line needs no room");

		for (const long of ["HogeModel\nis missing", "x".repeat(1000)]) {
			show(running(long));
			assert.ok(page.isVisible(".diagnostic"), "can be scrolled");
			assert.strictEqual(page.find(".diagnostic").textContent, long);
		}
	});

	test("the end of a stream replaces the preview for good", () => {
		const { page, show } = openCard();
		const stopped = (diagnostic: string) => ({
			streamStopped: {
				reason: "build_error",
				message: "Build failed",
				diagnostic,
			},
		});
		show(status("building"));
		show(frame());
		show(stopped("Build failed\nerror: no such module"));
		show(frame()); // was already on its way
		show(running());
		assert.strictEqual(page.problem, "Build failed");
		const details = page.find(".diagnostic").textContent;
		assert.strictEqual(details, "error: no such module", "no title twice");
		assert.ok(!page.isVisible(".preview-image"));
		assert.strictEqual(page.progress, "");

		const other = openCard();
		other.show(stopped(""));
		assert.ok(!other.page.isVisible(".diagnostic"), "nothing to add");
	});

	test("the same picture is not decoded again", () => {
		const { page, show } = openCard();
		let changes = 0;
		const image = page.find<HTMLImageElement>(".preview-image");
		let src = "";
		Object.defineProperty(image, "src", {
			get: () => src,
			set: (value) => {
				src = value;
				changes++;
			},
		});
		show(running());
		for (const data of ["AAAA", "AAAA", "BBBB"]) show(frame(data));
		assert.strictEqual(changes, 2);
	});

	test("the device has the shape of its screen", () => {
		const { page, show, post } = openCard();
		const image = page.find<HTMLImageElement>(".preview-image");
		const { classList, style } = page.find(".device");
		for (const [device, width, height, isSquare] of [
			["iPhone SE", 375, 667, true],
			["iPhone Air", 630, 1368, false],
			["iPhone Air in landscape", 1368, 630, false],
			["iPad", 820, 1180, true],
		] as const) {
			show(frame());
			Object.defineProperties(image, {
				naturalWidth: { value: width, configurable: true },
				naturalHeight: { value: height, configurable: true },
			});
			image.dispatchEvent(new page.window.Event("load"));
			const ratio = Number(style.getPropertyValue("--ratio"));
			assert.strictEqual(ratio, width / height, device);
			// Round ones would cut off the status bar.
			assert.strictEqual(classList.contains("square"), isSquare, device);
		}

		post({ type: "addCard", streamId: "b", deviceName: "iPad Air" });
		const [, second] = page.document.querySelectorAll(".device");
		assert.ok(second.classList.contains("square"), "before the first picture");
	});

	test("a card goes on to another file", () => {
		const { page, post, show } = openCard();
		assert.ok(!page.isVisible(".btn-next"));
		show({ streamStarted: { previewCount: 2 } });
		assert.ok(page.isVisible(".btn-next"));
		post({ type: "setFile", streamId: "a", fileName: "FugaView.swift" });
		show({ streamStarted: { previewCount: 1 } });
		assert.strictEqual(page.find(".file-name").textContent, "FugaView.swift");
		assert.ok(!page.isVisible(".btn-next"));
	});

	test("says when input does not reach the app", () => {
		const { page, show } = openCard();
		show({ inputStatus: { error: "no text field has the focus" } });
		assert.ok(page.isVisible(".input-error"));
		assert.match(page.find(".input-error").textContent ?? "", /no text field/);
		show({ inputStatus: { error: "" } });
		assert.ok(!page.isVisible(".input-error"));

		show({ inputStatus: { error: "no text field has the focus" } });
		show(running());
		assert.ok(!page.isVisible(".input-error"), "is about another screen");
	});

	test("the extension understands what the page sends", () => {
		const { page, sent } = openCard();
		const streamId = "a";
		for (const name of ["remove", "device", "rebuild", "next"]) {
			page.click(`.btn-${name}`);
		}
		page.mouse("mousemove", 10, 20); // no button pressed
		page.mouse("mousedown", 60, 70);
		// Nothing here waits for an animation frame, of which a hidden page has too few.
		page.mouse("mousemove", 35, 120, 100);
		page.mouse("mousemove", 36, 121, 108); // too soon after the last one
		page.mouse("mousemove", 60, 120, 116);
		page.mouse("mouseup", 110, 20, 117);
		page.mouse("mouseleave", 500, 20, 118); // already up
		page.mouse("mousedown", 10, 20, 119);
		page.mouse("mousemove", 35, 120, 120); // the first one of this touch
		page.mouse("mousemove", 60, 120, 120); // too soon, but the last one
		page.mouse("mouseleave", 500, -5, 121);
		page.press("a");

		assert.deepStrictEqual(sent.map(parseMessage), [
			{ type: "removeStream", streamId },
			{ type: "changeDevice", streamId },
			{ type: "forceRebuild", streamId },
			{ type: "nextPreview", streamId },
			{ type: "touchDown", streamId, x: 0.5, y: 0.25 },
			{ type: "touchMove", streamId, x: 0.25, y: 0.5 },
			{ type: "touchMove", streamId, x: 0.5, y: 0.5 },
			{ type: "touchUp", streamId, x: 1, y: 0 },
			{ type: "touchDown", streamId, x: 0, y: 0 },
			{ type: "touchMove", streamId, x: 0.25, y: 0.5 },
			{ type: "touchMove", streamId, x: 0.5, y: 0.5 },
			{ type: "touchUp", streamId, x: 1, y: 0 },
			{ type: "text", streamId, value: "a" },
		]);
	});

	suite("typing", () => {
		const typed = (sent: unknown[]) =>
			sent
				.map(parseMessage)
				.flatMap((m) => (m?.type === "text" ? [[m.streamId, m.value]] : []));

		test("sends keys and pasted text", () => {
			const { page, sent } = openCard();
			page.press("b"); // before any click
			page.touch();
			page.press("Enter");
			page.press("Backspace");
			page.insert("日本 a");
			for (const key of ["Shift", "Tab", "Escape", "ArrowLeft"])
				page.press(key);
			page.press("c", { metaKey: true });
			assert.deepStrictEqual(typed(sent), [
				["a", "b"],
				["a", "\n"],
				["a", "\b"],
				["a", "日本 a"],
			]);
		});

		// Chrome ends with an input event before compositionend, Safari can send one after it.
		for (const [browser, isLate] of [
			["Chrome", false],
			["Safari", true],
		] as const) {
			test(`waits for the input method in ${browser}`, () => {
				const { page, sent } = openCard();
				page.touch();
				const field = page.find("#typing");
				page.press("k", { keyCode: 229 } as KeyboardEventInit);
				page.find<HTMLTextAreaElement>("#typing").value = "";
				sent.length = 0;
				page.compose("compositionstart");
				page.insert("か", true);
				page.press("Backspace", { isComposing: true });
				page.insert("漢字", true);
				assert.ok(field.classList.contains("composing"), "shows the text");
				assert.deepStrictEqual(typed(sent), []);
				page.press("Enter", { isComposing: true });
				page.compose("compositionend");
				if (isLate) {
					page.insert("");
					page.press("Enter", { keyCode: 229 } as KeyboardEventInit);
				}
				assert.deepStrictEqual(typed(sent), [["a", "漢字"]]);
				assert.ok(!field.classList.contains("composing"));
			});
		}

		test("goes to the card that the user touched last", () => {
			const { page, sent, post, add } = openCard();
			add("b");
			page.press("1");
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.press("2");
			post({ type: "removeCard", streamId: "b" });
			page.press("3");
			assert.deepStrictEqual(typed(sent), [
				["a", "1"],
				["b", "2"],
				["a", "3"],
			]);
		});

		test("goes to the card where the input method began", () => {
			const { page, sent, add } = openCard();
			add("b");
			page.press(""); // gives the field the focus, before any click on a card
			page.find("#typing").focus();
			page.compose("compositionstart");
			page.insert("漢", true);
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.compose("compositionend");
			page.press("1");
			assert.deepStrictEqual(typed(sent), [
				["a", "漢"],
				["b", "1"],
			]);
		});

		test("does not go to another card if the one of the input method is gone", () => {
			const { page, sent, post, add } = openCard();
			add("b");
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.compose("compositionstart");
			page.insert("漢", true);
			post({ type: "removeCard", streamId: "b" });
			page.compose("compositionend");
			page.press("1");
			assert.deepStrictEqual(typed(sent), [["a", "1"]]);
		});

		test("goes on after a click on a button, which keeps its keys", () => {
			const { page, sent } = openCard();
			page.click(".btn-rebuild");
			page.press("a");
			page.find(".btn-rebuild").focus();
			page.press("Enter");
			page.press(" ");
			assert.deepStrictEqual(typed(sent), [["a", "a"]]);
		});
	});
});

suite("bridge.js", () => {
	const files = [
		{ path: "/app/HogeView.swift", name: "HogeView.swift" },
		{ path: "/app/Piyo/PiyoView.swift", name: "Piyo/PiyoView.swift" },
	];
	const runtime = (version: string) => ({
		identifier: `iOS-${version}`,
		name: `iOS ${version}`,
	});
	const devices = [
		{
			identifier: "iPhone-17",
			name: "iPhone 17",
			runtimes: [runtime("9.3"), runtime("26.0")],
		},
		{ identifier: "iPad", name: "iPad", runtimes: [runtime("26.0")] },
	];
	const noCard = {
		streamId: "",
		file: "",
		deviceType: "iPhone-17",
		runtime: "iOS-26.0",
		deviceName: "iPhone 17",
	};
	const hoge = { ...noCard, streamId: "a", file: files[0].path };

	/** Opens the page in a browser. The test plays axe. */
	async function open(
		different: Record<string, { status?: number; body: unknown }> = {},
	) {
		const answers: typeof different = {
			files: { body: files },
			devices: { body: devices },
			commands: { status: 204, body: "" },
			...different,
		};
		const requests: string[] = [];
		const commands: unknown[] = [];
		const problems: unknown[][] = [];
		let source: EventTarget & Record<string, unknown>;
		const page = load(
			html.replace("<head>", () => `<head><script>${bridge}</script>`),
			(window) => {
				window.console.error = (...args: unknown[]) => problems.push(args);
				window.EventSource = class extends window.EventTarget {
					constructor(url: string) {
						super();
						requests.push(url);
						source = this as unknown as typeof source;
					}
				};
				const fetch = async (url: string, init?: { body: string }) => {
					requests.push(url);
					const { status = 200, body } = answers[url];
					if (status === 0) throw new Error("connection refused");
					if (init && status === 204) {
						commands.push(...init.body.split("\n").map((l) => JSON.parse(l)));
					}
					const text = typeof body === "string" ? body : JSON.stringify(body);
					return { ok: status < 400, status, text: async () => text };
				};
				Object.assign(window, { fetch });
			},
		);
		await waitFor("the page to connect", () => requests.length);
		const message = (type: string, data: unknown) =>
			new page.window.MessageEvent(type, { data: JSON.stringify(data) });
		const settle = () => new Promise((resolve) => setTimeout(resolve, 5));
		return {
			page,
			answers,
			requests,
			commands,
			problems,
			settle,
			showCard: (card: object) => source.dispatchEvent(message("card", card)),
			show: (event: object) =>
				(source.onmessage as (e: unknown) => void)(message("message", event)),
			disconnect: () => (source.onerror as () => void)(),
			/** What the button of a menu shows. */
			chosen: (title: RegExp) => {
				const button = page.menu(title).parentElement;
				const parts = button?.querySelectorAll(".choice, .detail") ?? [];
				return [...parts]
					.map((part) => part.textContent)
					.join(" ")
					.trim();
			},
			notice: () =>
				page.isVisible("#axe") ? page.find("#axe").textContent?.trim() : "",
		};
	}

	async function openHoge() {
		const browser = await open();
		browser.showCard(hoge);
		await browser.settle();
		return browser;
	}

	test("shows the preview without waiting for the menus", async () => {
		const { page, requests, showCard, show, settle, chosen } = await open();
		assert.strictEqual(requests[0], "events");
		showCard(hoge);
		show({ streamId: "a", ...running() });
		show({ streamId: "a", ...frame() });
		assert.ok(page.isLive);
		assert.strictEqual(page.find(".device-name").textContent, "iPhone 17");
		assert.strictEqual(chosen(/File/), "HogeView.swift");

		await settle();
		assert.strictEqual(chosen(/File/), "HogeView.swift");
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");
		const groups = [...page.menu(/Device/).children].map((group) => [
			(group as HTMLOptGroupElement).label,
			group.children.length,
		]);
		assert.deepStrictEqual(groups, [
			["iOS 26.0", 2],
			["iOS 9.3", 1],
		]);
	});

	test("starts with the choice of a file", async () => {
		const { page, commands, showCard, settle, chosen } = await open();
		showCard(noCard);
		await settle();
		assert.strictEqual(page.document.querySelector(".card"), null);
		assert.strictEqual(chosen(/File/), "Choose a file");

		page.choose(/Device/, "iPad"); // for the file to come
		const iPad = { deviceType: "iPad", runtime: "iOS-26.0" };
		showCard({ ...noCard, ...iPad, deviceName: "iPad" });
		assert.strictEqual(page.document.querySelector(".card"), null);
		assert.strictEqual(chosen(/Device/), "iPad iOS 26.0");
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.deepStrictEqual(commands, [
			{ addStream: iPad },
			{ switchFile: { file: files[1].path } },
		]);
	});

	test("a choice says only what is new, so that it fits to one just before", async () => {
		const { page, commands, showCard, settle } = await openHoge();
		page.choose(/File/, "PiyoView.swift", "Piyo");
		page.choose(/Device/, "iPhone 17", "iOS 9.3");
		await settle();
		const file = files[1].path;
		assert.deepStrictEqual(commands, [
			{ switchFile: { file } },
			{ addStream: { deviceType: "iPhone-17", runtime: "iOS-9.3" } },
		]);

		showCard({ ...hoge, file });
		assert.strictEqual(page.find(".file-name").textContent, "PiyoView.swift");
		showCard({ ...hoge, streamId: "b", file, deviceName: "iPad" });
		const cards = [...page.document.querySelectorAll<HTMLElement>(".card")];
		assert.deepStrictEqual(
			cards.map((c) => c.dataset.streamId),
			["b"],
		);
		page.press("a");
		await settle();
		assert.deepStrictEqual(commands.slice(2), [
			{ streamId: "b", input: { text: { value: "a" } } },
		]);
	});

	test("touches and buttons reach axe in order", async () => {
		const { page, commands, settle } = await openHoge();
		page.touch();
		page.click(".btn-next");
		page.click(".btn-rebuild");
		await settle();
		const streamId = "a";
		assert.deepStrictEqual(commands, [
			{ streamId, input: { touchDown: { x: 0, y: 0 } } },
			{ streamId, input: { touchUp: { x: 0, y: 0 } } },
			{ streamId, nextPreview: {} },
			{ streamId, forceRebuild: {} },
		]);
	});

	test("a choice that axe does not accept is undone", async () => {
		const { page, answers, settle, chosen, notice } = await openHoge();
		answers.commands = { status: 503, body: "the preview is busy, try again" };
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.strictEqual(chosen(/File/), "HogeView.swift");
		assert.match(notice() ?? "", /busy/);

		answers.commands = { status: 204, body: "" };
		page.touch();
		await settle();
		assert.strictEqual(notice(), "");

		answers.commands = { status: 0, body: "" };
		page.choose(/Device/, "iPad");
		await settle();
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");
		assert.match(notice() ?? "", /does not answer/);
	});

	test("says when axe is gone, and goes on when it is back", async () => {
		const { page, showCard, show, disconnect, notice, settle } =
			await openHoge();
		show({ streamId: "a", ...running() });
		show({ streamId: "a", ...frame() });
		disconnect();
		assert.match(notice() ?? "", /does not answer/);
		page.touch();
		await settle();
		assert.match(notice() ?? "", /does not answer/, "the picture is still old");
		assert.ok(page.isVisible(".preview-image"));
		showCard(hoge);
		assert.strictEqual(notice(), "");
		assert.strictEqual(page.document.querySelectorAll(".card").length, 1);
	});

	test("tells files with the same name apart", async () => {
		const { page, showCard, settle, chosen } = await open({
			files: {
				body: [
					...files,
					{ path: "/app/Fuga/PiyoView.swift", name: "Fuga/PiyoView.swift" },
				],
			},
		});
		showCard(hoge);
		await settle();
		assert.strictEqual(chosen(/File/), "HogeView.swift");
		page.choose(/File/, "PiyoView.swift", "Fuga");
		assert.strictEqual(chosen(/File/), "PiyoView.swift Fuga");
		assert.match(page.menu(/File/).title, /: Fuga\/PiyoView.swift$/);
		assert.match(page.menu(/Device/).title, /: iPhone 17, iOS 26.0$/);
	});

	test("new files appear when the user comes back", async () => {
		const { page, answers, requests, settle, chosen } = await openHoge();
		const comeBack = async () => {
			page.window.dispatchEvent(new page.window.Event("focus"));
			await settle();
		};
		const [first] = page.menu(/File/).options;
		await comeBack();
		assert.strictEqual(page.menu(/File/).options[0], first, "nothing is new");

		const fuga = { path: "/app/FugaView.swift", name: "FugaView.swift" };
		answers.files.body = [fuga];
		await comeBack();
		const names = [...page.menu(/File/).options].map((o) => o.text);
		assert.deepStrictEqual(names, [
			"Choose a file",
			"FugaView.swift",
			"HogeView.swift",
		]);
		assert.strictEqual(chosen(/File/), "HogeView.swift");
		assert.strictEqual(requests.filter((r) => r === "devices").length, 1);
	});

	test("asks for the devices again if that failed", async () => {
		const { page, answers, showCard, settle, chosen, problems } = await open({
			devices: { status: 500, body: "simctl is not there" },
			files: { body: [] },
		});
		showCard(noCard);
		await settle();
		assert.match(String(problems), /simctl is not there/);
		assert.strictEqual(chosen(/Device/), "iPhone 17");
		assert.strictEqual(chosen(/File/), "No file with #Preview found");

		answers.devices = { body: devices };
		page.window.dispatchEvent(new page.window.Event("focus"));
		await settle();
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");
	});
});
