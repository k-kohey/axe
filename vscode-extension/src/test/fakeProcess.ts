import * as assert from "node:assert";
import { EventEmitter } from "node:events";
import { PassThrough } from "node:stream";

/** Behaves like a ChildProcess of Node. It runs until the test calls exit(). */
export class FakeProcess extends EventEmitter {
	pid: number | undefined = 1;
	signals: string[] = [];
	stdin = new PassThrough();
	stdout = new PassThrough();
	stderr = new PassThrough();

	kill(signal = "SIGTERM"): boolean {
		this.signals.push(signal);
		return true;
	}

	exit(code: number | null, signal: string | null = null): void {
		this.emit("exit", code, signal);
	}

	/** Returns the commands that arrived since the last call. */
	commands(): Record<string, unknown>[] {
		const lines = String(this.stdin.read() ?? "").split("\n");
		assert.strictEqual(lines.pop(), "", "a command ends with a newline");
		return lines.map((line) => JSON.parse(line));
	}
}
