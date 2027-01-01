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
