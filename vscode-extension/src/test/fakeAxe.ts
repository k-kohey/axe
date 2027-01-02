import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";

// "serve" runs until SIGTERM. FakeServer plays its server.
const script = `#!/bin/sh
case "$*" in
"preview serve"*)
	trap 'touch "$0.ended"; exit' TERM
	cat "$0.hello"
	while :; do sleep 0.1; done
	;;
*) exit 64 ;;
esac
`;

/** An executable that stands in for the axe CLI, in a folder with a space in its name. */
export class FakeAxe {
	private readonly directory = fs.mkdtempSync(
		path.join(os.tmpdir(), "fake axe "),
	);
	readonly path = path.join(this.directory, "axe");

	constructor() {
		fs.writeFileSync(this.path, script, { mode: 0o755 });
	}

	/** Sets the first line of "axe preview serve". */
	setHello(line: string): void {
		fs.writeFileSync(`${this.path}.hello`, line);
	}

	get ended(): boolean {
		return fs.existsSync(`${this.path}.ended`);
	}

	remove(): void {
		fs.rmSync(this.directory, { recursive: true });
	}
}
