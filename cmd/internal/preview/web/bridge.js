// Stands in for VS Code, for which simulator.html was written. It turns the events of axe into the
// messages that extension.ts sends to the page, and what the page posts into commands.
// Both are described in preview.proto.
(() => {
	/** Stream IDs of the cards on the page. */
	const shown = new Set();
	const fileMenu = document.createElement("select");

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
				if (!response.ok) console.error(`axe: ${await response.text()}`);
			}
		} catch (err) {
			waiting.length = 0; // axe is gone, which events.onerror shows
			console.error(err);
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

	function showCards(cards) {
		const ids = new Set(cards.map((card) => card.streamId));
		for (const streamId of shown) {
			if (!ids.has(streamId)) {
				shown.delete(streamId);
				tellPage({ type: "removeCard", streamId });
			}
		}
		for (const { streamId, file, deviceName } of cards) {
			const fileName = file.split("/").pop();
			const type = shown.has(streamId) ? "setFile" : "addCard";
			shown.add(streamId);
			tellPage({ type, streamId, fileName, deviceName });
			fileMenu.value = file;
		}
	}

	async function loadFiles() {
		const files = await (await fetch("files")).json();
		const selected = fileMenu.value;
		fileMenu.replaceChildren(
			...files.map(({ path, name }) => new Option(name, path)),
		);
		if (selected) fileMenu.value = selected;
	}

	function connect() {
		const events = new EventSource("events");
		const on = (name, handle) =>
			events.addEventListener(name, (e) => handle(JSON.parse(e.data)));
		on("cards", showCards);
		on("frame", ({ streamId, frame }) =>
			tellPage({ type: "frame", streamId, data: frame.data }),
		);
		on("streamStatus", ({ streamId, streamStatus }) =>
			tellPage({ type: "status", streamId, phase: streamStatus.phase }),
		);
		on("streamStarted", ({ streamId, streamStarted }) =>
			tellPage({
				type: "showNextButton",
				streamId,
				visible: streamStarted.previewCount > 1,
			}),
		);
		on("streamStopped", ({ streamId, streamStopped }) => {
			const { reason, message, diagnostic } = streamStopped;
			const text = [message || reason, diagnostic].filter(Boolean).join("\n");
			tellPage({ type: "error", streamId, text: `Error: ${text}` });
		});
		// The browser keeps trying to connect. After that, axe sends everything again.
		events.onerror = () => {
			for (const streamId of shown) {
				tellPage({
					type: "error",
					streamId,
					text: "axe does not answer. Is axe preview web still running?",
				});
			}
		};
	}

	document.addEventListener("DOMContentLoaded", async () => {
		// The page cannot change the device or show several files yet.
		const style = document.createElement("style");
		style.textContent = `
			body { display: flex; flex-direction: column; gap: 8px; }
			.grid { flex: 1 1 0; min-height: 0; }
			.btn-device, .btn-remove { display: none !important; }
			select { background: #3c3c3c; color: #ccc; border: none; border-radius: 4px; padding: 4px 8px; }
		`;
		document.head.append(style);

		fileMenu.title = "File to preview";
		fileMenu.addEventListener("change", () => {
			const [streamId] = shown;
			if (streamId) send({ streamId, switchFile: { file: fileMenu.value } });
			fileMenu.blur(); // what the user types is for the app
		});
		document.body.prepend(fileMenu);
		try {
			await loadFiles();
		} catch (err) {
			console.error(err); // only the menu stays empty
		}
		connect();
	});
})();
