// Stands in for VS Code, for which simulator.html was written. It passes the events of axe on to the
// page, and sends what the user does to axe. Both are described in openapi.json.
(() => {
	/** The preview that the page shows, as axe reports it. Without one, the user chooses a file first. */
	let shown;
	/** The last picture of each preview. The page drops those of the others, and axe does not send a picture again. */
	const frames = new Map();
	/** The device for previews whose request names none, and the one that the user has chosen instead. */
	let defaultDevice;
	let chosenDevice;
	const fileMenu = createMenu();
	const deviceMenu = createMenu();
	let notice;

	/** A menu of the system, which shows what is chosen like a button of the page. */
	function createMenu() {
		const menu = document.createElement("select");
		const button = document.createElement("span");
		button.className = "menu";
		button.innerHTML = `
			<span class="choice" aria-hidden="true"></span><span class="detail" aria-hidden="true"></span>
			<svg viewBox="0 0 16 16"><path d="m5.25 6 2.75-2.75L10.75 6M5.25 10 8 12.75 10.75 10"/></svg>`;
		button.append(menu);
		return menu;
	}

	/** Shows the choice on the button, with its group if the name alone does not tell which one it is. */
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
		const title = isDevice
			? "Device to show the preview on"
			: "File to preview";
		const choice = isDevice ? [text, group] : [group, text];
		menu.title = `${title}: ${choice.filter(Boolean).join(isDevice ? ", " : "/")}`;
	}

	const tellPage = (message) =>
		window.dispatchEvent(new MessageEvent("message", { data: message }));

	// What is wrong with the connection stays on the page until axe answers there again.
	const problems = { connection: "", command: "" };
	function showProblem(kind, text) {
		problems[kind] = text;
		const problem = problems.connection || problems.command;
		notice.lastElementChild.textContent = problem;
		notice.hidden = !problem;
	}
	const noAnswer = "axe does not answer. Is axe preview serve still running?";

	// One request at a time keeps the order of touches. What comes in the meantime goes together.
	const waiting = [];
	let isSending = false;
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
				showProblem("command", await ask(waiting.shift()));
		} catch (err) {
			waiting.length = 0;
			console.error(err);
			showProblem("command", noAnswer);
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
			if (change) shown ??= answer; // before the event, with which the page shows it
			return "";
		}
		// A touch can arrive when the preview has just stopped, which the page shows anyway.
		if (inputs && response.status === 409) return "";
		showInMenus();
		return answer.error;
	}

	// The port is another one each time, so the browser would not find what is in localStorage. A cookie is for all
	// ports.
	const cookie = "axe-sizes";
	function loadSizes() {
		const [, text] = document.cookie.match(`(?:^|; )${cookie}=([^;]*)`) ?? [];
		try {
			tellPage({ type: "sizes", sizes: JSON.parse(decodeURIComponent(text)) });
		} catch {
			// There are none, or another server on this Mac uses the name.
		}
	}
	function saveSizes(sizes) {
		const text = encodeURIComponent(JSON.stringify(sizes));
		// biome-ignore lint/suspicious/noDocumentCookie: the Cookie Store API is missing in many browsers
		document.cookie = `${cookie}=${text}; path=/; max-age=31536000; samesite=strict`;
	}

	window.acquireVsCodeApi = () => ({
		postMessage({ type, id, x, y, value, sizes }) {
			switch (type) {
				case "touchDown":
				case "touchMove":
				case "touchUp":
					send({ id, action: "input", inputs: [{ [type]: { x, y } }] });
					break;
				case "text":
					send({ id, action: "input", inputs: [{ text: { value } }] });
					break;
				case "next":
				case "rebuild":
					send({ id, action: type });
					break;
				case "sizes":
					saveSizes(sizes);
					break;
			}
		},
	});

	const baseName = (path) => path.split("/").pop();
	const deviceKey = ({ deviceType, runtime }) =>
		JSON.stringify([deviceType, runtime]);

	/** Shows one preview: that of the address, or the oldest one. */
	function showPreviews(previews) {
		const wanted = new URLSearchParams(location.search).get("preview");
		const before = shown?.id;
		shown = previews.find(({ id }) => id === wanted) ?? previews[0];
		tellPage({ type: "previews", previews: shown ? [shown] : [] });
		for (const id of frames.keys()) {
			// A preview without a simulator starts again, and the next picture is the first one that is right.
			if (!previews.some((p) => p.id === id && p.deviceUdid)) frames.delete(id);
		}
		if (shown?.id !== before && frames.has(shown?.id)) {
			tellPage(frames.get(shown.id));
		}
		showProblem("connection", "");
		if (problems.command === noAnswer) showProblem("command", ""); // no other command may follow
		// Most events are about something else. They must not touch a menu that is open, or undo a choice that is on
		// its way to axe.
		if (choices() !== choicesInMenus) showInMenus();
	}

	const choices = () =>
		JSON.stringify([shown?.id, shown?.file, shown?.deviceType, shown?.runtime]);
	let choicesInMenus;

	/** Shows what is chosen, which also undoes a choice that axe did not accept. */
	function showInMenus() {
		choicesInMenus = choices();
		const device = shown?.deviceType ? shown : (chosenDevice ?? defaultDevice);
		select(fileMenu, shown?.file ?? "", baseName(shown?.file ?? ""));
		if (device) select(deviceMenu, deviceKey(device), device.deviceName ?? "");
		else showChoice(deviceMenu); // nothing yet
		document.body.classList.toggle("empty", !shown);
		document.body.classList.add("ready");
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
			const hint = files.length
				? "Choose a file"
				: "No file with #Preview found";
			fileMenu.disabled = files.length === 0;
			const first = new Option(hint, "");
			first.disabled = true;
			const entries = files.map(({ path, name }) => [
				name.split("/").slice(0, -1).join("/"),
				new Option(baseName(name), path),
			]);
			return [first, ...toGroups(entries)];
		});
		// Asking simctl takes a while, and it hardly ever knows another device.
		if (!loaded.has("devices")) load("devices", deviceMenu, toDeviceGroups);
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
		return toGroups(entries).sort((a, b) =>
			b.label.localeCompare(a.label, "en", { numeric: true }),
		);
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

	function connect() {
		const events = new EventSource("events");
		events.addEventListener("previews", (e) =>
			showPreviews(JSON.parse(e.data).previews),
		);
		events.addEventListener("frame", (e) => {
			const frame = { type: "frame", ...JSON.parse(e.data) };
			frames.set(frame.id, frame);
			tellPage(frame);
		});
		// The browser keeps trying to connect. After that, axe sends everything again.
		events.onerror = () => showProblem("connection", noAnswer);
	}

	document.addEventListener("DOMContentLoaded", () => {
		const style = document.createElement("style");
		// The menus lie over the bar of the card, whose names they replace.
		style.textContent = `
			body { display: flex; flex-direction: column; }
			.names, .btn-device, .btn-remove { display: none; }
			.grid { order: 1; flex: 1 1 0; min-height: 0; margin-top: calc(var(--bar) * -1); }
			#axe { order: 2; }

			.menus {
				z-index: 1; align-self: flex-start;
				max-width: calc(100% - 76px); height: var(--bar); padding-left: 8px;
				display: flex; align-items: center; gap: 2px;
				visibility: hidden;
			}
			.ready .menus { visibility: visible; }
			.menus h1, .menus p { display: none; }
			.menu {
				position: relative; min-width: 0; height: 28px; padding: 0 4px 0 8px;
				display: flex; align-items: center; gap: 6px;
				border-radius: 7px; white-space: nowrap;
			}
			.menu:hover { background: var(--fill); }
			.menu:active { background: var(--fill-pressed); }
			.menu:has(.choice:empty) { visibility: hidden; } /* not known yet */
			.menu:has(:focus-visible) { outline: 2px solid var(--focus); }
			.menu span { overflow: hidden; text-overflow: ellipsis; }
			.menu svg { color: var(--secondary); }
			.choice { font-weight: 500; }
			.detail { color: var(--secondary); }
			@media (max-width: 460px) { .ready:not(.empty) .detail { display: none; } }
			.detail:empty { display: none; }
			.menu select { position: absolute; inset: 0; width: 100%; height: 100%; margin: 0; opacity: 0; font: inherit; }

			.empty .grid { display: none; }
			.empty .menus {
				margin: auto; max-width: min(100%, 360px); height: auto; padding: 24px;
				flex-direction: column; gap: 10px; text-align: center;
			}
			.empty .menus h1 { display: block; margin: 0; font-size: 20px; font-weight: 600; letter-spacing: -0.01em; }
			.empty .menus p { display: block; margin: -4px 0 10px; color: var(--secondary); }
			.empty .menu { max-width: 100%; }
			.empty .menu:first-of-type { height: 34px; padding: 0 9px 0 15px; border-radius: 17px; background: var(--accent); color: #fff; }
			.empty .menu:first-of-type svg { color: inherit; }
			.empty .menu:has(select:disabled) { background: var(--fill); color: var(--secondary); }
		`;
		document.head.append(style);

		const typeIntoApp = () =>
			document.getElementById("typing").focus({ preventScroll: true });
		fileMenu.addEventListener("change", () => {
			showChoice(fileMenu);
			// Without a device, axe takes the simulator that the user prefers, not just any one of its kind.
			send({ change: { file: fileMenu.value, ...(!shown && chosenDevice) } });
			typeIntoApp();
		});
		deviceMenu.addEventListener("change", () => {
			showChoice(deviceMenu);
			const [deviceType, runtime] = JSON.parse(deviceMenu.value);
			const device = { deviceType, runtime };
			if (shown) {
				send({ change: device });
			} else {
				const isDefault = deviceKey(device) === deviceKey(defaultDevice);
				chosenDevice = isDefault ? undefined : device; // for the file to come
			}
			typeIntoApp();
		});
		const menus = document.createElement("div");
		menus.className = "menus";
		menus.innerHTML = `
			<h1>Preview a SwiftUI view</h1>
			<p>Choose a file with a #Preview.<br>It updates whenever you save.</p>`;
		menus.append(fileMenu.parentElement, deviceMenu.parentElement);
		// Looks like the line of a card that tells why input does not reach the app.
		notice = document
			.getElementById("card-template")
			.content.querySelector(".notice")
			.cloneNode(true);
		notice.id = "axe";
		notice.className = "notice";
		document.body.prepend(menus, notice);

		// Before the menus: the preview must not wait for them.
		connect();
		loadSizes();
		loadMenus();
		window.addEventListener("focus", loadMenus);
	});
})();
