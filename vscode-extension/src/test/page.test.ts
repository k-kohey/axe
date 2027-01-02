// The page that shows the previews: in VS Code with the extension behind it, and in a browser with
// bridge.js and axe itself.
import * as assert from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { type DOMWindow, JSDOM, VirtualConsole } from "jsdom";
import type { Preview } from "../generated/preview";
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
function load(
	source: string,
	prepare: (window: DOMWindow) => void,
	query = "",
): Page {
	const virtualConsole = new VirtualConsole();
	virtualConsole.on("jsdomError", (err) => {
		throw err;
	});
	const { window } = new JSDOM(source, {
		runScripts: "dangerously",
		pretendToBeVisual: true,
		url: `http://127.0.0.1:8123/${query}`,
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

	/** Drags from one point to another around the picture, which is at (10, 20) and 100 x 200 in size. */
	drag(from: [number, number], to: [number, number]): void {
		const box = { left: 10, top: 20, width: 100, height: 200 } as DOMRect;
		this.find(".device").getBoundingClientRect = () => box;
		const frame = this.find(".frame");
		frame.setPointerCapture = () => {}; // jsdom has none
		for (const [type, [clientX, clientY]] of [
			["pointerdown", from],
			["pointermove", to],
			["pointerup", to],
		] as const) {
			const { MouseEvent } = this.window;
			frame.dispatchEvent(new MouseEvent(type, { clientX, clientY }));
		}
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

/** A preview that axe shows. */
const hoge: Preview = {
	id: "1",
	file: "/app/HogeView.swift",
	deviceType: "iPhone-17",
	runtime: "iOS-26.0",
	deviceName: "iPhone 17",
	deviceUdid: "UDID",
	deviceSet: "/Devices",
	phase: "running",
	message: "",
	diagnostic: "",
	inputError: "",
	previewCount: 1,
};
/** It has just been asked for. */
const starting = { ...hoge, deviceUdid: "", phase: "preparing" };

suite("simulator.html", () => {
	/** Opens the page in VS Code with one card. */
	function openCard(first: Preview = starting) {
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
		let previews: Preview[] = [];
		const list = (...all: Preview[]) => {
			previews = all;
			post({ type: "previews", previews });
		};
		/** Changes the first preview. */
		const show = (state: Partial<Preview>) =>
			list({ ...previews[0], ...state }, ...previews.slice(1));
		const frame = (jpeg = "AAAA", id = "1") =>
			post({ type: "frame", id, jpeg });
		list(first);
		return { page, sent, post, list, show, frame };
	}

	/** Opens the page with a card that shows its app. */
	function openRunning() {
		const opened = openCard(hoge);
		opened.frame();
		return opened;
	}

	test("shows the progress until the app is on screen", () => {
		const { page, show, frame } = openCard();
		assert.match(page.progress, /Preparing/);
		for (const [phase, label] of [
			["booting", /Starting the simulator/],
			["building", /Building/],
		] as const) {
			show({ phase });
			assert.match(page.progress, label);
			frame(); // the home screen
			assert.ok(!page.isVisible(".preview-image"));
		}
		show({ phase: "running", deviceUdid: "UDID" });
		assert.match(page.progress, /Opening/);
		frame();
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "");
	});

	test("does not wait forever for another version of axe", () => {
		const { page, show, frame } = openRunning();
		show({ phase: "degraded" });
		frame();
		assert.ok(page.isLive);
	});

	test("the picture stays during a reload", () => {
		const { page, show, frame } = openRunning();
		const image = page.find<HTMLImageElement>(".preview-image");
		show({ phase: "installing" });
		assert.match(page.progress, /Installing/);
		frame("BBBB"); // the home screen
		assert.match(page.progress, /Installing/);
		assert.ok(page.isVisible(".preview-image"));
		assert.match(image.src, /AAAA$/);
		show({ phase: "running" });
		frame();
		assert.ok(page.isLive);
	});

	test("what does not change the picture does not hide it", () => {
		const { page, show, list } = openRunning();
		show({ previewCount: 3 });
		show({ inputError: "no text field has the focus" });
		list(hoge, { ...starting, id: "2" }); // another card
		list(hoge);
		assert.ok(page.isLive);
	});

	test("a new start does not show the picture from before", () => {
		const { page, list, frame } = openRunning();
		const iPad = { deviceType: "iPad", deviceName: "iPad" };
		list({ ...starting, ...iPad });
		assert.match(page.progress, /Preparing/);
		assert.ok(!page.isVisible(".preview-image"));
		assert.strictEqual(page.find(".device-name").textContent, "iPad");
		list({ ...hoge, ...iPad });
		frame();
		assert.ok(page.isLive, "also if the picture is the same");
	});

	test("a failed build keeps the previous preview on screen, and tells why", () => {
		const { page, show, sent, frame } = openRunning();
		show({ phase: "building" });

		const error = "note: 1\nHogeView.swift:5: error: <i>no such</i> module\n";
		show({ phase: "build_failed", diagnostic: error });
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
		assert.deepStrictEqual(sent, [{ type: "rebuild", id: "1" }]);

		show({ phase: "running", diagnostic: "" });
		frame();
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "");
	});

	test("an app that cannot show the preview stays on screen with the reason", () => {
		const { page, show } = openRunning();
		show({ diagnostic: "HogeModel is missing" });
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "The preview has a problem");
		assert.match(page.find(".problem-text").textContent ?? "", /HogeModel/);
		assert.ok(!page.isVisible(".diagnostic"), "one line needs no room");

		for (const long of ["HogeModel\nis missing", "x".repeat(1000)]) {
			show({ diagnostic: long });
			assert.ok(page.isVisible(".diagnostic"), "can be scrolled");
			assert.strictEqual(page.find(".diagnostic").textContent, long);
		}
	});

	test("a preview that has stopped tells why, until it starts again", () => {
		const { page, list, frame } = openRunning();
		const stopped = { ...starting, phase: "stopped", message: "Build failed" };
		list({
			...stopped,
			diagnostic: "Build failed\nerror: no such module",
		});
		assert.strictEqual(page.problem, "Build failed");
		const details = page.find(".diagnostic").textContent;
		assert.strictEqual(details, "error: no such module", "no title twice");
		assert.ok(!page.isVisible(".preview-image"));
		assert.strictEqual(page.progress, "");

		list(stopped);
		assert.ok(!page.isVisible(".diagnostic"), "nothing to add");

		list(starting);
		assert.match(page.progress, /Preparing/);
		assert.strictEqual(page.problem, "");
		list(hoge);
		frame();
		assert.ok(page.isLive);
	});

	test("the same picture is not decoded again", () => {
		const { page, frame } = openCard(hoge);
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
		for (const jpeg of ["AAAA", "AAAA", "BBBB"]) frame(jpeg);
		assert.strictEqual(changes, 2);
	});

	test("the device has the shape of its screen", () => {
		const { page, list, frame } = openCard(hoge);
		const image = page.find<HTMLImageElement>(".preview-image");
		const { classList, style } = page.find(".device");
		for (const [device, width, height, isSquare] of [
			["iPhone SE", 375, 667, true],
			["iPhone Air", 630, 1368, false],
			["iPhone Air in landscape", 1368, 630, false],
			["iPad", 820, 1180, true],
		] as const) {
			frame();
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

		list(hoge, { ...starting, id: "2", deviceName: "iPad Air" });
		const [, second] = page.document.querySelectorAll(".device");
		assert.ok(second.classList.contains("square"), "before the first picture");
	});

	test("a card goes on to another file", () => {
		const { page, show } = openRunning();
		assert.ok(!page.isVisible(".btn-next"));
		show({ previewCount: 2 });
		assert.ok(page.isVisible(".btn-next"));
		show({ previewCount: 1, file: "/app/FugaView.swift" });
		assert.strictEqual(page.find(".file-name").textContent, "FugaView.swift");
		assert.ok(!page.isVisible(".btn-next"));
	});

	test("says when input does not reach the app", () => {
		const { page, show } = openRunning();
		show({ inputError: "no text field has the focus" });
		assert.ok(page.isVisible(".input-error"));
		assert.match(page.find(".input-error").textContent ?? "", /no text field/);
		show({ inputError: "" });
		assert.ok(!page.isVisible(".input-error"));
	});

	test("the cards are in the order of axe", () => {
		const { page, list } = openCard();
		const all = ["1", "2", "3"].map((id) => ({ ...hoge, id }));
		const order = () =>
			[...page.document.querySelectorAll<HTMLElement>(".card")].map(
				(card) => card.dataset.id,
			);
		const [first] = page.document.querySelectorAll(".card");
		list(...all);
		assert.deepStrictEqual(order(), ["1", "2", "3"]);
		list(all[2], all[0]);
		assert.deepStrictEqual(order(), ["3", "1"]);
		assert.strictEqual(page.document.querySelectorAll(".card")[1], first);
	});

	suite("the size", () => {
		const chosen = (page: Page, i = 0) =>
			page.document
				.querySelectorAll<HTMLElement>(".device")
				[i].style.getPropertyValue("--chosen");

		/** A card whose device is 100 x 200 and has room for 500 x 1000. */
		function openResizable() {
			const opened = openRunning();
			const { page } = opened;
			const stage = page.find(".stage");
			Object.defineProperties(stage, {
				clientWidth: { value: 500 },
				clientHeight: { value: 1000 },
			});
			page.find(".device").style.setProperty("--ratio", "0.5");
			return opened;
		}

		// The middle of the device is at (60, 120).
		for (const [what, from, to, height] of [
			["right edge", [110, 120], [160, 120], 400],
			["left edge", [10, 120], [-15, 300], 300],
			["top edge", [60, 20], [500, -30], 300],
			["bottom edge", [60, 220], [60, 170], 120],
			["corner", [110, 220], [160, 320], 400],
			["other corner", [10, 20], [-15, -30], 300],
			["corner beyond the room", [110, 220], [1110, 2220], 1000],
			["edge beyond the middle", [110, 120], [10, 120], 120],
		] as const) {
			test(`follows the ${what}`, () => {
				const { page, sent } = openResizable();
				page.drag([...from], [...to]);
				assert.strictEqual(chosen(page), `${height}px`);
				assert.deepStrictEqual(sent, [
					{ type: "sizes", sizes: { "iPhone 17": height } },
				]);
			});
		}

		test("does not change in the middle, which is free before the first picture", () => {
			const { page, sent } = openResizable();
			page.drag([60, 120], [160, 120]);
			assert.strictEqual(chosen(page), "");
			assert.deepStrictEqual(sent, []);
		});

		test("is that of the device on all cards, until a double click", () => {
			const { page, list, sent } = openResizable();
			page.drag([110, 120], [160, 120]);
			list(
				hoge,
				{ ...hoge, id: "2" },
				{ ...hoge, id: "3", deviceName: "iPad" },
			);
			assert.strictEqual(chosen(page, 1), "400px");
			assert.strictEqual(chosen(page, 2), "");

			const { MouseEvent } = page.window;
			page.find(".frame").dispatchEvent(new MouseEvent("dblclick"));
			assert.strictEqual(chosen(page), "");
			assert.strictEqual(chosen(page, 1), "");
			assert.deepStrictEqual(sent.pop(), { type: "sizes", sizes: {} });
		});

		test("comes back, unless it makes no sense", () => {
			const { page, post, list } = openCard();
			const sizes = { "iPhone 17": 500, iPad: 1, "iPhone SE": "large" };
			post({ type: "sizes", sizes });
			assert.strictEqual(chosen(page), "500px");
			for (const deviceName of ["iPad", "iPhone SE"]) {
				list({ ...hoge, deviceName });
				assert.strictEqual(chosen(page), "", deviceName);
			}
			post({ type: "sizes", sizes: null });
		});
	});

	test("the extension understands what the page sends", () => {
		const { page, sent } = openCard();
		const id = "1";
		const input = (input: object) => ({ type: "input", id, input });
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
			{ type: "remove", id },
			{ type: "changeDevice", id },
			{ type: "rebuild", id },
			{ type: "next", id },
			input({ touchDown: { x: 0.5, y: 0.25 } }),
			input({ touchMove: { x: 0.25, y: 0.5 } }),
			input({ touchMove: { x: 0.5, y: 0.5 } }),
			input({ touchUp: { x: 1, y: 0 } }),
			input({ touchDown: { x: 0, y: 0 } }),
			input({ touchMove: { x: 0.25, y: 0.5 } }),
			input({ touchMove: { x: 0.5, y: 0.5 } }),
			input({ touchUp: { x: 1, y: 0 } }),
			input({ text: { value: "a" } }),
		]);
	});

	suite("typing", () => {
		const typed = (sent: unknown[]) =>
			sent
				.map(parseMessage)
				.flatMap((m) =>
					m?.type === "input" && m.input.text
						? [[m.id, m.input.text.value]]
						: [],
				);
		const other = { ...starting, id: "2" };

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
				["1", "b"],
				["1", "\n"],
				["1", "\b"],
				["1", "日本 a"],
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
				assert.deepStrictEqual(typed(sent), [["1", "漢字"]]);
				assert.ok(!field.classList.contains("composing"));
			});
		}

		test("goes to the card that the user touched last", () => {
			const { page, sent, list } = openCard();
			list(starting, other);
			page.press("1");
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.press("2");
			list(starting);
			page.press("3");
			assert.deepStrictEqual(typed(sent), [
				["1", "1"],
				["2", "2"],
				["1", "3"],
			]);
		});

		test("goes to the card where the input method began", () => {
			const { page, sent, list } = openCard();
			list(starting, other);
			page.press(""); // gives the field the focus, before any click on a card
			page.find("#typing").focus();
			page.compose("compositionstart");
			page.insert("漢", true);
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.compose("compositionend");
			page.press("1");
			assert.deepStrictEqual(typed(sent), [
				["1", "漢"],
				["2", "1"],
			]);
		});

		test("does not go to another card if the one of the input method is gone", () => {
			const { page, sent, list } = openCard();
			list(starting, other);
			const [, second] = page.document.querySelectorAll(".preview-image");
			second.dispatchEvent(new page.window.MouseEvent("mousedown"));
			page.compose("compositionstart");
			page.insert("漢", true);
			list(starting);
			page.compose("compositionend");
			page.press("1");
			assert.deepStrictEqual(typed(sent), [["1", "1"]]);
		});

		test("goes on after a click on a button, which keeps its keys", () => {
			const { page, sent } = openCard();
			page.click(".btn-rebuild");
			page.press("a");
			page.find(".btn-rebuild").focus();
			page.press("Enter");
			page.press(" ");
			assert.deepStrictEqual(typed(sent), [["1", "a"]]);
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
	const shownDevice = { deviceType: "iPhone-17", runtime: "iOS-26.0" };

	/** Opens the page in a browser. The test plays axe. */
	async function open(
		different: Record<string, { status?: number; body?: unknown }> = {},
		query = "",
		cookies = "",
	) {
		const answers: typeof different = {
			files: { body: { files } },
			devices: { body: { devices, default: shownDevice } },
			...different,
		};
		/** What the page has loaded. */
		const requests: string[] = [];
		/** What it has asked axe to do. */
		const commands: unknown[][] = [];
		const problems: unknown[][] = [];
		let source: EventTarget & Record<string, unknown>;
		const page = load(
			html.replace("<head>", () => `<head><script>${bridge}</script>`),
			(window) => {
				for (const cookie of cookies.split("; ")) {
					window.document.cookie = cookie;
				}
				window.console.error = (...args: unknown[]) => problems.push(args);
				window.EventSource = class extends window.EventTarget {
					constructor(url: string) {
						super();
						requests.push(url);
						source = this as unknown as typeof source;
					}
				};
				const fetch = async (
					url: string,
					init?: { method: string; body?: string },
				) => {
					const input = /input$/.test(url) ? { status: 204 } : { body: hoge };
					const { status = 200, body = "" } =
						answers[init ? "commands" : url] ?? input;
					if (status === 0) throw new Error("connection refused");
					if (init) {
						const content = JSON.parse(init.body ?? "{}");
						commands.push([`${init.method} ${url}`, content]);
					} else {
						requests.push(url);
					}
					const text = JSON.stringify(body);
					return {
						ok: status < 400,
						status,
						text: async () => text,
						json: async () => JSON.parse(text),
					};
				};
				Object.assign(window, { fetch });
			},
			query,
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
			show: (...previews: object[]) =>
				source.dispatchEvent(message("previews", { previews })),
			frame: (id = "1") =>
				source.dispatchEvent(message("frame", { id, jpeg: "AAAA" })),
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
		browser.show(hoge);
		await browser.settle();
		return browser;
	}

	test("shows the preview without waiting for the menus", async () => {
		const { page, requests, show, frame, settle, chosen } = await open();
		assert.strictEqual(requests[0], "events");
		show(hoge);
		frame();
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

	const piyo = files[1].path;
	const iPad = { deviceType: "iPad", runtime: "iOS-26.0" };

	test("starts with the choice of a file", async () => {
		const { page, commands, show, settle, chosen } = await open();
		show();
		await settle();
		assert.strictEqual(page.document.querySelector(".card"), null);
		assert.strictEqual(chosen(/File/), "Choose a file");
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");

		page.choose(/File/, "PiyoView.swift", "Piyo");
		page.choose(/File/, "HogeView.swift"); // before axe answers
		await settle();
		// It names no device, so that axe takes the simulator of the user.
		assert.deepStrictEqual(commands, [
			["POST previews", { file: piyo }],
			["PATCH previews/1", { file: hoge.file }],
		]);
		assert.ok(page.document.body.classList.contains("empty"));
		show(hoge);
		assert.ok(!page.document.body.classList.contains("empty"));
	});

	test("the first file can have another device", async () => {
		const { page, commands, show, settle, chosen } = await open();
		show();
		await settle();
		page.choose(/Device/, "iPad");
		show(); // something has happened that the page does not show
		await settle();
		assert.deepStrictEqual(commands, [], "there is nothing to show yet");
		assert.strictEqual(chosen(/Device/), "iPad iOS 26.0");
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.deepStrictEqual(commands, [
			["POST previews", { file: piyo, ...iPad }],
		]);
	});

	test("a choice says only what is new, so that it fits to one just before", async () => {
		const { page, commands, show, settle } = await openHoge();
		page.choose(/File/, "PiyoView.swift", "Piyo");
		page.choose(/Device/, "iPhone 17", "iOS 9.3");
		await settle();
		assert.deepStrictEqual(commands, [
			["PATCH previews/1", { file: piyo }],
			["PATCH previews/1", { deviceType: "iPhone-17", runtime: "iOS-9.3" }],
		]);
		show({ ...hoge, file: piyo });
		assert.strictEqual(page.find(".file-name").textContent, "PiyoView.swift");
	});

	test("news about the preview do not undo a choice", async () => {
		const { page, show, chosen } = await openHoge();
		page.choose(/File/, "PiyoView.swift", "Piyo");
		show({ ...hoge, phase: "building" });
		assert.strictEqual(chosen(/File/), "PiyoView.swift");
		show({ ...hoge, deviceName: "iPad", ...iPad });
		assert.strictEqual(chosen(/File/), "HogeView.swift");
	});

	test("shows the preview that its address names, or the oldest one", async () => {
		const other = { ...hoge, id: "2", file: piyo };
		const names = (page: Page) =>
			[...page.document.querySelectorAll(".file-name")].map(
				(name) => name.textContent,
			);
		const { page, show } = await openHoge();
		show(hoge, other);
		assert.deepStrictEqual(names(page), ["HogeView.swift"]);

		const named = await open({}, "?preview=2");
		named.show(hoge, other);
		named.frame("1"); // is not on this page
		assert.deepStrictEqual(names(named.page), ["PiyoView.swift"]);
		assert.ok(!named.page.isLive);
		named.show(hoge);
		assert.deepStrictEqual(names(named.page), ["HogeView.swift"]);
		assert.ok(named.page.isLive, "its picture came before");
	});

	test("does not show the old picture of a preview that starts again", async () => {
		const other = { ...hoge, id: "2", file: piyo };
		const { page, show, frame } = await openHoge();
		show(hoge, other);
		frame("2");
		const starting = { ...other, deviceUdid: "", phase: "running" };
		show(hoge, starting);
		show(starting); // the first one was closed
		assert.ok(!page.isLive);
	});

	test("touches and buttons reach axe in order", async () => {
		const { page, commands, settle } = await openHoge();
		page.touch();
		page.touch();
		page.click(".btn-next");
		page.click(".btn-rebuild");
		page.press("a");
		await settle();
		const down = { touchDown: { x: 0, y: 0 } };
		const up = { touchUp: { x: 0, y: 0 } };
		assert.deepStrictEqual(commands, [
			["POST previews/1/input", { inputs: [down] }],
			["POST previews/1/input", { inputs: [up, down, up] }], // in the meantime
			["POST previews/1/next", {}],
			["POST previews/1/rebuild", {}],
			["POST previews/1/input", { inputs: [{ text: { value: "a" } }] }],
		]);
	});

	test("a choice that axe does not accept is undone", async () => {
		const { page, answers, settle, chosen, notice } = await openHoge();
		const error = "/app/Piyo/PiyoView.swift is no Swift file";
		answers.commands = { status: 400, body: { error } };
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.strictEqual(chosen(/File/), "HogeView.swift");
		assert.strictEqual(notice(), error);

		delete answers.commands;
		page.touch();
		await settle();
		assert.strictEqual(notice(), "");

		answers.commands = { status: 0, body: "" };
		page.choose(/Device/, "iPad");
		await settle();
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");
		assert.match(notice() ?? "", /does not answer/);
	});

	test("a touch can come too late", async () => {
		const { page, answers, settle, notice } = await openHoge();
		const error = "the preview has stopped";
		answers.commands = { status: 409, body: { error } };
		page.touch();
		await settle();
		assert.strictEqual(notice(), "", "the page shows that anyway");
		page.click(".btn-next");
		await settle();
		assert.strictEqual(notice(), error);
	});

	test("remembers the size", async () => {
		const { page } = await openHoge();
		page.find(".device").style.setProperty("--ratio", "0.5");
		Object.defineProperties(page.find(".stage"), {
			clientWidth: { value: 500 },
			clientHeight: { value: 1000 },
		});
		page.drag([110, 120], [160, 120]);
		const { cookie } = page.document;
		assert.match(cookie, /400/);

		for (const [stored, size] of [
			[`a=1; ${cookie}; b=2`, "400px"],
			["axe-sizes=oh no", ""],
		]) {
			const again = await open({}, "", stored);
			again.show(hoge);
			const { style } = again.page.find(".device");
			assert.strictEqual(style.getPropertyValue("--chosen"), size, stored);
		}
	});

	test("says when axe is gone, and goes on when it is back", async () => {
		const { page, show, frame, disconnect, notice, settle, answers } =
			await openHoge();
		frame();
		disconnect();
		assert.match(notice() ?? "", /does not answer/);
		page.touch();
		await settle();
		assert.match(notice() ?? "", /does not answer/, "the picture is still old");
		assert.ok(page.isLive);
		answers.commands = { status: 0, body: "" };
		page.touch();
		await settle();
		show(hoge);
		assert.strictEqual(notice(), "");

		const error = "the preview has stopped";
		answers.commands = { status: 409, body: { error } };
		page.click(".btn-next");
		await settle();
		show(hoge);
		assert.strictEqual(notice(), error, "axe has answered that");
		assert.ok(page.isLive);
		assert.strictEqual(page.document.querySelectorAll(".card").length, 1);
	});

	test("tells files with the same name apart", async () => {
		const other = {
			path: "/app/Fuga/PiyoView.swift",
			name: "Fuga/PiyoView.swift",
		};
		const { page, show, settle, chosen } = await open({
			files: { body: { files: [...files, other] } },
		});
		show(hoge);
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
		answers.files.body = { files: [fuga] };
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
		const { page, answers, show, settle, chosen, problems } = await open({
			devices: { status: 500, body: { error: "simctl is not there" } },
			files: { body: { files: [] } },
		});
		show();
		await settle();
		assert.match(String(problems), /simctl is not there/);
		assert.strictEqual(chosen(/Device/), "");
		assert.strictEqual(chosen(/File/), "No file with #Preview found");

		answers.devices = { body: { devices, default: shownDevice } };
		page.window.dispatchEvent(new page.window.Event("focus"));
		await settle();
		assert.strictEqual(chosen(/Device/), "iPhone 17 iOS 26.0");
	});
});
