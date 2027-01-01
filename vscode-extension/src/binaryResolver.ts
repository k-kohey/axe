import { execFile } from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import * as vscode from "vscode";
import { runInstallScript } from "./installScript";
import { checkCliVersion, type VersionCheckDeps } from "./versionCheck";

export interface BinaryResolverDeps {
	which?: (command: string) => Promise<string | null>;
	versionCheck?: VersionCheckDeps;
}

function defaultWhich(command: string): Promise<string | null> {
	return new Promise((resolve) => {
		execFile("which", [command], (err, stdout) => {
			if (!err) {
				const p = stdout.trim();
				if (p) {
					resolve(p);
					return;
				}
			}
			// Fallback: check the default install location of install.sh.
			// `which` uses the Node.js process PATH which may not include it.
			const fallbackPath = path.join(os.homedir(), ".local", "bin", command);
			fs.access(fallbackPath, fs.constants.X_OK, (accessErr) => {
				resolve(accessErr ? null : fallbackPath);
			});
		});
	});
}

function waitForTerminalClose(terminal: vscode.Terminal): Promise<void> {
	return new Promise((resolve) => {
		const disposable = vscode.window.onDidCloseTerminal((t) => {
			if (t === terminal) {
				disposable.dispose();
				resolve();
			}
		});
	});
}

/** Interval (ms) between install-retry attempts. */
const INSTALL_RETRY_INTERVAL_MS = 90 * 1000; // 1.5 minutes
/** Maximum number of times to retry `which` after running the install script. */
const MAX_INSTALL_RETRIES = 3;

/**
 * Thrown when the user has initiated an action (install / configure) that
 * will eventually provide the binary.  Callers should silently swallow
 * this error instead of showing an error dialog.
 */
export class UserActionPendingError extends Error {
	constructor(message: string) {
		super(message);
		this.name = "UserActionPendingError";
	}
}

export class BinaryResolver {
	private cachedPath: string | null = null;
	private inflightResolve: Promise<string> | null = null;
	private cacheEpoch = 0;
	private readonly deps: Required<BinaryResolverDeps>;

	constructor(deps?: BinaryResolverDeps) {
		this.deps = {
			which: deps?.which ?? defaultWhich,
			versionCheck: deps?.versionCheck ?? {},
		};
	}

	async resolve(): Promise<string> {
		if (this.cachedPath) return this.cachedPath;
		// Concurrent callers share the same inflight promise instead of
		// triggering a second install prompt or PATH lookup.
		if (this.inflightResolve) return this.inflightResolve;

		const epochAtStart = this.cacheEpoch;
		const run = this.doResolve();
		this.inflightResolve = run;
		try {
			const resolved = await run;
			// Only update cache if clearCache() was not called during resolution
			if (this.cacheEpoch === epochAtStart) {
				this.cachedPath = resolved;
			}
			return resolved;
		} finally {
			// Only clear inflight if it's still our promise (clearCache may have reset it)
			if (this.inflightResolve === run) {
				this.inflightResolve = null;
			}
		}
	}

	clearCache(): void {
		this.cacheEpoch++;
		this.cachedPath = null;
		this.inflightResolve = null;
	}

	private async doResolve(): Promise<string> {
		// 1. Check explicit setting
		const cfg = vscode.workspace.getConfiguration("axe");
		const configured = cfg.get<string>("executablePath") || "axe";
		if (configured !== "axe") {
			// Fire-and-forget: version check runs in the background so it never
			// blocks binary resolution. Warnings are shown asynchronously.
			checkCliVersion(configured, this.deps.versionCheck);
			return configured;
		}

		// 2. Check PATH via `which`
		const whichPath = await this.deps.which("axe");
		if (whichPath) {
			// Fire-and-forget: same rationale as above.
			checkCliVersion(whichPath, this.deps.versionCheck);
			return whichPath;
		}

		// 3. Prompt to install
		const choice = await vscode.window.showInformationMessage(
			"axe CLI was not found. Install it?",
			"Run Install Script",
			"Configure Path",
		);

		if (choice === "Run Install Script") {
			const terminal = runInstallScript();
			const terminalClosed = waitForTerminalClose(terminal);

			// Retry `which` up to MAX_INSTALL_RETRIES times, waiting
			// INSTALL_RETRY_INTERVAL_MS between each attempt. If the terminal
			// closes early the interval resolves immediately on subsequent iterations.
			for (let i = 0; i < MAX_INSTALL_RETRIES; i++) {
				let timer: NodeJS.Timeout | undefined;
				await Promise.race([
					terminalClosed,
					new Promise<void>((r) => {
						timer = setTimeout(r, INSTALL_RETRY_INTERVAL_MS);
					}),
				]);
				clearTimeout(timer);

				const retryPath = await this.deps.which("axe");
				if (retryPath) {
					checkCliVersion(retryPath, this.deps.versionCheck);
					return retryPath;
				}
			}

			throw new Error(
				"axe CLI was not found after installation. " +
					"Ensure ~/.local/bin is in your PATH, or set axe.executablePath in settings.",
			);
		}

		if (choice === "Configure Path") {
			await vscode.commands.executeCommand(
				"workbench.action.openSettings",
				"axe.executablePath",
			);
			throw new UserActionPendingError("axe binary not available");
		}

		throw new Error("axe binary not available");
	}
}
