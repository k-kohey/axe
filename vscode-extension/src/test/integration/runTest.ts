import { once } from "node:events";
import { type AddressInfo, createServer } from "node:net";
import * as path from "node:path";
import { runTests } from "@vscode/test-electron";

async function freePort(): Promise<number> {
	const server = createServer().listen(0, "127.0.0.1");
	await once(server, "listening");
	const { port } = server.address() as AddressInfo;
	server.close();
	await once(server, "close");
	return port;
}

async function main() {
	const extensionDevelopmentPath = path.resolve(__dirname, "../../../");
	const extensionTestsPath = path.resolve(__dirname, "./index");

	const port = `${await freePort()}`;
	await runTests({
		extensionDevelopmentPath,
		extensionTestsPath,
		launchArgs: [`--remote-debugging-port=${port}`],
		extensionTestsEnv: { AXE_TEST_DEBUGGING_PORT: port }, // for clickIntoPanel
	});
}

main().catch((err) => {
	console.error("Failed to run tests:", err);
	process.exit(1);
});
