// Stands in for VS Code, for which simulator.html was written. It passes the events of axe on to the
// page, and what the page posts to axe as commands. Both are described in preview.proto. What
// extension.ts decides in VS Code, such as when a stream starts again, server.go decides here.
(() => {
	/** What all pages show, see card in server.go. Without a file yet, there is only a device. */
	let card = {};
	const fileMenu = document.createElement("select");
	const deviceMenu = document.createElement("select");
	const notice = document.createElement("div");

	const tellPage = (message) =>
		window.dispatchEvent(new MessageEvent("message", { data: message }));

	// One request at a time keeps the order of touches. What comes in the meantime goes together.
	const waiting = [];
	let isSending = false;
	async function send(command) {
		waiting.push(JSON.stringify(command));
		if (isSending) return;
		isSending = true;
		try {
			while (waiting.length > 0) {
				const body = waiting.splice(0).join("\n");
				const response = await fetch("commands", { method: "POST", body });
				if (response.ok) {
					notice.textContent = "";
					continue;
				}
				const reason = await response.text();
				console.error(`axe: ${reason}`);
				// 404 is a touch for a preview that has just been replaced.
				if (response.status !== 404) notice.textContent = reason;
				showInMenus();
			}
		} catch (err) {
			waiting.length = 0; // axe is gone, which events.onerror shows
			console.error(err);
			showInMenus();
		} finally {
			isSending = false;
		}
	}

	window.acquireVsCodeApi = () => ({
		postMessage({ type, streamId, x, y, value }) {
			switch (type) {
				case "touchDown":
				case "touchMove":
				case "touchUp":
					send({ streamId, input: { [type]: { x, y } } });
					break;
				case "text":
					send({ streamId, input: { text: { value } } });
					break;
				case "nextPreview":
				case "forceRebuild":
					send({ streamId, [type]: {} });
					break;
			}
		},
	});

	const baseName = (path) => path.split("/").pop();
	const deviceKey = ({ deviceType, runtime }) =>
		JSON.stringify([deviceType, runtime]);

	function showCard(next) {
		const isSame = next.streamId === card.streamId;
		if (card.streamId && !isSame) {
			tellPage({ type: "removeCard", streamId: card.streamId });
		}
		card = next;
		if (card.streamId) {
			const { streamId, file, deviceName } = card;
			const type = isSame ? "setFile" : "addCard";
			tellPage({ type, streamId, deviceName, fileName: baseName(file) });
		}
		notice.textContent = "";
		showInMenus();
	}

	/** Undoes a choice that axe did not accept. */
	function showInMenus() {
		if (!card.deviceType) return; // not connected yet
		select(fileMenu, card.file, baseName(card.file));
		select(deviceMenu, deviceKey(card), card.deviceName);
	}

	function select(menu, value, label) {
		// The menu may not be loaded yet, or the file may have lost its last #Preview.
		if (![...menu.options].some((option) => option.value === value)) {
			menu.add(new Option(label, value));
		}
		menu.value = value;
	}

	const loaded = new Map();
	async function load(path, menu, toItems) {
		try {
			const response = await fetch(path);
			const text = await response.text();
			if (!response.ok) throw new Error(text);
			if (text === loaded.get(path)) return; // replacing it would close an open menu
			menu.replaceChildren(...toItems(JSON.parse(text)));
			loaded.set(path, text);
			showInMenus();
		} catch (err) {
			console.error(`axe: cannot load the ${path}:`, err); // the menu keeps what it shows
		}
	}

	function loadMenus() {
		load("files", fileMenu, (files) => {
			const hint = files.length
				? "Choose a file…"
				: "No file with #Preview found";
			const first = new Option(hint, "");
			first.disabled = true;
			return [first, ...files.map(({ path, name }) => new Option(name, path))];
		});
		// Asking simctl takes a while, and it hardly ever knows another device.
		if (!loaded.has("devices")) load("devices", deviceMenu, toDeviceGroups);
	}

	/** Lists the devices under each runtime, from the latest one on. */
	function toDeviceGroups(devices) {
		const groups = new Map();
		for (const { identifier, name, runtimes } of devices) {
			for (const runtime of runtimes) {
				let group = groups.get(runtime.name);
				if (!group) {
					group = document.createElement("optgroup");
					group.label = runtime.name;
					groups.set(runtime.name, group);
				}
				const key = { deviceType: identifier, runtime: runtime.identifier };
				group.append(new Option(`${name} (${runtime.name})`, deviceKey(key)));
			}
		}
		return [...groups.values()].sort((a, b) =>
			b.label.localeCompare(a.label, "en", { numeric: true }),
		);
	}

	function connect() {
		const events = new EventSource("events");
		events.addEventListener("card", (e) => showCard(JSON.parse(e.data)));
		events.onmessage = (e) =>
			tellPage({ type: "event", event: JSON.parse(e.data) });
		// The browser keeps trying to connect. After that, axe sends everything again.
		events.onerror = () => {
			notice.textContent =
				"axe does not answer. Is axe preview web still running?";
		};
	}

	document.addEventListener("DOMContentLoaded", () => {
		const style = document.createElement("style");
		// A menu stands in for the button that changes the device, and the last card cannot go away.
		style.textContent = `
			body { display: flex; flex-direction: column; gap: 8px; }
			.grid { flex: 1 1 0; min-height: 0; }
			.btn-device, .btn-remove { display: none !important; }
			.menus { display: flex; flex-wrap: wrap; gap: 8px; }
			.menus select { max-width: 100%; background: #3c3c3c; color: #ccc; border: none; border-radius: 4px; padding: 4px 8px; }
			.notice { color: #e88; }
			.notice:empty { display: none; }
		`;
		document.head.append(style);

		/** Without a choice yet, axe keeps its device. */
		const chosenDevice = () => {
			const [deviceType, runtime] = JSON.parse(deviceMenu.value || "[]");
			return { deviceType, runtime };
		};
		const typeIntoApp = () =>
			document.getElementById("typing").focus({ preventScroll: true });
		fileMenu.title = "File to preview";
		fileMenu.addEventListener("change", () => {
			const file = fileMenu.value;
			const { streamId } = card;
			send(
				streamId
					? { streamId, switchFile: { file } }
					: { addStream: { file, ...chosenDevice() } },
			);
			typeIntoApp();
		});
		deviceMenu.title = "Device to show the preview on";
		deviceMenu.addEventListener("change", () => {
			const { streamId, file } = card;
			if (streamId) send({ addStream: { file, ...chosenDevice() } });
			typeIntoApp();
		});
		const menus = document.createElement("div");
		menus.className = "menus";
		menus.append(fileMenu, deviceMenu);
		notice.className = "notice";
		notice.setAttribute("role", "status");
		document.body.prepend(menus, notice);

		// Before the menus: the preview must not wait for them.
		connect();
		loadMenus();
		window.addEventListener("focus", loadMenus);
	});
})();
