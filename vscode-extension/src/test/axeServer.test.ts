import * as assert from "node:assert";
import { mock } from "node:test";
import { AxeServer } from "../axeServer";
import type { Preview } from "../generated/preview";
import { FakeProcess } from "./fakeProcess";
import { FakeServer } from "./fakeServer";
import { host } from "./fakeVscode";
import { waitFor } from "./waitFor";

const settle = () => new Promise((resolve) => setImmediate(resolve));

suite("AxeServer", () => {
	let server: FakeServer;
	let process: FakeProcess;
	let seen: { output: string; failures: string[]; previews?: Preview[] };
	let axe: AxeServer;

	setup(async () => {
		host.reset();
		server = new FakeServer();
		await server.start();
		process = new FakeProcess();
		seen = { output: "", failures: [] };
		const write = (text: string) => {
			seen.output += text;
		};
		axe = new AxeServer(
			process,
			{ append: write, appendLine: write },
			{
				onPreviews: (previews) => {
					seen.previews = previews;
				},
				onEnd: (failure) => seen.failures.push(failure),
			},
		);
	});
	teardown(() => {
		server.stop();
		process.exit(0); // Otherwise the timer that kills it keeps the test run from ending.
	});

	/** axe tells where its server is. */
	async function greet(): Promise<void> {
		process.stdout.write(server.hello);
		await waitFor("the previews", () => seen.previews);
	}

	test("tells what axe reports, with characters of more than one byte", async () => {
		await greet();
		await axe.request("POST", "previews", { file: "/Hoge.swift" });
		server.change("1", { diagnostic: "画面".repeat(1e5) });
		await waitFor("the state", () => seen.previews?.[0]?.diagnostic);
		assert.strictEqual(seen.previews?.[0].diagnostic, "画面".repeat(1e5));
		server.send("something new", {});
		server.previews = [];
		server.sendPreviews();
		await waitFor("the next state", () => seen.previews?.length === 0);
	});

	test("returns the answer, or why axe refuses a request", async () => {
		const answer = axe.request("POST", "previews", { file: "/Hoge.swift" });
		await greet(); // the request waits for that
		assert.strictEqual(((await answer) as Preview).file, "/Hoge.swift");
		assert.strictEqual(await axe.request("DELETE", "previews/1"), undefined);
		await assert.rejects(axe.request("DELETE", "previews/1"), {
			status: 404,
			message: "there is no such preview",
		});
	});

	suite("the output of axe", () => {
		test("is for the output channel", async () => {
			const bytes = Buffer.from("/src/画面.swift");
			for (const stream of ["stdout", "stderr"] as const) {
				process[stream].write(bytes.subarray(0, 7)); // inside a character
				await settle();
				process[stream].write(bytes.subarray(7));
				process[stream].write("\n");
				await settle();
			}
			assert.strictEqual(seen.output.match(/画面/g)?.length, 2);
		});

		test("tells where the server is, in any number of pieces", async () => {
			process.stdout.write(server.hello.slice(0, 20));
			await settle();
			process.stdout.write(server.hello.slice(20));
			assert.strictEqual(await axe.url, server.url);
			await waitFor("the previews", () => seen.previews);
			assert.deepStrictEqual(
				[...server.listeners.values()],
				["?owner=true&frames=none"],
				"axe ends if VS Code crashes, and sends no pictures",
			);
			assert.deepStrictEqual(host.questions, []);
		});

		test("shows that the CLI is too old", async () => {
			process.stdout.write('{"streamId":"","hello":{"protocolVersion":1}}\n');
			await assert.rejects(axe.url, /older .* update the CLI/);
			assert.strictEqual(seen.failures.length, 1);
			assert.deepStrictEqual(process.signals, ["SIGTERM"]);
			process.exit(0);
			assert.strictEqual(seen.failures.length, 1);
		});

		test("warns about a newer CLI, and goes on", async () => {
			process.stdout.write(
				server.hello.replace('"protocolVersion":2', '"protocolVersion":3'),
			);
			await waitFor("the previews", () => seen.previews);
			assert.match(host.questions[0].text, /protocol version \(3\)/);
		});
	});

	suite("the end of axe", () => {
		const failures: [string, RegExp, () => void][] = [
			["an exit code", /code 2/, () => process.exit(2)],
			["a crash", /SIGSEGV/, () => process.exit(null, "SIGSEGV")],
			["no reason", /exited with code 0/, () => process.exit(0)],
			[
				"an executable that does not start",
				/spawn axe ENOENT/,
				() => {
					process.pid = undefined;
					process.emit("error", new Error("spawn axe ENOENT")); // No exit follows.
				},
			],
		];
		for (const [name, message, fail] of failures) {
			test(`with ${name} reaches the listener`, async () => {
				fail();
				assert.strictEqual(seen.failures.length, 1);
				assert.match(seen.failures[0], message);
				assert.match(seen.output, message);
				await assert.rejects(axe.request("POST", "previews"), message);
			});
		}

		test("follows a lost connection", async () => {
			await greet();
			for (const connection of server.listeners.keys()) connection.destroy();
			await waitFor("the signal", () => process.signals.length);
			assert.deepStrictEqual(process.signals, ["SIGTERM"]);
		});

		test("on purpose gives it time, and is no failure", () => {
			mock.timers.enable({ apis: ["setTimeout"] });
			try {
				axe.stop();
				axe.stop();
				mock.timers.tick(30_000); // axe may still be shutting down simulators
				assert.deepStrictEqual(process.signals, ["SIGTERM"]);
				mock.timers.tick(60_000);
				assert.deepStrictEqual(process.signals, ["SIGTERM", "SIGKILL"]);
				process.exit(null, "SIGKILL");
				assert.deepStrictEqual(seen.failures, []);
			} finally {
				mock.timers.reset();
			}
		});

		test("in time keeps it from being killed", () => {
			mock.timers.enable({ apis: ["setTimeout"] });
			try {
				axe.stop();
				process.exit(0);
				mock.timers.tick(90_000);
				assert.deepStrictEqual(process.signals, ["SIGTERM"]);
			} finally {
				mock.timers.reset();
			}
		});

		test("while it starts leaves no connection", async () => {
			axe.stop();
			process.stdout.write(server.hello);
			await settle();
			assert.strictEqual(server.listeners.size, 0);
			await assert.rejects(axe.url, /was stopped/);
		});
	});
});
