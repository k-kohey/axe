import * as vscode from "vscode";

export interface AxeConfig {
	executablePath: string;
	project: string;
	workspace: string;
	scheme: string;
	configuration: string;
	maxThunkFiles: number;
	preThunkDepth: number;
	additionalArgs: string[];
}

export function getConfig(): AxeConfig {
	const cfg = vscode.workspace.getConfiguration("axe");
	return {
		executablePath: cfg.get<string>("executablePath", "axe"),
		project: cfg.get<string>("project", ""),
		workspace: cfg.get<string>("workspace", ""),
		scheme: cfg.get<string>("scheme", ""),
		configuration: cfg.get<string>("configuration", ""),
		maxThunkFiles: cfg.get<number>("maxThunkFiles", 32),
		preThunkDepth: cfg.get<number>("preThunkDepth", 0),
		additionalArgs: cfg.get<string[]>("additionalArgs", []),
	};
}

/**
 * Build CLI arguments for axe preview serve.
 * Files and devices are not among them: PreviewManager asks for each preview over HTTP.
 */
export function buildArgs(config: AxeConfig): string[] {
	const args = ["preview", "serve"];

	if (config.project) {
		args.push("--project", config.project);
	}
	if (config.workspace) {
		args.push("--workspace", config.workspace);
	}
	if (config.scheme) {
		args.push("--scheme", config.scheme);
	}
	if (config.configuration) {
		args.push("--configuration", config.configuration);
	}
	if (config.maxThunkFiles !== 32) {
		args.push("--max-thunk-files", String(config.maxThunkFiles));
	}
	if (config.preThunkDepth !== 0) {
		args.push("--pre-thunk-depth", String(config.preThunkDepth));
	}
	args.push(...config.additionalArgs);

	return args;
}
