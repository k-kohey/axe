import * as assert from "node:assert";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { mock } from "node:test";
import { BinaryResolver, UserActionPendingError } from "../binaryResolver";
import { host } from "./fakeVscode";
import { waitFor } from "./waitFor";

suite("BinaryResolver", () => {
	/** What "which axe" finds. */
	let installed: string | null;
	let lookups: number;
	let resolver: BinaryResolver;

	setup(() => {
		host.reset();
		installed = null;
		lookups = 0;
		resolver = new BinaryResolver({
			which: async () => {
				lookups++;
				return installed;
			},
		});
	});

	const settle = () => new Promise((resolve) => setImmediate(resolve));

	async function answer(choice?: string): Promise<void> {
		await settle();
		assert.strictEqual(host.questions.length, 1);
		host.questions.splice(0)[0].answer(choice);
		await settle();
	}

	test("the setting comes before the PATH", async () => {
		installed = "/usr/local/bin/axe";
		host.settings["axe.executablePath"] = "/my tools/axe";
		assert.strictEqual(await resolver.resolve(), "/my tools/axe");
	});

	for (const setting of [undefined, "axe", ""]) {
		test(`looks in the PATH if the setting is ${setting}`, async () => {
			installed = "/usr/local/bin/axe";
			host.settings["axe.executablePath"] = setting;
			assert.strictEqual(await resolver.resolve(), installed);
		});
	}

	test("looks again only after the setting has changed", async () => {
		installed = "/old/axe";
		await resolver.resolve();
		installed = "/new/axe";
		assert.strictEqual(await resolver.resolve(), "/old/axe");

		resolver.clearCache();
		assert.strictEqual(await resolver.resolve(), "/new/axe");
	});

	test("a change of the setting during the lookup counts", async () => {
		installed = "/old/axe";
		const old = resolver.resolve();
		resolver.clearCache();
		assert.strictEqual(await old, "/old/axe");
		installed = "/new/axe";
		assert.strictEqual(await resolver.resolve(), "/new/axe");
	});

	test("several callers share one question and its answer", async () => {
		const callers = [resolver.resolve(), resolver.resolve()];
		const results = Promise.allSettled(callers);
		await answer(undefined);
		for (const { status } of await results) {
			assert.strictEqual(status, "rejected");
		}

		installed = "/usr/local/bin/axe";
		assert.strictEqual(await resolver.resolve(), installed);
	});

	test("warns about an old axe, wherever it was found", async () => {
		const versionCheck = {
			queryCliVersion: async () => "1.0.0",
			minVersion: "1.1.0",
		};
		for (const setting of ["/my tools/axe", undefined]) {
			host.settings["axe.executablePath"] = setting;
			const which = async () => "/usr/local/bin/axe";
			await new BinaryResolver({ which, versionCheck }).resolve();
			await settle();
			assert.match(host.questions.pop()?.text ?? "", /1\.0\.0 is older/);
		}
	});

	test("without an answer the caller gets an error to show", async () => {
		const result = assert.rejects(
			resolver.resolve(),
			(err) => !(err instanceof UserActionPendingError),
		);
		await answer(undefined);
		await result;
	});

	test("Configure Path opens the setting, without an error to show", async () => {
		const result = assert.rejects(resolver.resolve(), UserActionPendingError);
		await answer("Configure Path");
		await result;
		assert.deepStrictEqual(host.executed, [
			["workbench.action.openSettings", "axe.executablePath"],
		]);
	});

	suite("Run Install Script", () => {
		setup(() => mock.timers.enable({ apis: ["setTimeout"] }));
		teardown(() => mock.timers.reset());

		test("continues when the terminal closes", async () => {
			const result = resolver.resolve();
			await answer("Run Install Script");
			assert.strictEqual(lookups, 1);
			const [terminal] = host.terminals;
			assert.ok(terminal.visible);
			assert.match(terminal.sent.join(), /install\.sh \| sh; exit$/);

			installed = "/home/.local/bin/axe";
			terminal.close();
			assert.strictEqual(await result, installed);
		});

		test("finds axe while the terminal stays open", async () => {
			const result = resolver.resolve();
			await answer("Run Install Script");
			mock.timers.tick(90_000);
			await settle();
			assert.strictEqual(lookups, 2);
			installed = "/home/.local/bin/axe";
			mock.timers.tick(90_000);
			assert.strictEqual(await result, installed);
		});

		test("reports an installation that did not work", async () => {
			const result = assert.rejects(
				resolver.resolve(),
				(err) => !(err instanceof UserActionPendingError),
			);
			await answer("Run Install Script");
			host.terminals[0].close();
			await result;
		});
	});

	suite("without a stub", () => {
		const { PATH, HOME } = process.env;
		let home: string;
		setup(() => {
			home = fs.realpathSync(
				fs.mkdtempSync(path.join(os.tmpdir(), "my home ")),
			);
			process.env.HOME = home;
			resolver = new BinaryResolver();
		});
		teardown(() => {
			Object.assign(process.env, { PATH, HOME });
			fs.rmSync(home, { recursive: true });
		});

		function install(directory: string): string {
			const executable = path.join(directory, "axe");
			fs.mkdirSync(directory, { recursive: true });
			fs.writeFileSync(executable, "", { mode: 0o755 });
			return executable;
		}

		test("finds axe in the PATH first, then where install.sh puts it", async () => {
			process.env.PATH = "/usr/bin:/bin";
			const missing = assert.rejects(resolver.resolve());
			await waitFor("the question", () => host.questions.length > 0);
			await answer(undefined);
			await missing;

			const byScript = install(path.join(home, ".local", "bin"));
			assert.strictEqual(await resolver.resolve(), byScript);

			const inPath = install(path.join(home, "other tools"));
			process.env.PATH = `${path.dirname(inPath)}:/usr/bin:/bin`;
			resolver.clearCache();
			assert.strictEqual(await resolver.resolve(), inPath);
		});
	});
});
