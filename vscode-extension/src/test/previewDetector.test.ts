import * as assert from "node:assert";
import type * as vscode from "vscode";
import { containsPreview } from "../previewDetector";

suite("containsPreview", () => {
	const cases: [boolean, string][] = [
		[true, "import SwiftUI\n\n#Preview {\n}"],
		[true, '#Preview("Landscape") {\n}'],
		[true, "#if DEBUG\n  #Preview {\n}\n#endif"],
		[false, "struct HogeView: View {}"],
		[false, "// #Preview {\n}"],
		[false, "#PreviewProvider {}"],
	];
	for (const [expected, text] of cases) {
		test(`${expected} for ${JSON.stringify(text)}`, () => {
			const document = { getText: () => text } as vscode.TextDocument;
			assert.strictEqual(containsPreview(document), expected);
		});
	}
});
