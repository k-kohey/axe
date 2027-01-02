package preview

// Tests for the forms of #Preview that thunk generation has to accept. The app has
// already compiled the macro, so a form that fails here is a bug of the support code.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/preview/runner"
)

func TestPreviewForms(t *testing.T) {
	t.Parallel()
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
		"qualified resource":  `#Preview { Image(DeveloperToolsSupport.ImageResource(name: "a", bundle: .main)) }`,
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
				if out, err := compilePreviewForm(t, src, module, dir, sdk, compileTestTarget, v); err != nil {
					t.Errorf("Swift %s: %v\n%s", v, err, out)
				}
			}
		})
	}
}

// A thunk keeps the deployment target of the app, because the app's code may depend on it.
func TestPreviewForms_LowDeploymentTarget(t *testing.T) {
	t.Parallel()
	sdk := simulatorSDKPath(t)
	// The app compiles this view only while its deployment target is below iOS 17.
	const module = `import SwiftUI
extension View {
    @available(iOS, obsoleted: 17.0) func hogeBackport() -> some View { self }
}
struct HogeBackportView: View {
    var body: some View { Text("a").hogeBackport() }
}
`
	forms := map[string]string{
		"plain":       `#Preview("A") { HogeBackportView() }`,
		"traits":      "@available(iOS 17.0, *)\n#Preview(traits: .landscapeLeft) { HogeBackportView() }",
		"previewable": "@available(iOS 17.0, *)\n#Preview { @Previewable @State var on = true; Toggle(\"\", isOn: $on) }",
		"UIView":      "@available(iOS 17.0, *)\n#Preview { UILabel() }",
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			src := writeFixtureFile(t, dir, "HogeView.swift", "import SwiftUI\nimport UIKit\n"+form+"\n")
			modulePath := writeFixtureFile(t, dir, "Module.swift", module)
			for _, v := range []string{"5", "6"} {
				if out, err := compilePreviewForm(t, src, modulePath, dir, sdk, "arm64-apple-ios15.0-simulator", v); err != nil {
					t.Errorf("Swift %s: %v\n%s", v, err, out)
				}
			}
		})
	}
}

// Thunks are compiled with the language features of the project. New projects of Xcode 26 use all
// of these.
func TestPreviewForms_LanguageFeatures(t *testing.T) {
	t.Parallel()
	sdk := simulatorSDKPath(t)
	src := writeFixtureFile(t, t.TempDir(), "HogeView.swift", `import SwiftUI
import UIKit
#Preview("A", traits: .landscapeLeft) {
    @Previewable @State var on = true
    @Previewable @FocusState var focused: Bool
    Toggle("", isOn: $on).focused($focused)
}
`)
	module := writeFixtureFile(t, t.TempDir(), "Module.swift", "import SwiftUI\n")
	flags := []string{"-default-isolation", "MainActor"}
	for _, feature := range []string{
		"DisableOutwardActorInference", "ExistentialAny", "GlobalActorIsolatedTypesUsability", "InferIsolatedConformances",
		"InferSendableFromCaptures", "InternalImportsByDefault", "MemberImportVisibility", "NonisolatedNonsendingByDefault",
	} {
		flags = append(flags, "-enable-upcoming-feature", feature)
	}
	if out, err := compilePreviewForm(t, src, module, t.TempDir(), sdk, compileTestTarget, "5", flags...); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// compilePreviewForm typechecks the main thunk of src. The macro does not refer to the
// user's module here, so its import is dropped and moduleSrc is compiled along instead.
func compilePreviewForm(t *testing.T, src, moduleSrc, dir, sdk, target, swiftVersion string, flags ...string) ([]byte, error) {
	t.Helper()
	preview, err := analysis.FindPreview(src, "")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := codegen.GenerateMainOnlyThunk("Unused", filepath.Join(dir, "thunk"+swiftVersion), src, preview, []string{"import UIKit"}, 0)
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

	ctx, cancel := context.WithTimeout(context.Background(), compileTestTimeout)
	defer cancel()
	args := append([]string{
		"swiftc", "-typecheck", "-parse-as-library", "-DDEBUG",
		"-module-name", "Thunk", "-sdk", sdk, "-target", target, "-swift-version", swiftVersion,
		moduleSrc,
	}, slices.Concat(flags, paths)...)
	return exec.CommandContext(ctx, "xcrun", args...).CombinedOutput()
}

// TestExpressionPreview compiles expressions the way the CLI does, against a source file
// that has no #Preview. Its private types and its imports must be in reach.
func TestExpressionPreview(t *testing.T) {
	t.Parallel()
	sdk := simulatorSDKPath(t)
	src := writeFixtureFile(t, t.TempDir(), "HogeView.swift", `import SwiftUI
import MapKit

private struct HogeView: View {
    let title: String
    @Binding var isOn: Bool
    var body: some View { Toggle(title, isOn: $isOn) }
}

private final class HogeViewController: UIViewController {}

struct HogeModel {}
`)
	// The thunk keeps the deployment target of the app, which may be older than #Preview.
	moduleDirs := map[string]string{}
	for _, v := range []string{"15.0", "17.0"} {
		moduleDirs[v], _ = buildFixtureModuleFor(t, []string{src}, compileTestModuleName, sdk, "arm64-apple-ios"+v+"-simulator")
	}

	tests := []struct {
		name, expr string
		wantErr    string // empty if the expression is valid
	}{
		{"view", `HogeView(title: "a", isOn: .constant(true))`, ""},
		{"statements that return a UIView", "let label = UILabel()\nlabel.text = \"a\"\nreturn label", ""},
		{"UIViewController", `HogeViewController()`, ""},
		{"import of the source file", `MKMapView()`, ""},
		{"trailing comment", `HogeView(title: "a", isOn: .constant(true)) // } the end`, ""},
		{"several lines", "VStack {\n    HogeView(title: \"a\", isOn: .constant(true))\n    Divider()\n}", ""},
		{"previewable", `@Previewable @State var on = true; HogeView(title: "a", isOn: $on)`, ""},
		{"previewable on its own line", "@Previewable @State var on = true\nHogeView(title: \"a\", isOn: $on)", ""},
		{"wrong argument", `HogeView(titel: "a", isOn: .constant(true))`, "--expr:1:"},
		{"wrong argument on a later line", "VStack {\n    HogeView(titel: \"a\", isOn: .constant(true))\n}", "--expr:2:"},
		{"not a view", `HogeModel()`, "--expr:1:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for target, moduleDir := range moduleDirs {
				for _, v := range []string{"5.0", "6.0"} {
					err := compileExpression(t, src, tt.expr, moduleDir, target, v)
					if tt.wantErr == "" && err != nil {
						t.Errorf("iOS %s, Swift %s: %v", target, v, err)
					}
					if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), src+":")) {
						t.Errorf("iOS %s, Swift %s: err = %v, want one reported at %s and not in the source file", target, v, err, tt.wantErr)
					}
				}
			}
		})
	}
}

func compileExpression(t *testing.T, src, expr, moduleDir, target, swiftVersion string) error {
	t.Helper()
	preview, err := resolvePreview(src, "", expr)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bs := &build.Settings{
		SourceModules:    map[string]string{src: compileTestModuleName},
		BuiltProductsDir: moduleDir,
		DeploymentTarget: target,
		SwiftVersion:     swiftVersion,
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: filepath.Join(dir, "build")},
		Thunk:       filepath.Join(dir, "thunk"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), compileTestTimeout)
	defer cancel()
	_, err = compileMainOnlyPipeline(ctx, src, bs, dirs, preview, 0, &runner.Toolchain{})
	return err
}
