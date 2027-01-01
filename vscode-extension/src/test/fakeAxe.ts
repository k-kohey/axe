import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";

// Like the real one, "serve" does not end on SIGTERM while stdin is open.
const script = `#!/bin/sh
case "$*" in
"preview simulator list --available --json") cat "$0.devices" ;;
"preview serve"*)
	trap '' TERM
	cat > "$0.commands"
	touch "$0.ended"
	;;
*) exit 64 ;;
esac
`;

export const fakeDevices = [
	{
		identifier: "type.iPhone",
		name: "iPhone",
		runtimes: [{ identifier: "runtime.iOS", name: "iOS" }],
	},
];

/** An executable that stands in for the axe CLI, in a folder with a space in its name. */
export class FakeAxe {
	private readonly directory = fs.mkdtempSync(
		path.join(os.tmpdir(), "fake axe "),
	);
	readonly path = path.join(this.directory, "axe");

	constructor() {
		fs.writeFileSync(this.path, script, { mode: 0o755 });
		this.setDevices(JSON.stringify(fakeDevices));
	}

	/** Sets the output of "axe preview simulator list". */
	setDevices(json: string): void {
		fs.writeFileSync(`${this.path}.devices`, json);
	}

	/** The commands that "axe preview serve" has received. */
	commands(): Record<string, unknown>[] {
		const file = `${this.path}.commands`;
		if (!fs.existsSync(file)) return [];
		const lines = fs.readFileSync(file, "utf-8").split("\n").slice(0, -1);
		return lines.map((line) => JSON.parse(line));
	}

	get ended(): boolean {
		return fs.existsSync(`${this.path}.ended`);
	}

	remove(): void {
		fs.rmSync(this.directory, { recursive: true });
	}
}
