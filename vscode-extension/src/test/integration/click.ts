/** Calls a method of the Chrome DevTools Protocol for the window of VS Code. */
async function call(method: string, params: object) {
	const port = process.env.AXE_TEST_DEBUGGING_PORT;
	const list = await fetch(`http://127.0.0.1:${port}/json`);
	const targets = (await list.json()) as Record<string, string>[];
	const window = targets.find(
		({ type, url }) => type === "page" && url.includes("workbench"),
	);
	if (!window) throw new Error("There is no window of VS Code");

	const socket = new WebSocket(window.webSocketDebuggerUrl);
	try {
		const answer = await new Promise<string>((resolve, reject) => {
			socket.onopen = () =>
				socket.send(JSON.stringify({ id: 1, method, params }));
			socket.onmessage = ({ data }) => resolve(data);
			socket.onerror = () => reject(new Error(`${method} has failed`));
		});
		return JSON.parse(answer).result;
	} finally {
		socket.close();
	}
}

/**
 * Clicks into the page of the panel like a user. Commands of VS Code are no replacement: as long as the
 * window of the tests is in the background, they do not take the focus from the editor.
 */
export async function clickIntoPanel(): Promise<void> {
	// The left margin of the page, which has no buttons.
	const expression = `(() => {
		const visible = [...document.querySelectorAll("iframe.webview")]
			.map((page) => page.getBoundingClientRect())
			.find(({ width }) => width > 0);
		return visible && { x: visible.x + 10, y: visible.y + visible.height / 2 };
	})()`;
	const params = { expression, returnByValue: true };
	const position = (await call("Runtime.evaluate", params)).result.value;
	if (!position) return; // not yet
	for (const type of ["mousePressed", "mouseReleased"]) {
		const click = { ...position, type, button: "left", clickCount: 1 };
		await call("Input.dispatchMouseEvent", click);
	}
}
