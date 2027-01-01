import * as assert from "node:assert";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { checkCliVersion } from "../versionCheck";
import { host } from "./fakeVscode";
import { waitFor } from "./waitFor";

suite("checkCliVersion", () => {
	setup(() => host.reset());

	/** Returns the warning for a CLI with this version, if there is one. */
	async function check(cliVersion: string, minVersion = "1.10.2") {
		void checkCliVersion("axe", {
			queryCliVersion: async () => cliVersion,
			minVersion,
		});
		await new Promise((resolve) => setImmediate(resolve));
		return host.questions.pop();
	}

	for (const version of ["0.99.99", "1.9.9", "1.10.1"]) {
		test(`warns about ${version}`, async () => {
			assert.match((await check(version))?.text ?? "", /older/);
		});
	}
	for (const version of ["1.10.2", "1.10.10", "1.11.0", "2.0.0"]) {
		test(`accepts ${version}`, async () => {
			assert.strictEqual(await check(version), undefined);
		});
	}

	test("accepts everything in a development build", async () => {
		assert.strictEqual(await check("0.0.0", "0.0.0"), undefined);
	});

	test("installs axe only if the user wants to", async () => {
		for (const [choice, terminals] of [
			[undefined, 0],
			["Run Install Script", 1],
		] as const) {
			(await check("1.0.0"))?.answer(choice);
			await new Promise((resolve) => setImmediate(resolve));
			assert.strictEqual(host.terminals.length, terminals);
		}
	});

	test("asks the executable, and stays silent if it does not know", async () => {
		const directory = fs.mkdtempSync(path.join(os.tmpdir(), "my tools "));
		const executable = path.join(directory, "axe");
		const script = '#!/bin/sh\n[ "$1" = --version ] && cat "$0.version"';
		fs.writeFileSync(executable, script, { mode: 0o755 });
		try {
			for (const [output, warnings] of [
				["axe version v1.2.3", 1],
				["axe version dev", 0],
			] as const) {
				host.reset();
				fs.writeFileSync(`${executable}.version`, output);
				let isDone = false;
				void checkCliVersion(executable, { minVersion: "1.3.0" }).then(() => {
					isDone = true;
				});
				await waitFor("the check", () => isDone || host.questions.length > 0);
				assert.strictEqual(host.questions.length, warnings, output);
			}
			await checkCliVersion("/missing/axe", { minVersion: "1.3.0" });
		} finally {
			fs.rmSync(directory, { recursive: true });
		}
	});
});
