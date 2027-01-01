import * as assert from "node:assert";
import { buildArgs, getConfig } from "../config";
import { host } from "./fakeVscode";

const { properties } = require("../../package.json").contributes.configuration;

suite("config", () => {
	setup(() => host.reset());

	test("the defaults are those of the settings page", () => {
		for (const [name, value] of Object.entries(getConfig())) {
			assert.deepStrictEqual(value, properties[`axe.${name}`].default, name);
		}
	});

	test("the CLI uses .axerc for what the user has not set", () => {
		assert.deepStrictEqual(buildArgs(getConfig()), ["preview", "serve"]);
	});

	test("settings become flags", () => {
		Object.assign(host.settings, {
			"axe.executablePath": "/my tools/axe",
			"axe.project": "/my apps/App.xcodeproj",
			"axe.workspace": "/my apps/App.xcworkspace",
			"axe.scheme": "App (Debug)",
			"axe.configuration": "Debug",
			"axe.maxThunkFiles": 0,
			"axe.preThunkDepth": 1,
			"axe.additionalArgs": ["--fresh", "-v"],
		});
		assert.deepStrictEqual(buildArgs(getConfig()), [
			"preview",
			"serve",
			"--project",
			"/my apps/App.xcodeproj",
			"--workspace",
			"/my apps/App.xcworkspace",
			"--scheme",
			"App (Debug)",
			"--configuration",
			"Debug",
			"--max-thunk-files",
			"0",
			"--pre-thunk-depth",
			"1",
			"--fresh",
			"-v",
		]);
	});
});
