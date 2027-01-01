import { registerHooks } from "node:module";
import * as path from "node:path";
import { pathToFileURL } from "node:url";

const fake = pathToFileURL(path.join(__dirname, "fakeVscode.js")).href;

registerHooks({
	resolve: (specifier, context, next) =>
		specifier === "vscode"
			? { url: fake, format: "commonjs", shortCircuit: true }
			: next(specifier, context),
});

// VS Code only logs these, so the user would wait for something that never happens.
process.on("unhandledRejection", (reason) => {
	throw reason;
});
