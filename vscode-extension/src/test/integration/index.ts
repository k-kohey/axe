import * as path from "node:path";
import Mocha from "mocha";

export async function run(): Promise<void> {
	const mocha = new Mocha({ ui: "tdd", color: true, timeout: 20_000 });
	mocha.addFile(path.join(__dirname, "extension.test.js"));
	const failures = await new Promise((resolve) => mocha.run(resolve));
	if (failures) {
		throw new Error(`${failures} test(s) failed.`);
	}
}
