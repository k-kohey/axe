import * as assert from "node:assert";
import { AxeServer } from "../axeServer";
import { PreviewTabs } from "../previewTabs";
import { FakeProcess } from "./fakeProcess";
import { FakeServer } from "./fakeServer";
import { env, type FakePanel, host } from "./fakeVscode";
import { waitFor } from "./waitFor";

suite("PreviewTabs", () => {
	let server: FakeServer;
	let processes: FakeProcess[];
	let tabs: PreviewTabs;
	let status: string;

	setup(async () => {
		host.reset();
		server = new FakeServer();
		await server.start();
		processes = [];
		status = "";
		create();
	});
	teardown(() => {
		tabs.dispose();
		server.stop();
		for (const process of processes) process.exit(0);
	});

	function create(find = async () => "axe", greets = true): void {
		const output = { append() {}, appendLine() {} };
		tabs = new PreviewTabs(
			{
				find,
				start: (_, listener) => {
					const process = new FakeProcess();
					processes.push(process);
					if (greets) process.stdout.write(server.hello);
					return new AxeServer(process, output, listener);
				},
			},
			{
				showRunning: (fileName) => {
					status = fileName;
				},
				showError: () => {
					status = "error";
				},
				hide: () => {
					status = "";
				},
			},
			output,
		);
	}

	const files = () => server.previews.map((p) => p.file).join();
	const titles = () => open().map((panel) => panel.title);
	const open = () => host.panels.filter((panel) => !panel.disposed);
	const nothingHappens = () =>
		new Promise((resolve) => setTimeout(resolve, 30));
	/** Waits until the tabs show the previews of axe. */
	const shown = (...names: string[]) =>
		waitFor(`tabs with ${names}`, () => {
			const ids = open().map((panel) => panel.url?.searchParams.get("preview"));
			return (
				titles().join() === names.map((name) => `Preview ${name}`).join() &&
				server.previews.every((p) => ids.includes(p.id))
			);
		});

	/** Shows two files in two tabs. The second one is current. */
	async function openTwo(): Promise<[FakePanel, FakePanel]> {
		tabs.open("/Hoge.swift");
		await shown("Hoge.swift (iPhone)");
		tabs.open("/Fuga.swift");
		await shown("Hoge.swift (iPhone)", "Fuga.swift (iPhone)");
		server.take();
		const [hoge, fuga] = host.panels;
		return [hoge, fuga];
	}

	/** Holds the answer of axe to the next request back until the test calls the returned function. */
	function holdAnswer(): () => void {
		let answer = () => {};
		const isHeld = new Promise<void>((resolve) => {
			answer = resolve;
		});
		server.beforeAnswer = () => {
			server.beforeAnswer = async () => {};
			return isHeld;
		};
		return answer;
	}

	test("a tab shows the page of axe for its preview", async () => {
		tabs.show("/Hoge.swift");
		const [panel] = host.panels;
		assert.strictEqual(panel.title, "Preview Hoge.swift", "before axe answers");
		assert.match(panel.webview.html, /Starting axe/);
		assert.strictEqual(status, "Hoge.swift");
		await shown("Hoge.swift (iPhone)");
		assert.strictEqual(panel.url?.href, `${server.url}?preview=1`);
		assert.deepStrictEqual(panel.options, {
			enableScripts: true,
			retainContextWhenHidden: true,
			localResourceRoots: [],
		});
		assert.deepStrictEqual(server.requests, [
			{ method: "POST", path: "previews", body: { file: "/Hoge.swift" } },
		]);
	});

	suite("another file", () => {
		test("replaces the one in the current tab", async () => {
			const [hoge, fuga] = await openTwo();
			tabs.show("/Piyo.swift");
			await shown("Hoge.swift (iPhone)", "Piyo.swift (iPhone)");
			hoge.click();
			tabs.show("/Foo.swift");
			await shown("Foo.swift (iPhone)", "Piyo.swift (iPhone)");
			assert.deepStrictEqual(server.take(), [
				"PATCH previews/2",
				"PATCH previews/1",
			]);
			assert.strictEqual(processes.length, 1);

			hoge.dispose();
			tabs.show("/Bar.swift"); // in the one that is left
			await shown("Bar.swift (iPhone)");
			assert.strictEqual(fuga.title, "Preview Bar.swift (iPhone)");
		});

		test("that a tab has already makes that one current", async () => {
			const [hoge, fuga] = await openTwo();
			hoge.visible = fuga.visible = false;
			tabs.show("/Hoge.swift");
			assert.ok(hoge.visible);
			assert.ok(!fuga.visible);
			assert.strictEqual(status, "Hoge.swift");
			tabs.next();
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.take(), ["POST previews/1/next"]);
			tabs.select("/Fuga.swift");
			assert.ok(fuga.visible);
			assert.strictEqual(status, "Fuga.swift");
			tabs.select("/Piyo.swift");
			assert.strictEqual(status, "Fuga.swift");
			tabs.rebuild();
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.take(), ["POST previews/2/rebuild"]);
		});

		test("of two tabs with it, the one that was used last is current", async () => {
			tabs.open("/Hoge.swift");
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)", "Hoge.swift (iPhone)");
			const [first] = host.panels;
			first.click();
			tabs.select("/Hoge.swift");
			tabs.show("/Fuga.swift");
			await shown("Fuga.swift (iPhone)", "Hoge.swift (iPhone)");
		});

		test("that is current already brings nothing to the front", async () => {
			const [, fuga] = await openTwo();
			fuga.visible = false; // the user has opened something over it
			tabs.select("/Fuga.swift");
			assert.ok(!fuga.visible);
		});

		test("does not cover the editor, unless the user asks for it", async () => {
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			const [panel] = host.panels;
			host.openFile("/Fuga.swift", "");
			panel.visible = false;
			Object.assign(panel, { viewColumn: 1 }); // the user has moved it there
			tabs.show("/Fuga.swift");
			assert.ok(!panel.visible);
			tabs.show("/Fuga.swift", { overEditor: true });
			assert.ok(panel.visible);
		});

		test("waits for axe, which gets only the last one", async () => {
			const answer = holdAnswer();
			tabs.show("/Hoge.swift");
			await waitFor("the request", () => server.requests.length);
			tabs.show("/Fuga.swift");
			tabs.show("/Piyo.swift");
			assert.strictEqual(status, "Piyo.swift");
			answer();
			await shown("Piyo.swift (iPhone)");
			assert.deepStrictEqual(server.take(), [
				"POST previews",
				"PATCH previews/1",
			]);
			assert.strictEqual(files(), "/Piyo.swift");
		});

		test("that the user chooses on the page is that of the tab", async () => {
			const [hoge] = await openTwo();
			server.change("1", { file: "/Piyo.swift" });
			await shown("Piyo.swift (iPhone)", "Fuga.swift (iPhone)");
			tabs.show("/Piyo.swift");
			assert.strictEqual(status, "Piyo.swift");
			assert.ok(hoge.visible);
			await nothingHappens();
			assert.deepStrictEqual(server.take(), []);
		});

		test("that axe refuses leaves the tab as it is", async () => {
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			server.refusal = { status: 400, error: "/Fuga.swift is no Swift file" };
			tabs.show("/Fuga.swift");
			await waitFor("the error", () => host.questions.length);
			assert.match(host.questions[0].text, /Fuga.swift is no Swift file/);
			assert.strictEqual(tabs.file, "/Hoge.swift");

			assert.strictEqual(status, "Hoge.swift");

			server.refusal = undefined;
			tabs.show("/Fuga.swift");
			await shown("Fuga.swift (iPhone)");
		});

		for (const isFirst of [true, false]) {
			test(`that axe refuses does not hold up the next one, ${isFirst ? "without" : "with"} a preview`, async () => {
				if (!isFirst) {
					tabs.show("/Hoge.swift");
					await shown("Hoge.swift (iPhone)");
				}
				server.take();
				server.refusal = { status: 400, error: "no Swift file" };
				const answer = holdAnswer();
				tabs.show("/Fuga.swift");
				await waitFor("the request", () => server.requests.length);
				tabs.show("/Piyo.swift");
				server.refusal = undefined;
				answer();
				await shown("Piyo.swift (iPhone)");
				assert.strictEqual(host.questions.length, 1);
				assert.strictEqual(status, "Piyo.swift");
			});
		}

		test("starts one again that has stopped, and the same file does", async () => {
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			server.take();
			const stop = async () => {
				server.change("1", { phase: "stopped", message: "Build failed" });
				await nothingHappens();
			};
			await stop();
			tabs.show("/Hoge.swift");
			await waitFor("the request", () => server.requests.length);
			await stop();
			tabs.show("/Fuga.swift");
			await waitFor("the other request", () => server.requests.length === 2);
			assert.deepStrictEqual(server.take(), [
				"POST previews/1/rebuild",
				"PATCH previews/1",
			]);
		});
	});

	suite("another tab", () => {
		test("is beside the others, also with the same file", async () => {
			tabs.open("/Hoge.swift");
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)", "Hoge.swift (iPhone)");
			assert.deepStrictEqual(
				host.panels.map((panel) => panel.viewColumn),
				[2, 3],
			);
			assert.strictEqual(processes.length, 1);
		});

		test("is only current until the user goes back to the first one", async () => {
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			const [first] = host.panels;
			first.click();
			tabs.open("/Fuga.swift");
			assert.strictEqual(tabs.file, "/Fuga.swift");
			first.click();
			assert.strictEqual(tabs.file, "/Hoge.swift");
		});

		test("leaves the focus in the editor", async () => {
			host.openFile("/Hoge.swift", "");
			tabs.open("/Hoge.swift");
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)", "Hoge.swift (iPhone)");
			assert.ok(host.panels.every((panel) => !panel.active));
		});

		test("is refused if the page would not get a connection anymore", async () => {
			for (let i = 0; i < 6; i++) tabs.open("/Hoge.swift");
			await shown(...Array(5).fill("Hoge.swift (iPhone)"));
			assert.match(host.questions[0].text, /5 previews/);
			tabs.show("/Fuga.swift"); // in the current tab
			await waitFor("the file", () => files().includes("/Fuga.swift"));
		});
	});

	// The tests in integration/ show what this does in VS Code.
	suite("the group of a tab", () => {
		const file = "/Hoge.swift";
		const lock = ["workbench.action.lockEditorGroup"];
		const unlock = ["workbench.action.unlockEditorGroup"];
		let hoge: FakePanel;
		let fuga: FakePanel;
		setup(async () => {
			[hoge, fuga] = await openTwo();
			assert.deepStrictEqual([hoge.viewColumn, fuga.viewColumn], [2, 3]);
		});

		test("is locked when the user goes there for the first time", async () => {
			host.setGroups(1, [file], [hoge], [fuga]);
			assert.deepStrictEqual(host.executed, []);
			host.setGroups(2, [file], [hoge], [fuga]);
			host.setGroups(1, [file], [hoge], [fuga]);
			host.setGroups(2, [file], [hoge], [fuga]);
			assert.deepStrictEqual(host.executed, [lock]);
			host.setGroups(3, [file], [hoge], [fuga]);
			assert.deepStrictEqual(host.executed, [lock, lock], "the other one");
		});

		test("is not locked with a file in it", async () => {
			host.setGroups(2, [file], [hoge, file], [fuga]);
			assert.deepStrictEqual(host.executed, []);
		});

		test("is not locked before each panel has told its new column", async () => {
			host.setGroups(2, [hoge], [fuga]);
			hoge.viewColumn = 1;
			hoge.click();
			assert.deepStrictEqual(host.executed, []);
			fuga.viewColumn = 2;
			fuga.click();
			assert.deepStrictEqual(host.executed, [lock]);
			host.setGroups(1, [hoge], [fuga]); // whose column the other one had
			assert.deepStrictEqual(host.executed, [lock, lock]);
		});

		test("is locked as one for several tabs, and again after a move", async () => {
			hoge.viewColumn = fuga.viewColumn = 2;
			host.setGroups(2, [file], [hoge, fuga]);
			assert.deepStrictEqual(host.executed, [lock]);
			host.setGroups(3, [file], [hoge], [fuga]);
			host.changeTabs([fuga], []);
			fuga.viewColumn = 3;
			fuga.click();
			assert.deepStrictEqual(host.executed, [lock, lock]);
			host.setGroups(2, [file], [hoge], [fuga]);
			assert.deepStrictEqual(host.executed, [lock, lock], "still locked");
		});

		test("is unlocked if it stays without a tab, but not another one", async () => {
			host.setGroups(1, [file], [hoge], []);
			host.changeTabs([], [fuga]);
			assert.deepStrictEqual(host.executed, []);
			host.setGroups(1, []);
			host.changeTabs([], [file]);
			assert.deepStrictEqual(host.executed, [], "after a file");
			host.changeTabs([], [hoge]);
			assert.deepStrictEqual(host.executed, [unlock]);
		});
	});

	suite("closing", () => {
		test("one tab ends its preview, and the last one axe", async () => {
			const [hoge, fuga] = await openTwo();
			fuga.dispose();
			assert.strictEqual(status, "Hoge.swift");
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.take(), ["DELETE previews/2"]);
			assert.deepStrictEqual(processes[0].signals, []);

			hoge.dispose();
			assert.strictEqual(status, "");
			await waitFor("the signal", () => processes[0].signals.length);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			assert.deepStrictEqual(server.take(), []);

			server.previews = [];
			tabs.show("/Piyo.swift");
			await shown("Piyo.swift (iPhone)");
			assert.strictEqual(processes.length, 2);
		});

		test("a tab before axe answers leaves no preview", async () => {
			tabs.open("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			const answer = holdAnswer();
			tabs.open("/Fuga.swift");
			await waitFor("the request", () => server.previews.length === 2);
			host.panels[1].dispose();
			answer();
			await waitFor("the end of it", () => server.previews.length === 1);
			assert.deepStrictEqual(host.questions, []);
		});

		test("a tab before axe listens asks for nothing", async () => {
			create(undefined, false);
			tabs.open("/Hoge.swift");
			await waitFor("axe", () => processes.length);
			tabs.show("/Fuga.swift");
			tabs.open("/Piyo.swift");
			await nothingHappens();
			host.panels[1].dispose();
			processes[0].stdout.write(server.hello);
			await shown("Fuga.swift (iPhone)");
			assert.deepStrictEqual(server.take(), ["POST previews"]);
		});

		test("the last tab before axe answers does not disturb the next one", async () => {
			const answer = holdAnswer();
			tabs.open("/Hoge.swift");
			await waitFor("the request", () => server.previews.length);
			host.panels[0].dispose();
			tabs.open("/Fuga.swift");
			await waitFor("the other preview", () => server.previews.length === 2);
			answer();
			await nothingHappens();
			assert.strictEqual(open().length, 1);
			assert.strictEqual(files(), "/Fuga.swift");
			assert.deepStrictEqual(host.questions, []);
		});

		test("follows when another client ends the preview", async () => {
			const [hoge, fuga] = await openTwo();
			server.previews = server.previews.slice(1);
			server.sendPreviews();
			await waitFor("the end", () => hoge.disposed);
			assert.ok(!fuga.disposed);
			assert.deepStrictEqual(processes[0].signals, []);
		});

		test("does not follow an event from before the preview", async () => {
			const send = server.sendPreviews;
			server.sendPreviews = () => {}; // the test decides when they arrive
			tabs.show("/Hoge.swift");
			await waitFor("the page", () => host.panels[0].url);
			server.send("previews", { previews: [] });
			await nothingHappens();
			assert.ok(!host.panels[0].disposed);
			send.call(server);
			await shown("Hoge.swift (iPhone)");
		});
	});

	suite("the device that the user has chosen on the page", () => {
		const iPad = {
			deviceType: "type.iPad",
			runtime: "runtime.26",
			deviceName: "iPad",
		};

		test("is that of the next tab, once the last one is closed", async () => {
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			server.change("1", iPad);
			await shown("Hoge.swift (iPad)");
			for (const file of ["/Fuga.swift", "/Piyo.swift"]) {
				host.panels.at(-1)?.dispose();
				server.previews = [];
				server.take();
				tabs.show(file);
				await waitFor("the request", () => server.requests.length);
				assert.deepStrictEqual(server.requests[0].body, {
					file,
					deviceType: "type.iPad",
					runtime: "runtime.26",
				});
				await shown(`${file.slice(1)} (iPad)`);
			}

			tabs.open("/Foo.swift"); // beside the other one
			await waitFor("the other request", () => server.requests.length === 2);
			assert.deepStrictEqual(server.requests[1].body, { file: "/Foo.swift" });
		});

		test("counts only in the last tab", async () => {
			const [hoge, fuga] = await openTwo();
			server.change("2", iPad); // to compare the two
			await shown("Hoge.swift (iPhone)", "Fuga.swift (iPad)");
			fuga.dispose();
			await waitFor("the end of it", () => server.previews.length === 1);
			hoge.dispose();
			server.previews = [];
			server.take();
			tabs.show("/Piyo.swift");
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.requests[0].body, { file: "/Piyo.swift" });
		});

		test("is also the first one, if axe could not choose", async () => {
			server.sendPreviews = () => {};
			tabs.show("/Hoge.swift");
			await waitFor("the page", () => host.panels[0].url);
			const [preview] = server.previews;
			const none = { deviceType: "", runtime: "", deviceName: "" };
			for (const state of [{ ...none, phase: "stopped" }, iPad]) {
				server.send("previews", { previews: [{ ...preview, ...state }] });
				await nothingHappens();
			}
			host.panels[0].dispose();
			server.previews = [];
			server.take();
			tabs.show("/Fuga.swift");
			await waitFor("the request", () => server.requests.length);
			const { deviceType, runtime } = iPad;
			const request = { file: "/Fuga.swift", deviceType, runtime };
			assert.deepStrictEqual(server.requests[0].body, request);
		});

		test("is not one that axe has chosen", async () => {
			const unknown = { deviceType: "", runtime: "", deviceName: "" };
			server.sendPreviews = () => {};
			tabs.show("/Hoge.swift");
			await waitFor("the page", () => host.panels[0].url);
			const [preview] = server.previews;
			for (const state of [unknown, iPad]) {
				server.send("previews", { previews: [{ ...preview, ...state }] });
				await nothingHappens();
			}
			host.panels[0].dispose();
			server.previews = [];
			server.take();
			tabs.show("/Fuga.swift");
			await waitFor("the request", () => server.requests.length);
			assert.deepStrictEqual(server.requests[0].body, { file: "/Fuga.swift" });
		});
	});

	suite("axe", () => {
		test("is looked for once, and not started for a closed tab", async () => {
			// This takes minutes when the user has to install axe first.
			const finders: ((path: string) => void)[] = [];
			create(() => new Promise((resolve) => finders.push(resolve)));
			tabs.open("/Hoge.swift");
			tabs.open("/Fuga.swift");
			assert.strictEqual(finders.length, 1);
			for (const panel of host.panels) panel.dispose();
			finders[0]("axe");
			await nothingHappens();
			assert.strictEqual(processes.length, 0);
			assert.deepStrictEqual(host.questions, []);
		});

		test("that is missing is an error, and the user can try again", async () => {
			let isInstalled = false;
			create(async () => {
				if (!isInstalled) throw new Error("not available");
				return "axe";
			});
			tabs.show("/Hoge.swift");
			await waitFor("the error", () => host.questions.length);
			assert.match(host.questions[0].text, /not available/);
			assert.ok(host.panels[0].disposed);
			assert.strictEqual(status, "error");

			isInstalled = true;
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
		});

		test("that ends closes all tabs, and the user learns why", async () => {
			await openTwo();
			processes[0].exit(2);
			assert.match(host.questions[0].text, /axe stopped: .*code 2/);
			assert.strictEqual(host.questions.length, 1);
			assert.strictEqual(open().length, 0);
			assert.strictEqual(status, "error");

			server.previews = [];
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			assert.strictEqual(status, "Hoge.swift");
		});

		test("that refuses the first file leaves no tab", async () => {
			server.refusal = { status: 400, error: "/Hoge.swift is no Swift file" };
			tabs.show("/Hoge.swift");
			await waitFor("the error", () => host.questions.length);
			assert.match(host.questions[0].text, /Hoge.swift is no Swift file/);
			assert.ok(host.panels[0].disposed);
			await waitFor("the signal", () => processes[0].signals.length);
		});

		test("whose page has no address leaves no tab, also with another file", async () => {
			const { asExternalUri } = env;
			let fail = (_: Error) => {};
			env.asExternalUri = () =>
				new Promise((_, reject) => {
					fail = reject;
				});
			try {
				tabs.show("/Hoge.swift");
				await waitFor("the preview", () => server.previews.length);
				await nothingHappens();
				tabs.show("/Fuga.swift");
				fail(new Error("no connection"));
				await waitFor("the error", () => host.questions.length);
				assert.match(host.questions[0].text, /no connection/);
				assert.ok(host.panels[0].disposed);
			} finally {
				env.asExternalUri = asExternalUri;
			}
		});

		test("that has just ended the preview is no error", async () => {
			tabs.show("/Hoge.swift");
			await shown("Hoge.swift (iPhone)");
			server.take();
			server.refusal = { status: 409, error: "the preview has stopped" };
			tabs.next();
			await waitFor("the request", () => server.requests.length);
			await nothingHappens();
			assert.deepStrictEqual(host.questions, []);
		});
	});
});
