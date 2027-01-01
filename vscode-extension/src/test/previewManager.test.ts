import * as assert from "node:assert";
import { EventEmitter } from "node:events";
import { PassThrough } from "node:stream";
import { mock } from "node:test";
import type { AxeConfig } from "../config";
import { PreviewManager, type PreviewManagerDeps } from "../previewManager";

/** Behaves like a ChildProcess of Node. It runs until the test calls exit(). */
class FakeProcess extends EventEmitter {
	pid: number | undefined = 1;
	signals: string[] = [];
	stdin = new PassThrough();
	stdout = new PassThrough();
	stderr = new PassThrough();

	kill(signal = "SIGTERM"): boolean {
		this.signals.push(signal);
		return true;
	}

	exit(code: number | null, signal: string | null = null): void {
		this.emit("exit", code, signal);
	}

	commands(): unknown[] {
		const lines = String(this.stdin.read() ?? "").split("\n");
		assert.strictEqual(lines.pop(), "", "a command ends with a newline");
		return lines.map((line) => JSON.parse(line));
	}
}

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

function createManager(deps?: PreviewManagerDeps) {
	const processes: FakeProcess[] = [];
	const spawned: { command: string; args: string[] }[] = [];
	const seen = {
		output: "",
		status: "",
		lines: [] as string[],
		stops: [] as unknown[],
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
				processes.push(new FakeProcess());
				return processes[processes.length - 1];
			},
			getConfig: () => config,
			onStdoutLine: (line) => seen.lines.push(line),
			onPreviewStop: (failure) => seen.stops.push(failure),
			...deps,
		},
	);
	const add = (streamId: string) =>
		manager.addStream(streamId, `/src/${streamId}.swift`, "type", "runtime");
	return { manager, add, processes, spawned, seen };
}

const added = (streamId: string) => ({
	streamId,
	addStream: {
		file: `/src/${streamId}.swift`,
		deviceType: "type",
		runtime: "runtime",
	},
});
const removed = (streamId: string) => ({ streamId, removeStream: {} });
const settle = () => new Promise((resolve) => setImmediate(resolve));

suite("PreviewManager", () => {
	setup(() => mock.timers.enable({ apis: ["setTimeout"] }));
	teardown(() => mock.timers.reset());

	test("one process serves all streams", async () => {
		const { add, processes, spawned, seen } = createManager();

		await add("a");
		await add("b");
		await add("b");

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
		assert.deepStrictEqual(processes[0].commands(), [added("a"), added("b")]);
		assert.strictEqual(seen.status, "b.swift");
	});

	test("runs the executable that the resolver finds", async () => {
		const { add, spawned } = createManager({
			resolveExecutablePath: async () => "/opt/my tools/axe",
		});
		await add("a");
		assert.strictEqual(spawned[0].command, "/opt/my tools/axe");
	});

	test("the caller learns that there is no executable, and can try again", async () => {
		let isInstalled = false;
		const { manager, add, processes } = createManager({
			resolveExecutablePath: async () => {
				if (!isInstalled) throw new Error("not available");
				return "axe";
			},
		});
		await assert.rejects(add("a"), /not available/);
		assert.strictEqual(manager.isRunning, false);

		isInstalled = true;
		await add("a");
		assert.deepStrictEqual(processes[0].commands(), [added("a")]);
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
				for (const resolve of callers) resolve("axe");
			};
			return { ...created, find };
		}

		test("more streams share the process", async () => {
			const { add, find, processes } = createWaiting();
			const streams = [add("a"), add("b")];
			find();
			await Promise.all(streams);
			assert.strictEqual(processes.length, 1);
			assert.deepStrictEqual(processes[0].commands(), [added("a"), added("b")]);
		});

		for (const stop of ["stopPreview", "dispose"] as const) {
			test(`${stop} keeps the process from starting`, async () => {
				const { manager, add, find, processes } = createWaiting();
				const stream = add("a");
				manager[stop]();
				find();
				await stream;
				assert.strictEqual(processes.length, 0);
			});
		}

		test("a removed stream does not start", async () => {
			const { manager, add, find, processes } = createWaiting();
			const streams = [add("a"), add("b")];
			manager.removeStream("a");
			find();
			await Promise.all(streams);
			assert.deepStrictEqual(processes[0].commands(), [added("b")]);
		});
	});

	test("the process ends with the last stream", async () => {
		const { manager, add, processes, seen } = createManager();
		await add("a");
		await add("b");
		processes[0].commands();

		manager.removeStream("unknown");
		manager.removeStream("a");
		assert.deepStrictEqual(processes[0].commands(), [removed("a")]);
		assert.deepStrictEqual(processes[0].signals, []);

		manager.removeStream("b");
		assert.deepStrictEqual(processes[0].commands(), [removed("b")]);
		assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
		assert.strictEqual(seen.status, "");
		assert.deepStrictEqual(seen.stops, [undefined]);
	});

	test("replaces all streams without a new process", async () => {
		const { manager, add, processes } = createManager();
		await add("a");
		await add("b");
		processes[0].commands();

		await manager.replaceAllStreams("c", "/src/c.swift", "type", "runtime");

		assert.strictEqual(processes.length, 1);
		assert.deepStrictEqual(processes[0].signals, []);
		assert.deepStrictEqual(processes[0].commands(), [
			removed("a"),
			removed("b"),
			added("c"),
		]);
	});

	test("sends commands and input of the user to the stream", async () => {
		const { manager, add, processes } = createManager();
		await add("a");
		processes[0].commands();
		const streamId = "a";

		manager.nextPreview(streamId);
		manager.forceRebuild(streamId);
		manager.sendInput({ type: "touchDown", streamId, x: 0.1, y: 0.2 });
		manager.sendInput({ type: "touchMove", streamId, x: 0.3, y: 0.4 });
		manager.sendInput({ type: "touchUp", streamId, x: 0.5, y: 0.6 });
		manager.sendInput({ type: "text", streamId, value: "あ" });

		assert.deepStrictEqual(processes[0].commands(), [
			{ streamId, nextPreview: {} },
			{ streamId, forceRebuild: {} },
			{ streamId, input: { touchDown: { x: 0.1, y: 0.2 } } },
			{ streamId, input: { touchMove: { x: 0.3, y: 0.4 } } },
			{ streamId, input: { touchUp: { x: 0.5, y: 0.6 } } },
			{ streamId, input: { text: { value: "あ" } } },
		]);
	});

	test("ignores commands while nothing runs", () => {
		const { manager, processes } = createManager();
		manager.nextPreview("a");
		manager.sendInput({ type: "text", streamId: "a", value: "x" });
		manager.stopPreview();
		assert.strictEqual(processes.length, 0);
	});

	test("reports whole lines, and shows stderr in the output", async () => {
		const { add, processes, seen } = createManager();
		await add("a");

		processes[0].stdout.write("first\nsec");
		processes[0].stderr.write("building");
		await settle();
		assert.deepStrictEqual(seen.lines, ["first"]);
		assert.match(seen.output, /building/);

		processes[0].stdout.write("ond\nthird\n");
		await settle();
		assert.deepStrictEqual(seen.lines, ["first", "second", "third"]);
	});

	test("output split inside a character stays intact", async () => {
		const { add, processes, seen } = createManager();
		await add("a");
		for (const stream of ["stdout", "stderr"] as const) {
			const bytes = Buffer.from("/src/画面.swift\n");
			processes[0][stream].write(bytes.subarray(0, 7));
			await settle();
			processes[0][stream].write(bytes.subarray(7));
			await settle();
		}
		assert.deepStrictEqual(seen.lines, ["/src/画面.swift"]);
		assert.match(seen.output, /画面/);
	});

	test("the rest of an old process does not end up in the lines of the next one", async () => {
		const { manager, add, processes, seen } = createManager();
		await add("a");
		processes[0].stdout.write("half a li");
		await settle();
		manager.stopPreview();
		await add("b");
		processes[1].stdout.write("whole ");
		await settle();
		processes[0].stdout.write("ne\n");
		await settle();
		processes[1].stdout.write("line\n");
		await settle();
		assert.deepStrictEqual(seen.lines, ["half a line", "whole line"]);
	});

	test("starts a new process after the old one has ended", async () => {
		const { manager, add, processes, seen } = createManager();
		await add("a");
		processes[0].exit(0);
		assert.strictEqual(manager.isRunning, false);
		assert.deepStrictEqual(seen.stops, [undefined]);
		assert.strictEqual(seen.status, "");

		await add("a");
		assert.deepStrictEqual(processes[1].commands(), [added("a")]);
	});

	const failures: [string, RegExp, (process: FakeProcess) => void][] = [
		["an exit code", /code 2/, (process) => process.exit(2)],
		["a crash", /SIGSEGV/, (process) => process.exit(null, "SIGSEGV")],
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
			const { manager, add, processes, seen } = createManager();
			await add("a");

			fail(processes[0]);
			assert.strictEqual(seen.status, "error");
			assert.strictEqual(seen.stops.length, 1);
			assert.match(String(seen.stops[0]), message);
			assert.match(seen.output, message);
			assert.strictEqual(manager.isRunning, false);

			await add("a");
			assert.deepStrictEqual(processes[1].commands(), [added("a")]);
		});
	}

	test("an old process does not disturb the next one", async () => {
		const { manager, add, processes, seen } = createManager();
		await add("a");
		manager.stopPreview();
		await add("b");
		processes[0].exit(1);
		assert.strictEqual(seen.status, "b.swift");
		assert.strictEqual(manager.isRunning, true);
		assert.deepStrictEqual(seen.stops, [undefined]);
	});

	for (const stop of ["stopPreview", "dispose"] as const) {
		test(`${stop} leaves no process behind`, async () => {
			const { manager, add, processes, seen } = createManager();
			await add("a");

			manager[stop]();
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			assert.ok(processes[0].stdin.writableEnded, "axe waits for commands");
			assert.strictEqual(manager.isRunning, false);
			assert.deepStrictEqual(seen.stops, [undefined]);

			mock.timers.tick(30_000); // axe may still be shutting down simulators
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
			mock.timers.tick(60_000);
			assert.deepStrictEqual(processes[0].signals, ["SIGTERM", "SIGKILL"]);
		});
	}

	test("does not kill a process that has ended", async () => {
		const { manager, add, processes } = createManager();
		await add("a");
		manager.stopPreview();
		processes[0].exit(0);
		mock.timers.tick(90_000);
		assert.deepStrictEqual(processes[0].signals, ["SIGTERM"]);
	});
});
