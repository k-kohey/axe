// The page of axe preview serve, which the extension shows, too. Its tests are here, where the tools for tests in
// JavaScript are.
import * as assert from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { type DOMWindow, JSDOM, VirtualConsole } from "jsdom";
import type { Input, Preview } from "../generated/preview";

const folder = path.resolve(__dirname, "../../../cmd/internal/preview/web");
const read = (name: string) =>
	fs.readFileSync(path.join(folder, name), "utf-8");
const reference = '<script src="page.js" defer blocking="render"></script>';
const html = read("page.html");
assert.ok(html.includes(reference));
const source = html
	.replace(reference, "")
	.replace("</body>", () => `<script>${read("page.js")}</script></body>`);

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
		return !this.find(selector).closest("[hidden]") && !this.isEmpty;
	}

	/** Whether the page shows no preview, but asks for a file. */
	get isEmpty(): boolean {
		return this.document.body.classList.contains("empty");
	}

	/** What the button of a menu shows. */
	chosen(title: RegExp): string {
		const button = this.menu(title).parentElement;
		const parts = button?.querySelectorAll(".choice, .detail") ?? [];
		const texts = [...parts].map((part) => part.textContent);
		return texts.join(" ").trim();
	}

	/** What is wrong with the connection or the last request, or "" if nothing is. */
	get notice(): string {
		const isVisible = !this.find("#axe").hidden;
		return isVisible ? (this.find("#axe").textContent ?? "").trim() : "";
	}

	/** The height that the user has chosen for the device. */
	get height(): string {
		return this.find(".device").style.getPropertyValue("--chosen");
	}

	/** What goes on, or "" if nothing does. */
	get progress(): string {
		const isBusy = this.document.body.classList.contains("busy");
		return isBusy && !this.isEmpty
			? (this.find(".progress-text").textContent ?? "")
			: "";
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
	previewIndex: 0,
	previewTitles: [""],
};
/** It has just been asked for. */
const starting = { ...hoge, deviceUdid: "", phase: "preparing" };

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

interface Setup {
	/** What axe answers, by the path, or for all "commands". */
	answers?: Record<string, { status?: number; body?: unknown }>;
	/** The query and the fragment. */
	address?: string;
	cookies?: string;
	/** The computer where the browser runs. */
	platform?: string;
	/** Gets what the page posts to its parent. Without it, the page is in no frame. */
	parent?: { postMessage(message: unknown, origin: string): void };
}

/** Opens the page. The test plays axe. Errors of the script fail the test. */
async function open(setup: Setup = {}) {
	const answers: NonNullable<Setup["answers"]> = {
		files: { body: { files } },
		devices: { body: { devices, default: shownDevice } },
		...setup.answers,
	};
	/** What the page has loaded. */
	const requests: string[] = [];
	/** What it has asked axe to do. */
	const commands: [string, { inputs?: object[] }][] = [];
	const problems: unknown[][] = [];
	/** That the page goes to another address. jsdom tells no more. */
	const navigations: string[] = [];
	let events: EventTarget & Record<string, unknown>;
	const systemColors = Object.assign(new EventTarget(), { matches: false });

	const virtualConsole = new VirtualConsole();
	virtualConsole.on("jsdomError", (err) => {
		if (/navigation/.test(err.message)) navigations.push(err.message);
		else throw err;
	});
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
	const { window } = new JSDOM(source, {
		runScripts: "dangerously",
		pretendToBeVisual: true,
		url: `http://127.0.0.1:8123/${setup.address ?? ""}`,
		virtualConsole,
		beforeParse(window) {
			for (const cookie of (setup.cookies ?? "").split("; ")) {
				window.document.cookie = cookie;
			}
			window.console.error = (...args: unknown[]) => problems.push(args);
			window.EventSource = class extends window.EventTarget {
				constructor(url: string) {
					super();
					requests.push(url);
					events = this as unknown as typeof events;
				}
			};
			const { parent = window, platform = "MacIntel" } = setup;
			Object.defineProperty(window.navigator, "platform", { value: platform });
			Object.defineProperty(window, "parent", { value: parent });
			Object.assign(window, { fetch, matchMedia: () => systemColors });
		},
	});
	const page = new Page(window);
	const tell = (type: string, data: unknown) =>
		events.dispatchEvent(
			new window.MessageEvent(type, { data: JSON.stringify(data) }),
		);
	let previews: Preview[] = [];
	const list = (...all: Preview[]) => {
		previews = all;
		tell("previews", { previews });
	};
	return {
		page,
		answers,
		requests,
		commands,
		problems,
		navigations,
		systemColors,
		list,
		/** Changes the first preview. */
		show: (state: Partial<Preview>) =>
			list({ ...previews[0], ...state }, ...previews.slice(1)),
		frame: (jpeg = "AAAA", id = "1") => tell("frame", { id, jpeg }),
		disconnect: () => (events.onerror as () => void)(),
		settle: () => new Promise((resolve) => setTimeout(resolve, 5)),
		/** The touches and texts that the page has sent, each with the ID of the preview. */
		inputs: () =>
			commands.flatMap(([request, { inputs }]) =>
				(inputs ?? []).map((input) => [request.split("/")[1], input]),
			),
	};
}

/** Opens the page with one preview, after it has loaded the menus. */
async function openWith(preview: Preview, setup?: Setup) {
	const opened = await open(setup);
	opened.list(preview);
	await opened.settle();
	return opened;
}

/** Opens the page with a preview whose app is on the screen. */
async function openRunning() {
	const opened = await openWith(hoge);
	opened.frame();
	return opened;
}

suite("the page", () => {
	test("shows the progress until the app is on screen", async () => {
		const { page, show, frame } = await openWith(starting);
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

	test("does not wait forever for another version of axe", async () => {
		const { page, show, frame } = await openRunning();
		show({ phase: "degraded" });
		frame();
		assert.ok(page.isLive);
	});

	test("the picture stays during a reload", async () => {
		const { page, show, frame } = await openRunning();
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

	test("what does not change the picture does not hide it", async () => {
		const { page, show, list } = await openRunning();
		show({ previewCount: 3, previewTitles: ["Light", "Dark", ""] });
		show({ inputError: "no text field has the focus" });
		list(hoge, { ...starting, id: "2" }); // not on this page
		list(hoge);
		assert.ok(page.isLive);
	});

	test("a new start does not show the picture from before", async () => {
		const { page, list, frame } = await openRunning();
		const iPad = {
			deviceType: "iPad",
			runtime: "iOS-26.0",
			deviceName: "iPad",
		};
		list({ ...starting, ...iPad });
		assert.match(page.progress, /Preparing/);
		assert.ok(!page.isVisible(".preview-image"));
		assert.strictEqual(page.chosen(/Device/), "iPad iOS 26.0");
		list({ ...hoge, ...iPad });
		frame();
		assert.ok(page.isLive, "also if the picture is the same");
	});

	test("a failed build keeps the previous preview on screen, and tells why", async () => {
		const { page, show, commands, frame, settle } = await openRunning();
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
		await settle();
		assert.deepStrictEqual(commands, [["POST previews/1/rebuild", {}]]);

		show({ phase: "running", diagnostic: "" });
		frame();
		assert.ok(page.isLive);
		assert.strictEqual(page.problem, "");
	});

	test("an app that cannot show the preview stays on screen with the reason", async () => {
		const { page, show } = await openRunning();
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

	test("a preview that has stopped tells why, until it starts again", async () => {
		const { page, list, frame } = await openRunning();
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

	test("the same picture is not decoded again", async () => {
		const { page, frame } = await openWith(hoge);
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

	test("the device has the shape of its screen", async () => {
		const { page, list, frame } = await openWith(hoge);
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

		for (const [deviceName, isSquare] of [
			["iPad Air", true],
			["iPhone 17", false],
			["iPhone SE 3rd generation", true],
		] as const) {
			list({ ...starting, deviceName });
			const message = `${deviceName}, before the first picture`;
			assert.strictEqual(classList.contains("square"), isSquare, message);
		}
	});

	test("goes on to another file", async () => {
		const { page, show } = await openRunning();
		assert.ok(!page.isVisible(".btn-next"));
		show({ previewCount: 2, previewTitles: ["Light", "Dark"] });
		assert.ok(page.isVisible(".btn-next"));
		show({
			previewCount: 1,
			previewTitles: [""],
			file: "/app/FugaView.swift",
		});
		assert.strictEqual(page.chosen(/File/), "FugaView.swift");
		assert.ok(!page.isVisible(".btn-next"));
	});

	test("tells which preview of the file it shows", async () => {
		const { page, show } = await openRunning();
		assert.ok(!page.isVisible("#preview"), "there is nothing to choose");
		const previewTitles = ["Light", "", "Light"];
		show({ previewCount: 3, previewTitles });
		assert.ok(page.isVisible("#preview"));
		assert.strictEqual(page.chosen(/Preview/), "Light 1/3");
		show({ previewCount: 3, previewTitles, previewIndex: 1 });
		assert.strictEqual(page.chosen(/Preview/), "Untitled 2/3");
		const listed = [...page.menu(/Preview/).options].map((o) => o.text);
		assert.deepStrictEqual(listed, ["Light", "Untitled 2", "Light"]);
		show({ previewCount: 3, previewTitles, previewIndex: 2 });
		assert.strictEqual(page.chosen(/Preview/), "Light 3/3");
		assert.match(page.find("#preview").title, /Light, 3 of 3/);

		show({
			previewCount: 2,
			previewTitles: ["Light", "Dark"],
			previewIndex: 0,
		});
		assert.strictEqual(page.chosen(/Preview/), "Light 1/2");
		const labels = [...page.menu(/Preview/).options].map((o) => o.text);
		assert.deepStrictEqual(labels, ["Light", "Dark"]);
	});

	test("lets the user choose a preview also without an app", async () => {
		const { page, list } = await openRunning();
		const two = { previewCount: 2, previewTitles: ["Light", "Dark"] };
		list({ ...starting, ...two });
		assert.ok(page.isVisible("#preview"));
		assert.ok(!page.isVisible(".btn-next"));
	});

	test("says when input does not reach the app", async () => {
		const { page, show } = await openRunning();
		show({ inputError: "no text field has the focus" });
		assert.ok(page.isVisible("#input-error"));
		assert.match(page.find("#input-error").textContent ?? "", /no text field/);
		show({ inputError: "" });
		assert.ok(!page.isVisible("#input-error"));
	});

	suite("the size", () => {
		const stored = ({ document }: Page) =>
			decodeURIComponent(document.cookie).match(/axe-sizes=([^;]*)/)?.[1];

		/** The device is 100 x 200 and has room for 500 x 1000. */
		async function openResizable() {
			const opened = await openRunning();
			const { page } = opened;
			Object.defineProperties(page.find(".stage"), {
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
			test(`follows the ${what}`, async () => {
				const { page } = await openResizable();
				page.drag([...from], [...to]);
				assert.strictEqual(page.height, `${height}px`);
				assert.strictEqual(stored(page), `{"iPhone 17":${height}}`);
			});
		}

		test("does not change in the middle, which is free before the first picture", async () => {
			const { page } = await openResizable();
			page.drag([60, 120], [160, 120]);
			assert.strictEqual(page.height, "");
			assert.strictEqual(stored(page), undefined);
		});

		test("is that of the device, until a double click", async () => {
			const { page, list } = await openResizable();
			page.drag([110, 120], [160, 120]);
			list({ ...hoge, deviceName: "iPad" });
			assert.strictEqual(page.height, "");
			list({ ...hoge, id: "2" });
			assert.strictEqual(page.height, "400px");

			const { MouseEvent } = page.window;
			page.find(".frame").dispatchEvent(new MouseEvent("dblclick"));
			assert.strictEqual(page.height, "");
			assert.strictEqual(stored(page), "{}");
		});

		test("comes back, unless it makes no sense", async () => {
			const first = await openResizable();
			first.page.drag([110, 120], [160, 120]);
			const { cookie } = first.page.document;
			const sizes = { "iPhone 17": 500, iPad: 1, "iPhone SE": "large" };
			for (const [cookies, deviceName, height] of [
				[`a=1; ${cookie}; b=2`, "iPhone 17", "400px"],
				[`axe-sizes=${JSON.stringify(sizes)}`, "iPhone 17", "500px"],
				[`axe-sizes=${JSON.stringify(sizes)}`, "iPad", ""],
				[`axe-sizes=${JSON.stringify(sizes)}`, "iPhone SE", ""],
				["axe-sizes=null", "iPhone 17", ""],
				["axe-sizes=oh no", "iPhone 17", ""],
			]) {
				const { page } = await openWith({ ...hoge, deviceName }, { cookies });
				assert.strictEqual(page.height, height, `${cookies} ${deviceName}`);
			}
		});
	});

	test("touches reach the app", async () => {
		const { page, inputs, settle } = await openRunning();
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

		await settle();
		assert.deepStrictEqual(
			inputs().map(([, input]) => input),
			[
				{ touchDown: { x: 0.5, y: 0.25 } },
				{ touchMove: { x: 0.25, y: 0.5 } },
				{ touchMove: { x: 0.5, y: 0.5 } },
				{ touchUp: { x: 1, y: 0 } },
				{ touchDown: { x: 0, y: 0 } },
				{ touchMove: { x: 0.25, y: 0.5 } },
				{ touchMove: { x: 0.5, y: 0.5 } },
				{ touchUp: { x: 1, y: 0 } },
				{ text: { value: "a" } },
			],
		);
	});

	suite("typing", () => {
		async function openTyping() {
			const opened = await openRunning();
			const typed = () =>
				opened
					.inputs()
					.flatMap(([, input]) => (input as Input).text?.value ?? []);
			return { ...opened, typed };
		}

		test("sends keys and pasted text", async () => {
			const { page, settle, typed } = await openTyping();
			page.press("b"); // before any click
			page.touch();
			page.press("Enter");
			page.press("Backspace");
			page.insert("日本 a");
			for (const key of ["Shift", "Tab", "Escape", "ArrowLeft"])
				page.press(key);
			page.press("c", { metaKey: true });
			await settle();
			assert.deepStrictEqual(typed(), ["b", "\n", "\b", "日本 a"]);
		});

		// Chrome ends with an input event before compositionend, Safari can send one after it.
		for (const [browser, isLate] of [
			["Chrome", false],
			["Safari", true],
		] as const) {
			test(`waits for the input method in ${browser}`, async () => {
				const { page, settle, typed } = await openTyping();
				page.touch();
				const field = page.find("#typing");
				page.press("k", { keyCode: 229 } as KeyboardEventInit);
				page.find<HTMLTextAreaElement>("#typing").value = "";
				await settle();
				const before = typed().length;
				page.compose("compositionstart");
				page.insert("か", true);
				page.press("Backspace", { isComposing: true });
				page.insert("漢字", true);
				assert.ok(field.classList.contains("composing"), "shows the text");
				await settle();
				assert.deepStrictEqual(typed().slice(before), []);
				page.press("Enter", { isComposing: true });
				page.compose("compositionend");
				if (isLate) {
					page.insert("");
					page.press("Enter", { keyCode: 229 } as KeyboardEventInit);
				}
				await settle();
				assert.deepStrictEqual(typed().slice(before), ["漢字"]);
				assert.ok(!field.classList.contains("composing"));
			});
		}

		test("of an input method does not go to another preview than where it began", async () => {
			const { page, list, inputs, settle } = await openTyping();
			page.touch();
			page.compose("compositionstart");
			page.insert("漢", true);
			list({ ...hoge, id: "2" }); // the first one is gone
			page.compose("compositionend");
			page.press("1");
			await settle();
			const last = inputs().slice(2); // after the touch
			assert.deepStrictEqual(last, [["2", { text: { value: "1" } }]]);
		});

		test("goes on after a click on a button, which keeps its keys", async () => {
			const { page, settle, typed } = await openTyping();
			page.click(".btn-rebuild");
			page.press("a");
			page.find(".btn-rebuild").focus();
			page.press("Enter");
			page.press(" ");
			await settle();
			assert.deepStrictEqual(typed(), ["a"]);
		});
	});
});

suite("the page and axe", () => {
	test("shows the preview without waiting for the menus", async () => {
		const { page, requests, list, frame, settle } = await open();
		assert.strictEqual(requests[0], "events");
		list(hoge);
		frame();
		assert.ok(page.isLive);
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");

		await settle();
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");
		assert.strictEqual(page.chosen(/Device/), "iPhone 17 iOS 26.0");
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
		const { page, commands, list, settle } = await open();
		list();
		await settle();
		assert.ok(page.isEmpty);
		assert.strictEqual(page.chosen(/File/), "Choose a file");
		assert.strictEqual(page.chosen(/Device/), "iPhone 17 iOS 26.0");

		page.choose(/File/, "PiyoView.swift", "Piyo");
		page.choose(/File/, "HogeView.swift"); // before axe answers
		await settle();
		// It names no device, so that axe takes the simulator of the user.
		assert.deepStrictEqual(commands, [
			["POST previews", { file: piyo }],
			["PATCH previews/1", { file: hoge.file }],
		]);
		assert.ok(page.isEmpty);
		list(hoge);
		assert.ok(!page.isEmpty);
	});

	test("the first file can have another device", async () => {
		const { page, commands, list, settle } = await open();
		list();
		await settle();
		page.choose(/Device/, "iPad");
		list(); // something has happened that the page does not show
		await settle();
		assert.deepStrictEqual(commands, [], "there is nothing to show yet");
		assert.strictEqual(page.chosen(/Device/), "iPad iOS 26.0");
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.deepStrictEqual(commands, [
			["POST previews", { file: piyo, ...iPad }],
		]);
	});

	test("a choice says only what is new, so that it fits to one just before", async () => {
		const { page, commands, list, settle } = await openWith(hoge);
		page.choose(/File/, "PiyoView.swift", "Piyo");
		page.choose(/Device/, "iPhone 17", "iOS 9.3");
		await settle();
		assert.deepStrictEqual(commands, [
			["PATCH previews/1", { file: piyo }],
			["PATCH previews/1", { deviceType: "iPhone-17", runtime: "iOS-9.3" }],
		]);
		list({ ...hoge, file: piyo });
		assert.strictEqual(page.chosen(/File/), "PiyoView.swift");
	});

	test("goes straight to a preview of the file", async () => {
		const several = {
			...hoge,
			previewCount: 3,
			previewTitles: ["Light", "Dark", ""],
		};
		const { page, list, commands, settle } = await openWith(several);
		const menu = page.menu(/Preview/);
		const options = [...menu.options];
		page.choose(/Preview/, "Untitled 3");
		list({ ...several, phase: "compiling_thunk" }); // about something else
		assert.strictEqual(page.chosen(/Preview/), "Untitled 3/3");
		await settle();
		assert.deepStrictEqual(commands, [
			["PATCH previews/1", { file: hoge.file, previewIndex: 2 }],
		]);
		list({ ...several, previewIndex: 2 });
		assert.strictEqual(page.chosen(/Preview/), "Untitled 3/3");
		// Others would close the menu while it is open.
		assert.deepStrictEqual([...menu.options], options);
	});

	test("news about the preview do not undo a choice", async () => {
		const { page, list } = await openWith(hoge);
		page.choose(/File/, "PiyoView.swift", "Piyo");
		list({ ...hoge, phase: "building" });
		assert.strictEqual(page.chosen(/File/), "PiyoView.swift");
		list({ ...hoge, deviceName: "iPad", ...iPad });
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");
	});

	test("shows the preview that its address names, or the oldest one", async () => {
		const other = { ...hoge, id: "2", file: piyo };
		const { page, list, frame } = await openWith(hoge);
		list(hoge, other);
		frame("BBBB", "2");
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");

		const named = await open({ address: "?preview=2" });
		assert.strictEqual(named.requests[0], "events?frames=2");
		named.list(hoge, other);
		named.frame("AAAA", "1"); // is not on this page
		assert.strictEqual(named.page.chosen(/File/), "PiyoView.swift");
		// Nobody can add something to the request with a link to the page.
		const strange = await open({ address: "?preview=2%26owner%3Dtrue" });
		assert.strictEqual(strange.requests[0], "events?frames=2%26owner%3Dtrue");
		assert.ok(!named.page.isLive);
		named.list(hoge);
		assert.ok(named.page.isEmpty, "clicks would be for the wrong app");
		await named.settle();
		assert.deepStrictEqual(named.navigations, []);
		named.page.choose(/File/, "HogeView.swift");
		await named.settle();
		assert.strictEqual(named.commands[0][0], "POST previews");
		assert.strictEqual(named.navigations.length, 1, "to the new preview");

		list(other);
		assert.strictEqual(page.chosen(/File/), "PiyoView.swift");
		assert.ok(page.isLive, "its picture came before");
	});

	test("does not show the old picture of a preview that starts again", async () => {
		const other = { ...hoge, id: "2", file: piyo };
		const { page, list, frame } = await openWith(hoge);
		list(hoge, other);
		frame("AAAA", "2");
		const starting = { ...other, deviceUdid: "", phase: "running" };
		list(hoge, starting);
		list(starting); // the first one was closed
		assert.ok(!page.isLive);
	});

	test("touches and buttons reach axe in order", async () => {
		const { page, commands, settle } = await openWith(hoge);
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
		const { page, answers, settle } = await openWith(hoge);
		const error = "/app/Piyo/PiyoView.swift is no Swift file";
		answers.commands = { status: 400, body: { error } };
		page.choose(/File/, "PiyoView.swift", "Piyo");
		await settle();
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");
		assert.strictEqual(page.notice, error);

		delete answers.commands;
		page.touch();
		await settle();
		assert.strictEqual(page.notice, "");

		answers.commands = { status: 0, body: "" };
		page.choose(/Device/, "iPad");
		await settle();
		assert.strictEqual(page.chosen(/Device/), "iPhone 17 iOS 26.0");
		assert.match(page.notice, /does not answer/);
	});

	test("a touch can come too late", async () => {
		const { page, answers, settle } = await openWith(hoge);
		const error = "the preview has stopped";
		answers.commands = { status: 409, body: { error } };
		page.touch();
		await settle();
		assert.strictEqual(page.notice, "", "the page shows that anyway");
		page.click(".btn-next");
		await settle();
		assert.strictEqual(page.notice, error);
	});

	test("says when axe is gone, and goes on when it is back", async () => {
		const { page, list, frame, disconnect, settle, answers } =
			await openWith(hoge);
		frame();
		disconnect();
		assert.match(page.notice, /does not answer/);
		page.touch();
		await settle();
		assert.match(page.notice, /does not answer/, "the picture is still old");
		assert.ok(page.isLive);
		answers.commands = { status: 0, body: "" };
		page.touch();
		await settle();
		list(hoge);
		assert.strictEqual(page.notice, "");

		const error = "the preview has stopped";
		answers.commands = { status: 409, body: { error } };
		page.click(".btn-next");
		await settle();
		list(hoge);
		assert.strictEqual(page.notice, error, "axe has answered that");
		assert.ok(page.isLive);
	});

	test("tells files with the same name apart", async () => {
		const other = {
			path: "/app/Fuga/PiyoView.swift",
			name: "Fuga/PiyoView.swift",
		};
		const { page, list, settle } = await open({
			answers: { files: { body: { files: [...files, other] } } },
		});
		list(hoge);
		await settle();
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");
		page.choose(/File/, "PiyoView.swift", "Fuga");
		assert.strictEqual(page.chosen(/File/), "PiyoView.swift Fuga");
		assert.match(page.menu(/File/).title, /: Fuga\/PiyoView.swift$/);
		assert.match(page.menu(/Device/).title, /: iPhone 17, iOS 26.0$/);
	});

	test("new files appear when the user comes back", async () => {
		const { page, answers, requests, settle } = await openWith(hoge);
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
		assert.strictEqual(page.chosen(/File/), "HogeView.swift");
		assert.strictEqual(requests.filter((r) => r === "devices").length, 1);
	});

	test("asks for the devices again if that failed", async () => {
		const { page, answers, list, settle, problems } = await open({
			answers: {
				devices: { status: 500, body: { error: "simctl is not there" } },
				files: { body: { files: [] } },
			},
		});
		list();
		await settle();
		assert.match(String(problems), /simctl is not there/);
		assert.strictEqual(page.chosen(/Device/), "");
		assert.strictEqual(page.chosen(/File/), "No file with #Preview found");

		answers.devices = { body: { devices, default: shownDevice } };
		page.window.dispatchEvent(new page.window.Event("focus"));
		await settle();
		assert.strictEqual(page.chosen(/Device/), "iPhone 17 iOS 26.0");
	});

	// For example because the simulator in .axerc is gone.
	test("lets the user choose a device if axe cannot", async () => {
		const stopped = { ...starting, phase: "stopped", deviceType: "" };
		for (const preview of [undefined, { ...stopped, runtime: "" }]) {
			const { page, list, settle, commands } = await open({
				answers: { devices: { body: { devices } } },
			});
			if (preview) list(preview);
			else list();
			await settle();
			assert.strictEqual(page.chosen(/Device/), "Choose a device");
			page.choose(/Device/, "iPad");
			await settle();
			assert.strictEqual(page.chosen(/Device/), "iPad iOS 26.0");
			const change = { deviceType: "iPad", runtime: "iOS-26.0" };
			assert.deepStrictEqual(
				commands,
				preview ? [["PATCH previews/1", change]] : [],
			);
		}
	});
});

suite("the page in a frame of VS Code", () => {
	test("stays when the user drops a file", async () => {
		const { page } = await openWith(hoge);
		for (const type of ["dragover", "drop"]) {
			const event = new page.window.Event(type, { cancelable: true });
			page.document.dispatchEvent(event);
			assert.ok(event.defaultPrevented, type);
		}
	});

	test("passes on the keys, so that shortcuts work", async () => {
		const posted: unknown[][] = [];
		const parent = {
			postMessage: (...message: unknown[]) => posted.push(message),
		};
		const { page, inputs, settle } = await openWith(hoge, { parent });
		const names = { key: "P", code: "KeyP", keyCode: 80 };
		const init = { ...names, metaKey: true, shiftKey: true };
		page.press("P", init);
		page.press("z"); // as after Cmd-K
		await settle();
		assert.strictEqual(posted.length, 2);
		const [message, origin] = posted[0];
		const more = { type: "keydown", isPaste: false, repeat: false };
		const others = { ...more, ctrlKey: false, altKey: false };
		assert.deepStrictEqual({ ...(message as object) }, { ...init, ...others });
		assert.strictEqual(origin, "*");
		assert.deepStrictEqual(inputs(), [["1", { text: { value: "z" } }]]);

		const { KeyboardEvent } = page.window;
		page.window.dispatchEvent(new KeyboardEvent("keyup", { key: "Shift" }));
		const { type: last, key } = posted[2][0] as KeyboardEvent;
		assert.deepStrictEqual([last, key], ["keyup", "Shift"]);
	});

	test("knows the shortcuts of the computer", async () => {
		const meta = { metaKey: true };
		const ctrl = { ctrlKey: true };
		for (const [platform, right, wrong] of [
			["MacIntel", meta, ctrl],
			["Win32", ctrl, meta],
		] as const) {
			const posted: { isPaste: boolean }[] = [];
			const parent = {
				postMessage: (message: { isPaste: boolean }) => posted.push(message),
			};
			const { page } = await openWith(hoge, { parent, platform });
			const executed: string[] = [];
			page.document.execCommand = (command) => executed.push(command) > 0;
			for (const key of ["a", "c", "v"]) {
				page.press(key, wrong);
				page.press(key, { ...right, ...wrong });
				page.press(key, { ...right, shiftKey: true });
				page.press(key, { ...right, altKey: true });
			}
			assert.deepStrictEqual(executed, []);
			assert.ok(!posted.some(({ isPaste }) => isPaste));
			for (const key of ["a", "C", "V"]) page.press(key, right); // Caps Lock
			assert.deepStrictEqual(executed, ["selectAll", "copy"]);
			assert.ok(posted.at(-1)?.isPaste);
		}
	});

	test("gets what the user pastes from VS Code", async () => {
		const parent = { postMessage() {} };
		const { page, inputs, settle } = await openWith(hoge, { parent });
		const { window, document } = page;
		const receive = (source: unknown, data: string) => {
			const event = new window.MessageEvent("message", { data });
			Object.defineProperty(event, "source", { value: source });
			window.dispatchEvent(event);
		};
		receive(window, "from elsewhere");
		receive(parent, "日本\r\na\rb");
		page.find("#device").focus();
		receive(parent, "not for a menu");
		await settle();
		const pasted = { text: { value: "日本\na\nb" } };
		assert.deepStrictEqual(inputs(), [["1", pasted]]);

		page.touch(); // which gives the focus back
		page.compose("compositionstart");
		page.insert("漢字", true);
		receive(parent, "b");
		page.compose("compositionend");
		await settle();
		const texts = inputs().flatMap(([, input]) =>
			"text" in (input as object) ? [input as { text: { value: string } }] : [],
		);
		assert.deepStrictEqual(
			texts.map(({ text }) => text.value),
			[pasted.text.value, "b", "漢字"],
		);

		const native = new window.Event("paste", {
			bubbles: true,
			cancelable: true,
		});
		document.body.dispatchEvent(native);
		assert.ok(native.defaultPrevented);
	});

	test("selects and copies for VS Code", async () => {
		const parent = { postMessage() {} };
		const { page } = await openWith(
			{ ...hoge, phase: "build_failed", diagnostic: "error: typo" },
			{ parent },
		);
		const copied: string[] = [];
		page.document.execCommand = (command) => {
			copied.push(`${command} ${page.window.getSelection()}`);
			return true;
		};
		page.press("c", { metaKey: true });
		page.window.getSelection()?.selectAllChildren(page.find(".diagnostic"));
		page.press("c", { metaKey: true });
		page.press("a", { metaKey: true });
		page.press("c");
		assert.deepStrictEqual(copied, [
			"copy ",
			"copy error: typo",
			"selectAll error: typo",
		]);
	});

	test("has the colors of VS Code, and those of the system without it", async () => {
		const isDark = ({ document }: Page) =>
			document.documentElement.classList.contains("dark");
		const { page, systemColors } = await open({ address: "?preview=1#dark" });
		assert.ok(isDark(page));
		page.window.location.hash = "#light";
		page.window.dispatchEvent(new page.window.Event("hashchange"));
		assert.ok(!isDark(page));
		systemColors.matches = true;
		systemColors.dispatchEvent(new Event("change"));
		assert.ok(!isDark(page));

		const browser = await open();
		assert.ok(!isDark(browser.page));
		browser.systemColors.matches = true;
		browser.systemColors.dispatchEvent(new Event("change"));
		assert.ok(isDark(browser.page));
	});
});
