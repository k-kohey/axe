import * as assert from "node:assert";
import { mock } from "node:test";
import type { AxeConfig } from "../config";
import type { Frame, Preview } from "../generated/preview";
import { PreviewManager, type PreviewManagerDeps } from "../previewManager";
import { FakeProcess } from "./fakeProcess";
import { FakeServer } from "./fakeServer";
import { host } from "./fakeVscode";
import { waitFor } from "./waitFor";

const config: AxeConfig = {
	executablePath: "axe",
	project: "/my apps/App.xcodeproj",
	workspace: "",
	scheme: "App",
	configuration: "",
	maxThunkFiles: 32,
	preThunkDepth: 0,
	additionalArgs: [],
};
const iPhone = { deviceType: "type.iPhone", runtime: "iOS", name: "iPhone" };
const iPad = { deviceType: "type.iPad", runtime: "iOS", name: "iPad (A16)" };
const settle = () => new Promise((resolve) => setImmediate(resolve));

suite("PreviewManager", () => {
	let server: FakeServer;
	let started: FakeProcess[];

	setup(async () => {
		host.reset();
		started = [];
		server = new FakeServer();
		await server.start();
	});
	teardown(() => {
		server.stop();
		// Otherwise the timers that kill them keep the test run from ending.
		for (const process of started) process.exit(0);
	});

	function createManager(deps?: PreviewManagerDeps) {
		const processes: FakeProcess[] = [];
		const spawned: { command: string; args: string[] }[] = [];
		const seen = {
			output: "",
			status: "",
			previews: [] as Preview[],
			reports: 0,
			frames: [] as Frame[],
			/** Whether two cards were on the screen for one preview. */
			hadTwins: false,
		};
		const write = (text: string) => {
			seen.output += text;
		};
		const manager = new PreviewManager(
			{ append: write, appendLine: write, show() {} },
			{
				showRunning: (fileName) => {
					seen.status = fileName;
				},
				showError: () => {
					seen.status = "error";
				},
				hide: () => {
					seen.status = "";
				},
			},
			{
				spawn: (command, args) => {
					spawned.push({ command, args });
					const process = new FakeProcess();
					processes.push(process);
					started.push(process);
					return process;
				},
				getConfig: () => config,
				onChange: (previews) => {
					seen.previews = previews;
					seen.reports++;
					const files = previews.map((p) => p.file);
					seen.hadTwins ||= new Set(files).size < files.length;
				},
				onFrame: (frame) => seen.frames.push(frame),
				...deps,
			},
		);
		const files = () => seen.previews.map((p) => p.file);
		const ids = () => seen.previews.map((p) => p.id);
		/** axe has started and shows all previews. */
		const greet = async (process = processes[processes.length - 1]) => {
			process.stdout.write(server.hello);
			await waitFor(
				"the previews",
				() => server.listeners.size > 0 && ids().every((id) => !/new/.test(id)),
			);
		};
		return { manager, processes, spawned, seen, files, ids, greet };
	}

	/** A manager with one preview that axe shows. */
	async function createRunning() {
		const created = createManager();
		await created.manager.show("/Hoge.swift", iPhone);
		await created.greet();
		server.requests = [];
		return created;
	}

	test("one process shows all previews", async () => {
		const { manager, spawned, seen, files, greet } = createManager();
		await manager.show("/Hoge.swift", iPhone);
		assert.deepStrictEqual(files(), ["/Hoge.swift"], "before axe answers");
		assert.strictEqual(seen.previews[0].phase, "preparing");
		await greet();
		await manager.show("/Fuga.swift", iPad);
		await waitFor("the other preview", () => server.previews.length === 2);

		assert.deepStrictEqual(spawned, [
			{
				command: "axe",
				args: [
					"preview",
					"serve",
					"--project",
					"/my apps/App.xcodeproj",
					"--scheme",
					"App",
				],
			},
		]);
		assert.deepStrictEqual(server.requests, [
			{
				method: "POST",
				path: "previews",
				body: {
					file: "/Hoge.swift",
					deviceType: "type.iPhone",
					runtime: "iOS",
				},
			},
			{
				method: "POST",
				path: "previews",
				body: { file: "/Fuga.swift", deviceType: "type.iPad", runtime: "iOS" },
			},
		]);
		assert.strictEqual(seen.status, "Fuga.swift");
		await waitFor("the answer", () => seen.previews[1]?.id === "2");
		assert.ok(!seen.hadTwins);
		assert.deepStrictEqual(
			seen.previews.map((p) => p.deviceName),
			["iPhone", "iPad (A16)"],
			"as the user has chosen them",
		);
	});

	test("tells what axe reports, with characters of more than one byte", async () => {
		const { seen } = await createRunning();
		server.change("1", {
			phase: "build_failed",
			diagnostic: "画面".repeat(1e5),
		});
		await waitFor("the state", () => seen.previews[0].phase === "build_failed");
		assert.strictEqual(seen.previews[0].diagnostic, "画面".repeat(1e5));
		server.send("something new", {});
		server.send("frame", { id: "1", jpeg: "AAAA" });
		await waitFor("the frame", () => seen.frames.length);
		assert.deepStrictEqual(seen.frames, [{ id: "1", jpeg: "AAAA" }]);
	});

	test("the requests of the user reach axe in their order", async () => {
		const { manager } = await createRunning();
		const id = "1";
		manager.next(id);
		manager.rebuild(id);
		for (const x of [0.1, 0.2, 0.3]) {
			manager.sendInput(id, { touchMove: { x, y: 0 } });
		}
		manager.sendInput(id, { text: { value: "あ" } });
		await waitFor("the requests", () => server.requests.length === 6);
		const input = { method: "POST", path: "previews/1/input" };
		assert.deepStrictEqual(server.requests, [
			{ method: "POST", path: "previews/1/next" },
			{ method: "POST", path: "previews/1/rebuild" },
			...[0.1, 0.2, 0.3].map((x) => ({
				...input,
				body: { inputs: [{ touchMove: { x, y: 0 } }] },
			})),
			{ ...input, body: { inputs: [{ text: { value: "あ" } }] } },
		]);
	});

	suite("in place of other previews", () => {
		const moved = (id: string) => [`PATCH previews/${id}`];
		/** Whether axe has got the change, which the user sees at once. */
		const hasFuga = () => server.previews.some((p) => p.file === "/Fuga.swift");

		test("the one on the same device goes on to the file", async () => {
			const { manager, files, ids } = await createRunning();
			await manager.show("/Piyo.swift", iPad);
			await waitFor("the other preview", () => ids().includes("2"));
			server.take();
			await manager.show("/Fuga.swift", iPad, ids());
			await waitFor("the file", () => hasFuga());
			assert.deepStrictEqual(server.take(), [
				"DELETE previews/1",
				"PATCH previews/2",
			]);
			assert.deepStrictEqual(files(), ["/Fuga.swift"]);
		});

		test("any one gets the device if none has it", async () => {
			const { manager, seen } = await createRunning();
			await manager.show("/Fuga.swift", iPad, ["1"]);
			await waitFor("the file", () => hasFuga());
			assert.deepStrictEqual(server.take(), moved("1"));
			assert.strictEqual(seen.previews[0].deviceType, "type.iPad");
		});

		test("one that has stopped is not better than another", async () => {
			const { manager, ids } = await createRunning();
			await manager.show("/Piyo.swift", iPhone);
			await waitFor("the other preview", () => ids().includes("2"));
			server.change("1", { phase: "stopped" });
			await waitFor("its end", () =>
				manager.previews.some((p) => p.phase === "stopped"),
			);
			server.take();
			await manager.show("/Fuga.swift", iPhone, ids());
			await waitFor("the file", () => hasFuga());
			assert.deepStrictEqual(server.take(), [
				"DELETE previews/1",
				"PATCH previews/2",
			]);
		});

		test("the same file has only one, also if axe has yet to report it", async () => {
			const { manager, files, seen } = await createRunning();
			let answer = () => {};
			server.beforeChange = () =>
				new Promise<void>((resolve) => {
					answer = resolve;
				});
			await manager.show("/Fuga.swift", iPad, ["1"]);
			assert.deepStrictEqual(files(), ["/Fuga.swift"]);
			assert.strictEqual(seen.previews[0].deviceName, "iPad (A16)");
			await manager.show("/Fuga.swift", iPad);
			await waitFor("the request", () => server.requests.length);
			server.beforeChange = async () => {};
			answer();
			await waitFor("the second one", () => server.requests.length === 2);
			assert.deepStrictEqual(server.take(), [...moved("1"), ...moved("1")]);
			assert.deepStrictEqual(files(), ["/Fuga.swift"]);
		});

		test("a file that axe refuses does not stay on the card", async () => {
			const { manager, files } = await createRunning();
			server.refusal = { status: 400, error: "/Fuga.swift is no Swift file" };
			await manager.show("/Fuga.swift", iPhone, ["1"]);
			await waitFor("the error", () => host.questions.length);
			assert.deepStrictEqual(files(), ["/Hoge.swift"]);
		});

		test("the same file has only one", async () => {
			const { manager, files } = await createRunning();
			await manager.show("/Hoge.swift", iPad);
			await waitFor("the device", () =>
				server.previews.some((p) => p.deviceType === "type.iPad"),
			);
			assert.deepStrictEqual(server.take(), moved("1"));
			assert.deepStrictEqual(files(), ["/Hoge.swift"]);
		});
	});

	test("a closed preview does not come back with an old event", async () => {
		const { manager, files, ids } = await createRunning();
		await manager.show("/Fuga.swift", iPhone);
		await waitFor("the other preview", () => ids().includes("2"));
		manager.remove("1");
		assert.deepStrictEqual(files(), ["/Fuga.swift"], "at once");
		server.sendPreviews();
		await waitFor("the end", () => server.previews.length === 1);
		await settle();
		assert.deepStrictEqual(files(), ["/Fuga.swift"]);
	});

	test("a new preview survives a report from before it", async () => {
		const { manager, processes, seen, ids } = createManager();
		server.sendPreviews = () => {}; // the test decides when they arrive
		await manager.show("/Hoge.swift", iPhone);
		processes[0].stdout.write(server.hello);
		await waitFor("the answer", () => ids().includes("1"));
		const report = async (previews: Preview[], phase: string) => {
			const before = seen.reports;
			server.send("previews", { previews });
			await waitFor("the report", () => seen.reports > before);
			assert.deepStrictEqual(
				seen.previews.map((p) => `${p.id} ${p.phase}`),
				phase ? [`1 ${phase}`] : [],
			);
		};
		await report([], "preparing");
		await report([{ ...server.previews[0], phase: "running" }], "running");
		await report([], ""); // axe has ended it
	});

	test("axe ends with the last preview", async () => {
		const { manager, processes, seen, files, ids } = await createRunning();
		await manager.show("/Fuga.swift", iPhone);
		await waitFor("the other preview", () => ids().includes("2"));
		manager.remove("unknown");
		manager.remove("1");
		assert.deepStrictEqual(processes[0].signals, []);
		manager.remove("2");
		assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
		assert.strictEqual(manager.isRunning, false);
		assert.strictEqual(seen.status, "");
		assert.deepStrictEqual(files(), []);
	});

	suite("while axe starts", () => {
		test("the user can change their mind", async () => {
			const { manager, files, ids, greet, processes } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			await manager.show("/Fuga.swift", iPhone);
			await manager.show("/Piyo.swift", iPhone);
			const [hoge, fuga] = ids();
			manager.remove(hoge);
			manager.change(fuga, "/Fuga.swift", iPad);
			manager.next(fuga); // has nothing to go on from
			manager.rebuild(fuga);
			assert.deepStrictEqual(files(), ["/Fuga.swift", "/Piyo.swift"]);
			await greet();
			assert.deepStrictEqual(
				server.requests.map((r) => r.body),
				[
					{ file: "/Fuga.swift", deviceType: "type.iPad", runtime: "iOS" },
					{ file: "/Piyo.swift", deviceType: "type.iPhone", runtime: "iOS" },
				],
			);
			assert.strictEqual(processes.length, 1);
		});

		test("closing everything ends it", async () => {
			const { manager, ids, processes } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			manager.remove(ids()[0]);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			processes[0].stdout.write(server.hello);
			await settle();
			assert.strictEqual(server.listeners.size, 0);
		});
	});

	suite("before axe answers", () => {
		for (const [what, act, expected] of [
			[
				"another file",
				(manager: PreviewManager, id: string) =>
					manager.change(id, "/Fuga.swift", iPhone),
				["/Fuga.swift", "/Piyo.swift"],
			],
			[
				"closing it",
				(manager: PreviewManager, id: string) => manager.remove(id),
				["/Piyo.swift"],
			],
		] as const) {
			test(`${what} is not forgotten`, async () => {
				const { manager, seen, files, ids, processes } = createManager();
				await manager.show("/Hoge.swift", iPhone);
				await manager.show("/Piyo.swift", iPhone);
				const [hoge] = ids();
				server.beforeAnswer = async () => {
					server.beforeAnswer = async () => {};
					await new Promise((resolve) => setTimeout(resolve, 20)); // for the event
					act(manager, hoge);
				};
				processes[0].stdout.write(server.hello);
				await waitFor(
					"axe",
					() =>
						server.previews.map((p) => p.file).join() === expected.join() &&
						ids().every((id) => !/new/.test(id)) &&
						files().join() === expected.join(),
				);
				assert.ok(!seen.hadTwins);
			});
		}
	});

	suite("while the executable is being looked for", () => {
		// This takes minutes when the user has to install axe first.
		function createWaiting() {
			const callers: ((path: string) => void)[] = [];
			const created = createManager({
				resolveExecutablePath: () =>
					new Promise((resolve) => callers.push(resolve)),
			});
			const find = () => {
				for (const resolve of callers) resolve("/opt/my tools/axe");
			};
			return { ...created, find };
		}

		test("more previews share the process", async () => {
			const { manager, find, spawned } = createWaiting();
			const shown = [
				manager.show("/Hoge.swift", iPhone),
				manager.show("/Fuga.swift", iPhone),
			];
			find();
			await Promise.all(shown);
			assert.deepStrictEqual(
				spawned.map((s) => s.command),
				["/opt/my tools/axe"],
			);
		});

		for (const [name, stop] of [
			["stop", (manager: PreviewManager) => manager.stop()],
			["dispose", (manager: PreviewManager) => manager.dispose()],
			[
				"closing the card",
				(manager: PreviewManager) => manager.remove(manager.previews[0].id),
			],
		] as const) {
			test(`${name} keeps the process from starting`, async () => {
				const { manager, find, processes } = createWaiting();
				const shown = manager.show("/Hoge.swift", iPhone);
				stop(manager);
				find();
				await shown;
				assert.strictEqual(processes.length, 0);
			});
		}
	});

	test("the caller learns that there is no executable, and can try again", async () => {
		let isInstalled = false;
		const { manager, files, processes } = createManager({
			resolveExecutablePath: async () => {
				if (!isInstalled) throw new Error("not available");
				return "axe";
			},
		});
		await assert.rejects(manager.show("/Hoge.swift", iPhone), /not available/);
		assert.strictEqual(manager.isRunning, false);
		assert.deepStrictEqual(files(), []);

		isInstalled = true;
		await manager.show("/Hoge.swift", iPhone);
		assert.strictEqual(processes.length, 1);
	});

	test("ignores the user while nothing runs", () => {
		const { manager, processes } = createManager();
		manager.next("1");
		manager.sendInput("1", { text: { value: "x" } });
		manager.stop();
		assert.strictEqual(processes.length, 0);
	});

	suite("a request that axe refuses", () => {
		test("is an error for the user, and leaves no card", async () => {
			const { manager, files, processes } = createManager();
			server.refusal = { status: 400, error: "/Hoge.swift is no Swift file" };
			await manager.show("/Hoge.swift", iPhone);
			processes[0].stdout.write(server.hello);
			await waitFor("the error", () => host.questions.length);
			assert.match(host.questions[0].text, /\/Hoge.swift is no Swift file/);
			assert.deepStrictEqual(files(), []);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
		});

		test("does not bother the user if the preview has just ended", async () => {
			const { manager, seen } = await createRunning();
			server.refusal = { status: 409, error: "the preview has stopped" };
			manager.sendInput("1", { touchDown: { x: 0, y: 0 } });
			await waitFor("the error", () => /has stopped/.test(seen.output));
			assert.deepStrictEqual(host.questions, []);
		});

		test("does not keep later ones from axe", async () => {
			const { manager } = await createRunning();
			server.refusal = { status: 500, error: "oh no" };
			manager.rebuild("1");
			await waitFor("the error", () => host.questions.length);
			server.refusal = undefined;
			server.take();
			manager.rebuild("1");
			await waitFor("the request", () => server.requests.length);
		});
	});

	suite("the output of axe", () => {
		test("is for the output channel", async () => {
			const { processes, seen } = await createRunning();
			const bytes = Buffer.from("/src/画面.swift");
			for (const stream of ["stdout", "stderr"] as const) {
				processes[0][stream].write(bytes.subarray(0, 7)); // inside a character
				await settle();
				processes[0][stream].write(bytes.subarray(7));
				processes[0][stream].write("\n");
				await settle();
			}
			assert.strictEqual(seen.output.match(/画面/g)?.length, 2);
		});

		test("tells where the server is, in any number of pieces", async () => {
			const { manager, processes, ids } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			processes[0].stdout.write(server.hello.slice(0, 20));
			await settle();
			processes[0].stdout.write(server.hello.slice(20));
			await waitFor("axe", () => ids()[0] === "1");
			assert.deepStrictEqual(
				[...server.listeners.values()],
				["?owner=true"],
				"axe ends if VS Code crashes",
			);
			assert.deepStrictEqual(host.questions, []);
		});

		test("shows that the CLI is too old", async () => {
			const { manager, processes, seen, files } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			processes[0].stdout.write(
				'{"streamId":"","hello":{"protocolVersion":1}}\n',
			);
			await waitFor("the error", () => host.questions.length);
			assert.match(host.questions[0].text, /older .* update the CLI/);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			assert.strictEqual(seen.status, "error");
			assert.deepStrictEqual(files(), []);
			processes[0].exit(0);
			assert.strictEqual(host.questions.length, 1);
		});

		test("warns about a newer CLI, and goes on", async () => {
			const { manager, processes, ids } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			processes[0].stdout.write(
				server.hello.replace('"protocolVersion":2', '"protocolVersion":3'),
			);
			await waitFor("axe", () => ids()[0] === "1");
			assert.match(host.questions[0].text, /protocol version \(3\)/);
		});
	});

	suite("the end of axe", () => {
		const failures: [string, RegExp, (process: FakeProcess) => void][] = [
			["an exit code", /code 2/, (process) => process.exit(2)],
			["a crash", /SIGSEGV/, (process) => process.exit(null, "SIGSEGV")],
			[
				"an end without a reason",
				/exited with code 0/,
				(process) => process.exit(0),
			],
			[
				"an executable that does not start",
				/spawn axe ENOENT/,
				(process) => {
					process.pid = undefined;
					process.emit("error", new Error("spawn axe ENOENT")); // No exit follows.
				},
			],
		];
		for (const [name, message, fail] of failures) {
			test(`the user learns about ${name}, and can start again`, async () => {
				const { manager, processes, seen, files } = createManager();
				await manager.show("/Hoge.swift", iPhone);
				fail(processes[0]);
				assert.strictEqual(seen.status, "error");
				assert.match(host.questions[0].text, message);
				assert.match(seen.output, message);
				assert.strictEqual(manager.isRunning, false);
				assert.deepStrictEqual(files(), []);

				await manager.show("/Hoge.swift", iPhone);
				assert.strictEqual(processes.length, 2);
			});
		}

		test("a process whose connection is lost does not stay", async () => {
			const { processes } = await createRunning();
			for (const connection of server.listeners.keys()) connection.destroy();
			await waitFor("the signal", () => processes[0].signals.length);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
		});

		test("an old process does not disturb the next one", async () => {
			const { manager, processes, seen, files } = createManager();
			await manager.show("/Hoge.swift", iPhone);
			processes[0].stdout.write(server.hello.slice(0, 20));
			manager.stop();
			await manager.show("/Fuga.swift", iPhone);
			processes[0].stdout.write(server.hello.slice(20));
			processes[0].exit(1);
			await settle();
			assert.strictEqual(seen.status, "Fuga.swift");
			assert.strictEqual(manager.isRunning, true);
			assert.deepStrictEqual(files(), ["/Fuga.swift"]);
			assert.deepStrictEqual(server.requests, []);
		});

		for (const stop of ["stop", "dispose"] as const) {
			test(`${stop} leaves no process behind`, async () => {
				const { manager, processes } = await createRunning();
				mock.timers.enable({ apis: ["setTimeout"] });
				try {
					manager[stop]();
					assert.strictEqual(manager.isRunning, false);
					mock.timers.tick(30_000); // axe may still be shutting down simulators
					assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
					mock.timers.tick(60_000);
					assert.deepStrictEqual(processes[0].signals, ["SIGTERM", "SIGKILL"]);
				} finally {
					mock.timers.reset();
				}
			});
		}

		test("a process that has ended is not killed", async () => {
			const { manager, processes } = await createRunning();
			mock.timers.enable({ apis: ["setTimeout"] });
			try {
				manager.stop();
				processes[0].exit(0);
				mock.timers.tick(90_000);
				assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			} finally {
				mock.timers.reset();
			}
		});
	});
});
