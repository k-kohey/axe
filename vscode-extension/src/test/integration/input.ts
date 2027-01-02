type Call = (
	method: string,
	params: object,
) => Promise<{ result: { value?: unknown } }>;

/** Lets a function call methods of the Chrome DevTools Protocol for the window of VS Code, or for a page in it. */
async function debug<T>(
	address: string,
	act: (call: Call) => Promise<T>,
): Promise<T> {
	const port = process.env.AXE_TEST_DEBUGGING_PORT;
	const list = await fetch(`http://127.0.0.1:${port}/json`);
	const targets = (await list.json()) as Record<string, string>[];
	const target = targets.find(({ url }) => url.includes(address));
	if (!target) throw new Error(`There is no ${address}`);

	const socket = new WebSocket(target.webSocketDebuggerUrl);
	const next = () =>
		new Promise<string>((resolve, reject) => {
			socket.onmessage = ({ data }) => resolve(data);
			socket.onopen = () => resolve("");
			socket.onerror = () => reject(new Error("The debugger has failed"));
		});
	try {
		await next(); // it is open
		return await act(async (method, params) => {
			const answer = next();
			socket.send(JSON.stringify({ id: 1, method, params }));
			return JSON.parse(await answer).result;
		});
	} finally {
		socket.close();
	}
}

const vscodeWindow = "workbench.html";

/** Returns the value of an expression in a page. */
export const evaluate = (address: string, expression: string) =>
	debug(address, async (call) => {
		const params = { expression, returnByValue: true };
		return (await call("Runtime.evaluate", params)).result.value;
	});

/**
 * Clicks into the page in the tab like a user. Commands of VS Code are no replacement: as long as the window of the tests is
 * in the background, they do not take the focus from the editor.
 */
export async function clickIntoPage(): Promise<void> {
	// The left margin of the page, which has no buttons.
	const position = await evaluate(
		vscodeWindow,
		`(() => {
			const visible = [...document.querySelectorAll("iframe.webview")]
				.map((page) => page.getBoundingClientRect())
				.find(({ width }) => width > 0);
			return visible && { x: visible.x + 10, y: visible.y + visible.height / 2 };
		})()`,
	);
	if (!position) return; // not yet
	await debug(vscodeWindow, async (call) => {
		for (const type of ["mousePressed", "mouseReleased"]) {
			const click = { ...position, type, button: "left", clickCount: 1 };
			await call("Input.dispatchMouseEvent", click);
		}
	});
}

/** Presses the key of a letter like a user, wherever the focus is. */
export const press = (letter: string, { command = false } = {}) =>
	debug(vscodeWindow, async (call) => {
		const key = {
			key: letter,
			code: `Key${letter.toUpperCase()}`,
			windowsVirtualKeyCode: letter.toUpperCase().charCodeAt(0),
			modifiers: command ? 4 : 0,
			...(!command && { text: letter }),
		};
		await call("Input.dispatchKeyEvent", { type: "keyDown", ...key });
		await call("Input.dispatchKeyEvent", { type: "keyUp", ...key });
	});
