import * as assert from "node:assert";
import { execAxe } from "../simulatorPicker";

suite("execAxe", () => {
	const sh = (script: string, ...args: string[]) =>
		execAxe("/bin/sh", ["-c", script, "sh", ...args], "/usr/bin");

	test("passes arguments and folder, and returns the output", async () => {
		assert.strictEqual(
			await sh('pwd; for a in "$@"; do echo "<$a>"; done', "a b", "$HOME"),
			"/usr/bin\n<a b>\n<$HOME>",
		);
	});

	test("returns all of a long output", async () => {
		// The background process still writes when the command itself has ended.
		const output = await sh("(sleep 0.02; yes 画面 | head -n 50000) &");
		assert.strictEqual(output, Array(50000).fill("画面").join("\n"));
	});

	test("a failure comes with the message of the command", async () => {
		await assert.rejects(
			sh("echo 'Xcode is missing' >&2; exit 3"),
			/Xcode is missing/,
		);
	});
});
