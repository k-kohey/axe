// The page of axe preview serve. It shows one preview, and passes on to axe what the user does. openapi.json
// describes the events and requests.

const find = (selector) => document.querySelector(selector);
const device = find(".device");
const image = find(".preview-image");
const typing = find("#typing");
const fileMenu = find("#file");
const previewMenu = find("#preview");
const deviceMenu = find("#device");

/** The ID of the only preview that the page may show, if its address names one. Else it shows the oldest. */
const named = new URLSearchParams(location.search).get("preview");

/** The preview of the page, as axe reports it. Without one, the user chooses a file first. */
let shown;

// --- Colors ---

const systemColors = window.matchMedia("(prefers-color-scheme: dark)");

/** VS Code asks for its own colors with #light or #dark, because in a frame the page gets those of the system. */
function showColors() {
	const isDark = location.hash
		? location.hash === "#dark"
		: systemColors.matches;
	document.documentElement.classList.toggle("dark", isDark);
}
systemColors.addEventListener("change", showColors);
window.addEventListener("hashchange", showColors);

// --- The preview ---

/** The phases before axe opens the app. Until then the simulator may show its home screen. */
const progressLabels = {
	preparing: "Preparing…",
	booting: "Starting the simulator…",
	reusing_build: "Using the last build…",
	compiling_thunk: "Updating the preview…",
	building: "Building…",
	installing: "Installing…",
};

/** Shows what goes on, over the picture that it will replace. */
function showProgress(label) {
	find(".problem").hidden = true;
	find(".stage").hidden = false;
	find(".progress-text").textContent = label;
	document.body.classList.add("busy");
}

/** Shows what is wrong. The details come from a compiler, say, and the picture stays if the app still runs. */
function showProblem(title, text, details, stillRuns) {
	document.body.classList.remove("busy");
	find(".stage").hidden = !stillRuns;
	find(".problem").hidden = false;
	find(".problem-title").textContent = title;
	find(".problem-text").textContent = text;
	const diagnostic = find(".diagnostic");
	diagnostic.hidden = !details;
	const lines = details.split(/(?<=\n)/).map((line) => {
		if (!/\berror:/.test(line)) return line;
		const error = document.createElement("b");
		error.textContent = line;
		return error;
	});
	diagnostic.replaceChildren(...lines);
	// The tools print much else before it.
	const firstError = diagnostic.querySelector("b");
	diagnostic.scrollTop = firstError ? firstError.offsetTop - 4 : 0;
}

function showPhase({ phase, message, diagnostic }) {
	if (phase === "stopped") {
		const text = [message, diagnostic].filter(Boolean).join("\n");
		const [title, ...details] = text.split("\n");
		if (details[0] === title) details.shift();
		showProblem(title, "Rebuild to try again.", details.join("\n"), false);
	} else if (phase === "build_failed") {
		// Nothing is in progress, and the app keeps running with what it could show last. Likewise below.
		const text =
			"This is the last preview that worked. Save a fix to update it.";
		showProblem("Build failed", text, diagnostic, true);
	} else if (diagnostic) {
		const isLong = diagnostic.includes("\n") || diagnostic.length > 200;
		const [text, details] = isLong ? ["", diagnostic] : [diagnostic, ""];
		showProblem("The preview has a problem", text, details, true);
	} else {
		// Of a phase that the page does not know, the next picture is as good as of "running".
		showProgress(progressLabels[phase] ?? "Opening the preview…");
	}
}

/** Gives the device the shape of its screen. Larger than the picture, it would be blurred. */
function setScreen(width, height) {
	device.style.setProperty("--ratio", width / height);
	device.style.setProperty("--sharp", `${height}px`);
	// The iPhones with a home button and the iPads have square or nearly square corners.
	const isSquare = Math.min(width, height) > Math.max(width, height) / 2;
	device.classList.toggle("square", isSquare);
}
image.addEventListener("load", () =>
	setScreen(image.naturalWidth, image.naturalHeight),
);

/** A guess until the first picture comes. */
function guessScreen(deviceName) {
	if (/^iPad/.test(deviceName)) setScreen(820, 1180);
	else if (/^iPhone (SE|8)/.test(deviceName)) setScreen(375, 667);
	else setScreen(630, 1368);
}

/** What the page shows of the preview. In shown, a new one can be that it does not show yet. */
let displayed = {};

/** Shows what axe reports about the preview (see Preview in preview.proto). */
function showPreview() {
	// Nothing of another preview may stay.
	const before = displayed.id === shown.id ? displayed : {};
	displayed = shown;
	const hasChanged = (...names) =>
		names.some((name) => shown[name] !== before[name]);
	// Without an app, axe refuses to go on to the next one. The menu works also then.
	find(".btn-next").hidden = shown.previewCount <= 1 || !shown.deviceUdid;
	if (hasChanged("deviceName")) {
		guessScreen(shown.deviceName);
		showSize();
	}
	if (hasChanged("id") || !shown.deviceUdid) {
		// The app does not run yet, or not anymore.
		image.hidden = true;
		image.removeAttribute("src");
	}
	// Something else may have changed. That must not hide the picture until the next one comes.
	if (hasChanged("phase", "message", "diagnostic")) showPhase(shown);

	const { inputError } = shown;
	const line = find("#input-error");
	line.querySelector("span").textContent =
		inputError && `Input does not reach the app: ${inputError}`;
	line.title = inputError; // the line can be too short for it
	line.hidden = !inputError;
	if (hasChanged("id") && frames.has(shown.id)) showFrame(frames.get(shown.id));
}

/** The last picture of each preview, because axe does not send a picture again when the page goes on to another one. */
const frames = new Map();

function showFrame(jpeg) {
	if (shown.phase in progressLabels) return;
	document.body.classList.remove("busy");
	// After an update the picture can be the same as before. Then there is nothing to decode.
	const src = `data:image/jpeg;base64,${jpeg}`;
	if (image.src !== src) image.src = src;
	image.hidden = false;
}

// --- The size of the device ---

// Limits for its height in px.
const minHeight = 120;
const maxHeight = 4000;

/** The heights that the user has chosen, by the name of the device. Others fill the room. */
const sizes = {};

// The port is another one each time, so the browser would not find what is in localStorage. A cookie is for all ports.
const cookie = "axe-sizes";

function loadSizes() {
	const [, text] = document.cookie.match(`(?:^|; )${cookie}=([^;]*)`) ?? [];
	try {
		const stored = JSON.parse(decodeURIComponent(text));
		for (const [name, height] of Object.entries(stored)) {
			if (height >= minHeight && height <= maxHeight) sizes[name] = height;
		}
	} catch {
		// There are none, or another server on this Mac uses the name.
	}
}

function saveSizes() {
	const text = encodeURIComponent(JSON.stringify(sizes));
	// biome-ignore lint/suspicious/noDocumentCookie: the Cookie Store API is missing in many browsers
	document.cookie = `${cookie}=${text}; path=/; max-age=31536000; samesite=strict`;
}

function showSize() {
	const height = sizes[shown.deviceName];
	if (height) device.style.setProperty("--chosen", `${height}px`);
	else device.style.removeProperty("--chosen");
}

/** Lets the user drag the edges and corners of the device, which stays in the middle and keeps its shape. */
function setUpResizing() {
	const frame = find(".frame");

	/** Where the mouse is from the middle of the device, as 1 for the edges, and only along the edge that it is on. */
	const grip = (e) => {
		const { left, top, width, height } = device.getBoundingClientRect();
		const x = (e.clientX - left - width / 2) / (width / 2);
		const y = (e.clientY - top - height / 2) / (height / 2);
		const corner = 24; // px
		const isBeside = (Math.abs(x) * width) / 2 > width / 2 - corner;
		const isAbove = (Math.abs(y) * height) / 2 > height / 2 - corner;
		return { x: isBeside ? x : 0, y: isAbove ? y : 0 };
	};
	const cursor = ({ x, y }) => {
		if (x && y) return x * y > 0 ? "nwse-resize" : "nesw-resize";
		return x ? "ew-resize" : y ? "ns-resize" : "";
	};

	let drag;
	frame.addEventListener("pointerdown", (e) => {
		const { x, y } = grip(e);
		if (e.button !== 0 || !(x || y)) return; // in the middle, which is free before the first picture
		e.preventDefault();
		frame.setPointerCapture(e.pointerId);
		const { left, top, width, height } = device.getBoundingClientRect();
		// From the middle to the grip, along which the mouse counts.
		const [dx, dy] = [(x * width) / 2, (y * height) / 2];
		drag = {
			middleX: left + width / 2,
			middleY: top + height / 2,
			dx,
			dy,
			height,
		};
	});
	frame.addEventListener("pointermove", (e) => {
		if (!drag) {
			frame.style.cursor = cursor(grip(e));
			return;
		}
		const { middleX, middleY, dx, dy, height } = drag;
		const along = (e.clientX - middleX) * dx + (e.clientY - middleY) * dy;
		const wanted = (height * along) / (dx * dx + dy * dy);
		// Beyond the room that there is, the size would change only after a long way back.
		const { clientWidth, clientHeight } = find(".stage");
		const ratio = device.style.getPropertyValue("--ratio");
		const room = Math.min(clientHeight, clientWidth / ratio, maxHeight);
		sizes[shown.deviceName] = Math.round(
			Math.max(minHeight, Math.min(room, wanted)),
		);
		showSize();
	});
	const stop = () => {
		if (drag) saveSizes();
		drag = undefined;
	};
	frame.addEventListener("pointerup", stop);
	frame.addEventListener("pointercancel", stop);
	frame.addEventListener("dblclick", () => {
		delete sizes[shown.deviceName];
		showSize();
		saveSizes();
	});
}

// --- Requests ---

// What is wrong with the connection stays on the page until axe answers there again.
const failures = { connection: "", command: "" };
function showFailure(kind, text) {
	failures[kind] = text;
	const line = find("#axe");
	line.querySelector("span").textContent =
		failures.connection || failures.command;
	line.hidden = !(failures.connection || failures.command);
}
const noAnswer = "axe does not answer. Is axe preview serve still running?";

// One request at a time keeps the order of touches. What comes in the meantime goes together.
const waiting = [];
let isSending = false;

/** Asks axe for an action, a change or input. */
async function send(request) {
	const last = waiting.at(-1);
	if (request.inputs && last?.inputs && last.id === request.id) {
		last.inputs.push(...request.inputs);
		return;
	}
	waiting.push(request);
	if (isSending) return;
	isSending = true;
	try {
		while (waiting.length > 0)
			showFailure("command", await ask(waiting.shift()));
	} catch (err) {
		waiting.length = 0;
		console.error(err);
		showFailure("command", noAnswer);
		showInMenus();
	} finally {
		isSending = false;
	}
}

/** Sends a request, and returns why axe refuses it, if it does. */
async function ask({ id, action, inputs, change }) {
	// The first choice of a file creates the preview that further ones are about.
	const path = change
		? shown
			? `previews/${shown.id}`
			: "previews"
		: `previews/${id}/${action}`;
	const response = await fetch(path, {
		method: change && shown ? "PATCH" : "POST",
		body: JSON.stringify(change ?? { inputs }),
	});
	const answer = response.status === 204 ? undefined : await response.json();
	if (response.ok) {
		if (change && !shown) {
			if (named)
				location.search = `?preview=${answer.id}`; // the one of the address is gone
			else shown = answer; // before the event, with which the page shows it
		}
		return "";
	}
	// A touch can arrive when the preview has just stopped, which the page shows anyway.
	if (inputs && response.status === 409) return "";
	showInMenus();
	return answer.error;
}

const sendInput = (id, input) => send({ id, action: "input", inputs: [input] });

// --- Menus ---

/** The device for previews whose request names none, and the one that the user has chosen instead. */
let defaultDevice;
let chosenDevice;

const baseName = (path) => path.split("/").pop();
const deviceKey = ({ deviceType, runtime }) =>
	JSON.stringify([deviceType, runtime]);

/** Shows the chosen file or device on the button, with its group if the name alone does not tell which one it is. */
function showChoice(menu) {
	const text = menu.selectedOptions[0]?.text ?? "";
	const group = menu.selectedOptions[0]?.closest("optgroup")?.label ?? "";
	const isDevice = menu === deviceMenu; // in the group of its iOS version
	const same = [...menu.options].filter((option) => option.text === text);
	const button = menu.parentElement;
	button.querySelector(".choice").textContent = text;
	button.querySelector(".detail").textContent =
		isDevice || same.length > 1 ? group : "";
	// In full, also for a screen reader and when the button has too little room.
	const title = isDevice ? "Device to show the preview on" : "File to preview";
	const choice = isDevice ? [text, group] : [group, text];
	menu.title = `${title}: ${choice.filter(Boolean).join(isDevice ? ", " : "/")}`;
}

/** Shows the title of the chosen preview, and which one of how many it is. */
function showPreviewChoice() {
	const { selectedIndex: index, options } = previewMenu;
	const position = index + 1;
	const count = options.length;
	// The number that the menu adds would only repeat the position.
	const text = index < 0 ? "" : shown.previewTitles[index] || "Untitled";
	const button = previewMenu.parentElement;
	button.querySelector(".choice").textContent = text;
	button.querySelector(".detail").textContent = `${position}/${count}`;
	previewMenu.title = `Preview to show: ${text}, ${position} of ${count}`;
}

/** Lists the previews of the file, and shows which one is chosen. */
function showPreviewsOfFile() {
	const titles = shown?.previewTitles ?? [];
	previewMenu.parentElement.hidden = titles.length <= 1;
	const labels = titles.map((title, i) => title || `Untitled ${i + 1}`);
	const listed = [...previewMenu.options].map((option) => option.text);
	// Replacing them would close an open menu.
	if (JSON.stringify(labels) !== JSON.stringify(listed)) {
		previewMenu.replaceChildren(...labels.map((l, i) => new Option(l, i)));
	}
	previewMenu.value = String(shown?.previewIndex ?? 0);
	showPreviewChoice();
}

const choices = () =>
	JSON.stringify([
		shown?.id,
		shown?.file,
		shown?.deviceType,
		shown?.runtime,
		shown?.previewIndex,
		shown?.previewTitles,
	]);
let choicesInMenus;

/** Shows what is chosen, which also undoes a choice that axe did not accept. */
function showInMenus() {
	choicesInMenus = choices();
	const chosen = shown?.deviceType ? shown : (chosenDevice ?? defaultDevice);
	select(fileMenu, shown?.file ?? "", baseName(shown?.file ?? ""));
	showPreviewsOfFile();
	// Without a choice of axe, there is a hint in the menu, or nothing yet.
	if (chosen) select(deviceMenu, deviceKey(chosen), chosen.deviceName ?? "");
	else {
		deviceMenu.value = "";
		showChoice(deviceMenu);
	}
}

function select(menu, value, label) {
	// The menu may not be loaded yet, or the file may have lost its last #Preview.
	if (![...menu.options].some((option) => option.value === value)) {
		menu.add(new Option(label, value));
	}
	menu.value = value;
	showChoice(menu);
}

const loaded = new Map();
async function load(path, menu, toItems) {
	try {
		const response = await fetch(path);
		const text = await response.text();
		const answer = JSON.parse(text);
		if (!response.ok) throw new Error(answer.error);
		if (text === loaded.get(path)) return; // replacing it would close an open menu
		menu.replaceChildren(...toItems(answer));
		loaded.set(path, text);
		if (choicesInMenus) showInMenus(); // else axe has not told yet whether there is a preview
	} catch (err) {
		console.error(`axe: cannot load the ${path}:`, err); // the menu keeps what it shows
	}
}

function loadMenus() {
	load("files", fileMenu, ({ files }) => {
		const hint = files.length ? "Choose a file" : "No file with #Preview found";
		fileMenu.disabled = files.length === 0;
		const entries = files.map(({ path, name }) => [
			name.split("/").slice(0, -1).join("/"),
			new Option(baseName(name), path),
		]);
		return [toHint(hint), ...toGroups(entries)];
	});
	// Asking simctl takes a while, and it hardly ever knows another device.
	if (!loaded.has("devices")) load("devices", deviceMenu, toDeviceGroups);
}

/** Returns what a menu shows until the user chooses something. */
function toHint(text) {
	const option = new Option(text, "");
	option.disabled = true;
	return option;
}

/** Lists the devices under each runtime, from the latest one on. */
function toDeviceGroups({ devices, default: preferred }) {
	defaultDevice = preferred;
	const entries = devices.flatMap(({ identifier, name, runtimes }) =>
		runtimes.map((runtime) => {
			const key = { deviceType: identifier, runtime: runtime.identifier };
			return [runtime.name, new Option(name, deviceKey(key))];
		}),
	);
	const groups = toGroups(entries).sort((a, b) =>
		b.label.localeCompare(a.label, "en", { numeric: true }),
	);
	// The simulator that the user prefers can be gone.
	return preferred ? groups : [toHint("Choose a device"), ...groups];
}

/** Puts options with the same label in front of them under one heading. */
function toGroups(entries) {
	const groups = new Map();
	for (const [label, option] of entries) {
		if (!groups.has(label)) {
			const group = document.createElement("optgroup");
			group.label = label;
			groups.set(label, group);
		}
		groups.get(label).append(option);
	}
	return [...groups.values()];
}

fileMenu.addEventListener("change", () => {
	showChoice(fileMenu);
	// Without a device, axe takes the simulator that the user prefers, not just any one of its kind.
	send({ change: { file: fileMenu.value, ...(!shown && chosenDevice) } });
	typeIntoApp();
});
previewMenu.addEventListener("change", () => {
	showPreviewChoice();
	// With the file, because another client can have gone on to another one in the meantime.
	const previewIndex = Number(previewMenu.value);
	send({ change: { file: shown.file, previewIndex } });
	typeIntoApp();
});
deviceMenu.addEventListener("change", () => {
	showChoice(deviceMenu);
	const [deviceType, runtime] = JSON.parse(deviceMenu.value);
	const chosen = { deviceType, runtime };
	if (shown) {
		send({ change: chosen });
	} else {
		const isDefault =
			defaultDevice && deviceKey(chosen) === deviceKey(defaultDevice);
		chosenDevice = isDefault ? undefined : chosen; // for the file to come
	}
	typeIntoApp();
});

// --- Touches, buttons and keys ---

// More moves than a screen with 60 Hz shows are only load for the simulator.
const minMoveInterval = 10; // ms, less than a frame, whose length varies a little

/** Where the mouse is on the picture, from 0 to 1. */
function position({ clientX, clientY }) {
	const { left, top, width, height } = image.getBoundingClientRect();
	return { x: (clientX - left) / width, y: (clientY - top) / height };
}

let finger; // while it is on the screen
image.addEventListener("mousedown", (e) => {
	e.preventDefault();
	typeIntoApp();
	finger = { id: shown.id, movedAt: -Infinity };
	sendInput(finger.id, { touchDown: position(e) });
});
image.addEventListener("mousemove", (e) => {
	if (!finger) return;
	if (e.timeStamp - finger.movedAt < minMoveInterval) {
		finger.skipped = position(e);
		return;
	}
	finger.movedAt = e.timeStamp;
	finger.skipped = undefined;
	// At once, not in the next animation frame: a hidden page, which an agent can still use, has about one per second,
	// so the finger would be up before it moves.
	sendInput(finger.id, { touchMove: position(e) });
});
function liftFinger(touchUp) {
	if (!finger) return;
	const { id, skipped } = finger;
	// A script can send all moves at once. The finger still has to get to where the last one was.
	if (skipped) sendInput(id, { touchMove: skipped });
	sendInput(id, { touchUp });
	finger = undefined;
}
image.addEventListener("mouseup", (e) => liftFinger(position(e)));
image.addEventListener("mouseleave", (e) => {
	const clamp = (n) => Math.max(0, Math.min(1, n));
	const { x, y } = position(e);
	liftFinger({ x: clamp(x), y: clamp(y) });
});

for (const action of ["next", "rebuild"]) {
	for (const button of document.querySelectorAll(`.btn-${action}`)) {
		button.addEventListener("click", () => send({ id: shown.id, action }));
	}
}

function typeIntoApp() {
	typing.focus({ preventScroll: true });
}

/** Whether keys are for the app. Buttons and menus have keys of their own. */
const isTyping = () => [typing, document.body].includes(document.activeElement);

/** The preview for what an input method composes at the moment: the one where that has begun. */
let composingId;

function sendText(value) {
	if (!value || !shown || (composingId && composingId !== shown.id)) return;
	sendInput(shown.id, { text: { value } });
}

// Browsers differ in whether the last input event comes before or after compositionend. Whatever comes first sends the
// text, and the other one finds nothing.
function sendTyped() {
	const { value } = typing;
	typing.value = "";
	sendText(value);
}
typing.addEventListener("input", (e) => {
	if (!e.isComposing) sendTyped();
});
typing.addEventListener("compositionstart", () => {
	typing.classList.add("composing");
	composingId = shown?.id;
});
typing.addEventListener("compositionend", () => {
	typing.classList.remove("composing");
	sendTyped();
	composingId = undefined;
});

document.addEventListener("keydown", (e) => {
	// 229: the key is for the input method. Safari sends it after compositionend, not composing anymore.
	if (e.isComposing || e.keyCode === 229 || e.metaKey || e.ctrlKey) return;
	if (!isTyping()) return;
	const value = { Enter: "\n", Backspace: "\b" }[e.key];
	if (value) {
		e.preventDefault();
		sendText(value);
	} else if (e.key.length === 1) {
		typeIntoApp();
	}
});
document.addEventListener("click", (e) => {
	// Who works with the keyboard (0 clicks) stays on the button.
	if (e.detail > 0 && e.target.closest("button")) typeIntoApp();
});

// In VS Code, whose shortcuts would not work while the focus is here. Also plain keys, which can be the second part of a
// shortcut. No other program can be the parent (see frame-ancestors in http.go), so the keys go to any origin.
if (window.parent !== window) {
	const isMac = /^Mac/.test(navigator.platform);
	const passOn = (e, isPaste = false) => {
		const { type, key, code, keyCode, repeat } = e;
		const { metaKey, ctrlKey, altKey, shiftKey } = e;
		const modifiers = { metaKey, ctrlKey, altKey, shiftKey };
		const message = { type, key, code, keyCode, repeat, ...modifiers, isPaste };
		window.parent.postMessage(message, "*");
	};
	window.addEventListener("keydown", (e) => {
		const isShortcut =
			e.metaKey === isMac && e.ctrlKey === !isMac && !e.altKey && !e.shiftKey;
		const letter = isShortcut ? e.key.toLowerCase() : "";
		// VS Code would do these only around the page.
		if (letter === "a") document.execCommand("selectAll");
		if (letter === "c") document.execCommand("copy");
		passOn(e, letter === "v");
	});
	window.addEventListener("keyup", (e) => passOn(e)); // for shortcuts like Shift Shift
	// Nor can one rely on VS Code to paste here. After Cmd-V, the extension sends the text from the clipboard instead. At times
	// VS Code pastes, too, and the text must not come twice.
	window.addEventListener("paste", (e) => e.preventDefault());
	window.addEventListener("message", ({ source, data }) => {
		if (source !== window.parent || !isTyping()) return;
		sendText(data.replace(/\r\n?/g, "\n")); // as in a field
	});
}

// The browser would open a file that the user drops, in place of the page.
for (const type of ["dragover", "drop"]) {
	document.addEventListener(type, (e) => e.preventDefault());
}

// --- Events ---

function showPreviews(previews) {
	// Not another one in place of that of the address. Clicks would get to the wrong app.
	shown = named ? previews.find(({ id }) => id === named) : previews[0];
	for (const id of frames.keys()) {
		// A preview without a simulator starts again, and the next picture is the first one that is right.
		if (!previews.some((p) => p.id === id && p.deviceUdid)) frames.delete(id);
	}
	if (shown) showPreview();
	document.body.classList.toggle("empty", !shown);
	document.body.classList.add("ready");
	showFailure("connection", "");
	if (failures.command === noAnswer) showFailure("command", ""); // no other command may follow
	// Most events are about something else. They must not touch a menu that is open, or undo a choice that is on its way to
	// axe.
	if (choices() !== choicesInMenus) showInMenus();
}

function connect() {
	const query = named ? `?${new URLSearchParams({ frames: named })}` : "";
	const events = new EventSource(`events${query}`);
	events.addEventListener("previews", (e) =>
		showPreviews(JSON.parse(e.data).previews),
	);
	events.addEventListener("frame", (e) => {
		const { id, jpeg } = JSON.parse(e.data);
		frames.set(id, jpeg);
		if (id === shown?.id) showFrame(jpeg);
	});
	// The browser keeps trying to connect. After that, axe sends everything again.
	events.onerror = () => showFailure("connection", noAnswer);
}

showColors();
setUpResizing();
loadSizes();
connect(); // before the menus, for which the preview must not wait
loadMenus();
window.addEventListener("focus", loadMenus);
