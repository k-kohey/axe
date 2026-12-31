package preview

// Tests for the forms of #Preview that thunk generation has to accept. The app has
// already compiled the macro, so a form that fails here is a bug of the support code.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/codegen"
)

func TestPreviewForms(t *testing.T) {
	sdk := simulatorSDKPath(t)

	forms := map[string]string{
		"several views":       `#Preview { Text("a"); Text("b") }`,
		"explicit return":     `#Preview { return Text("a") }`,
		"control flow":        `#Preview { let n = 1; if n > 0 { Text("a") } else { Image(systemName: "b") } }`,
		"previewable":         "#Preview {\n    @Previewable @State var on =\n        true\n    if on { Toggle(\"\", isOn: $on) }\n    Text(\"b\")\n}",
		"traits":              `#Preview("A", traits: .landscapeLeft, .fixedLayout(width: 10, height: 10)) { Text("a") }`,
		"modifier trait":      "struct HogeModifier: PreviewModifier {\n    func body(content: Content, context: Void) -> some View { content }\n}\n@available(iOS 18.0, *)\n#Preview(traits: .modifier(HogeModifier())) { Text(\"a\") }",
		"body label":          `#Preview("A", body: { Text("a") })`,
		"raw title":           `#Preview(#"quote " \ 日本語 😀"#) { Text("a") }`,
		"available":           "@available(iOS 18.0, *)\n#Preview { Text(\"a\") }",
		"conditional":         "#if DEBUG\n#Preview { Text(\"a\") }\n#endif",
		"UIView":              `#Preview { let l = UILabel(); l.text = "a"; return l }`,
		"UIViewController":    `#Preview("A", traits: .portrait) { UIViewController() }`,
		"UIView subclass":     `#Preview { UIStackView(arrangedSubviews: []) }`,
		"comments and string": "#Preview {\n    // } not the end\n    Text(\"} {\") /* { */\n}",
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// PreviewModifier needs iOS 18, and the type is not part of the macro.
			helper, macro := "", form
			if before, after, ok := strings.Cut(form, "@available(iOS 18.0, *)\n#Preview(traits: .modifier"); ok {
				helper, macro = "@available(iOS 18.0, *)\n"+before, "@available(iOS 18.0, *)\n#Preview(traits: .modifier"+after
			}
			dir := t.TempDir()
			src := writeFixtureFile(t, dir, "HogeView.swift", "import SwiftUI\nimport UIKit\n"+macro+"\n")
			module := writeFixtureFile(t, dir, "Module.swift", "import SwiftUI\n"+helper+"\n")
			for _, v := range []string{"5", "6"} {
				if out, err := compilePreviewForm(t, src, module, dir, sdk, v); err != nil {
					t.Errorf("Swift %s: %v\n%s", v, err, out)
				}
			}
		})
	}
}

// compilePreviewForm typechecks the main thunk of src. The macro does not refer to the
// user's module here, so its import is dropped and moduleSrc is compiled along instead.
func compilePreviewForm(t *testing.T, src, moduleSrc, dir, sdk, swiftVersion string) ([]byte, error) {
	t.Helper()
	paths, err := codegen.GenerateMainOnlyThunk("Unused", filepath.Join(dir, "thunk"+swiftVersion), src, "", []string{"import UIKit"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	main, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	withoutImport := strings.Replace(string(main), `@_private(sourceFile: "HogeView.swift") import Unused`, "", 1)
	if err := os.WriteFile(paths[0], []byte(withoutImport), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := append([]string{
		"swiftc", "-typecheck", "-parse-as-library", "-DDEBUG",
		"-module-name", "Thunk", "-sdk", sdk, "-target", compileTestTarget, "-swift-version", swiftVersion,
		moduleSrc,
	}, paths...)
	return exec.CommandContext(ctx, "xcrun", args...).CombinedOutput()
}
