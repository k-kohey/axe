package codegen

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

func TestReplacementModuleName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		moduleName     string
		sourceFileName string
		counter        int
		want           string
	}{
		{"MyModule", "ContentView.swift", 0, "MyModule_PreviewReplacement_ContentView_0"},
		{"MyApp", "HomeView.swift", 3, "MyApp_PreviewReplacement_HomeView_3"},
		// Should use only the base name, not subdirectory path
		{"App", "Views/HogeView.swift", 1, "App_PreviewReplacement_HogeView_1"},
		// Non-identifier characters in the file name are replaced
		{"MyFeature", "FooView.ui.swift", 0, "MyFeature_PreviewReplacement_FooView_ui_0"},
		{"App", "Foo+Bar.swift", 2, "App_PreviewReplacement_Foo_Bar_2"},
	}
	for _, tt := range tests {
		got := ReplacementModuleName(tt.moduleName, tt.sourceFileName, tt.counter)
		if got != tt.want {
			t.Errorf("ReplacementModuleName(%q, %q, %d) = %q, want %q",
				tt.moduleName, tt.sourceFileName, tt.counter, got, tt.want)
		}
	}
}

// readCode returns the lines of a file without indentation and empty lines.
func readCode(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return trimCode(string(data))
}

func trimCode(code string) string {
	var lines []string
	for line := range strings.Lines(code) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func names(paths []string) []string {
	var names []string
	for _, path := range paths {
		names = append(names, filepath.Base(path))
	}
	return names
}

// That swiftc accepts such code, and that it replaces the members, is tested in the package preview.
func TestGenerateThunks(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), `with "quotes"`)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, `Hoge\View.swift`)
	const source = `import SwiftUI

#Preview("other") { EmptyView() }

#Preview("Dark \"mode\"", traits: .landscapeLeft) {
    @Previewable @State var model =
        Model()
    HogeView()
}
`
	if err := os.WriteFile(target, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	iOS18 := analysis.ExtensionContext{Attributes: "@available(iOS 18, *)", Requirements: "Content == Text"}
	files := []analysis.FileThunkData{
		{
			FileName: `Hoge\View.swift`, AbsPath: target, Imports: []string{"import HogeKit", "import Charts"},
			Types: []analysis.TypeInfo{
				{
					Name: "HogeView.Row",
					Properties: []analysis.PropertyInfo{
						{Name: "body", TypeExpr: "some View", BodyLine: 9, Source: `Text("row")`, Replacement: analysis.Replacement{Line: 8}},
					},
				},
				{
					Name: "HogeView",
					Properties: []analysis.PropertyInfo{
						{Name: "body", TypeExpr: "some View", BodyLine: 21, Source: "Row()\n    .padding()"},
						{Name: "`default`", TypeExpr: "Int", BodyLine: 30, Source: "1", Replacement: analysis.Replacement{Context: iOS18, Modifiers: "@MainActor static"}},
					},
					Methods: []analysis.MethodInfo{
						{Name: "greet", Selector: "greet(name:)", Signature: "(name: String) -> String", BodyLine: 41, Source: `"Hello \(name)"`, Replacement: analysis.Replacement{Line: 40, Modifiers: "mutating"}},
						{Name: "old", Selector: "old()", Signature: "()", BodyLine: 50, Source: "", Replacement: analysis.Replacement{Context: iOS18}},
					},
				},
			},
		},
		{FileName: "Model.swift", AbsPath: "/src/Model.swift", Imports: []string{"import MapKit"}}, // nothing to replace
		{
			FileName: "FugaView.swift", AbsPath: "/lib/FugaView.swift", ModuleName: "FugaUI", Imports: []string{"import Charts", "import FugaKit"},
			Types: []analysis.TypeInfo{{Name: "FugaView", Properties: []analysis.PropertyInfo{{Name: "body", TypeExpr: "some View", BodyLine: 5, Source: "Chart()"}}}},
		},
	}

	paths, err := GenerateThunks(files, "MyApp", filepath.Join(dir, "thunks"), "1", target, 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`thunk_7_Hoge\View.swift`, "thunk_7_FugaView.swift", "thunk_7__main.swift", "thunk_7__support.swift"}; !slices.Equal(names(paths), want) {
		t.Fatalf("thunks = %q, want %q", names(paths), want)
	}

	escape := strings.NewReplacer("FILE", strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(target))
	for i, want := range []string{
		`@_private(sourceFile: "Hoge\\View.swift") import MyApp
import SwiftUI
import HogeKit
import Charts
extension HogeView.Row {
#sourceLocation(file: "FILE", line: 8)
@_dynamicReplacement(for: body) private var __preview__body: some View {
#sourceLocation(file: "FILE", line: 9)
Text("row")
}
#sourceLocation()
}
extension HogeView {
@_dynamicReplacement(for: body) private var __preview__body: some View {
#sourceLocation(file: "FILE", line: 21)
Row()
.padding()
}
#sourceLocation()
#sourceLocation(file: "FILE", line: 40)
@_dynamicReplacement(for: greet(name:)) mutating private func __preview__greet(name: String) -> String {
#sourceLocation(file: "FILE", line: 41)
"Hello \(name)"
}
#sourceLocation()
}
@available(iOS 18, *)
extension HogeView where Content == Text {
@_dynamicReplacement(for: ` + "`default`) @MainActor static private var `__preview__default`" + `: Int {
#sourceLocation(file: "FILE", line: 30)
1
}
#sourceLocation()
@_dynamicReplacement(for: old()) private func __preview__old() {
#sourceLocation(file: "FILE", line: 50)
}
#sourceLocation()
}`,
		`@_private(sourceFile: "FugaView.swift") import FugaUI
import SwiftUI
import Charts
import FugaKit
extension FugaView {
@_dynamicReplacement(for: body) private var __preview__body: some View {
#sourceLocation(file: "/lib/FugaView.swift", line: 5)
Chart()
}
#sourceLocation()
}`,
		// The preview can use what its dependencies import.
		`import SwiftUI
import HogeKit
import Charts
import MapKit
import FugaKit
@_private(sourceFile: "Hoge\\View.swift") import MyApp
#sourceLocation(file: "FILE", line: 5)
#Preview("Dark \"mode\"", traits: .landscapeLeft) {
@Previewable @State var model =
Model()
HogeView()
}
#sourceLocation()`,
	} {
		if got, want := readCode(t, paths[i]), escape.Replace(want); got != want {
			t.Errorf("%s:\n%s\n\nwant:\n%s", filepath.Base(paths[i]), got, want)
		}
	}
}

func TestGenerateThunks_PreviewNotFound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "HogeView.swift")
	if err := os.WriteFile(target, []byte("#Preview { EmptyView() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if paths, err := GenerateThunks(nil, "MyApp", filepath.Join(dir, "thunks"), "Dark", target, 0); err == nil {
		t.Errorf("thunks = %q, want an error for a preview that does not exist", paths)
	}
}

func TestGenerateMainOnlyThunk(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "thunks")
	generate := func(source string, counter int) []string {
		t.Helper()
		preview := analysis.PreviewBlock{StartLine: 12, Source: source}
		paths, err := GenerateMainOnlyThunk("MyApp", dir, "/src/HogeView.swift", preview, []string{"import HogeKit"}, counter)
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}
	paths := generate("#Preview { HogeView() }", 2)
	if want := []string{"thunk_2__main.swift", "thunk_2__support.swift"}; !slices.Equal(names(paths), want) {
		t.Fatalf("thunks = %q, want %q", names(paths), want)
	}
	want := `import SwiftUI
import HogeKit
@_private(sourceFile: "HogeView.swift") import MyApp
#sourceLocation(file: "/src/HogeView.swift", line: 12)
#Preview { HogeView() }
#sourceLocation()`
	if got := readCode(t, paths[0]); got != want {
		t.Errorf("main thunk:\n%s\n\nwant:\n%s", got, want)
	}
	if got := readCode(t, paths[1]); got != trimCode(previewSupportSource) {
		t.Errorf("preview support:\n%s", got)
	}

	// An attempt with the same number replaces the thunks of the last one, and only those.
	generate("#Preview { FugaView() }", 1)
	leftover := filepath.Join(dir, "thunk_2_HogeView.swift")
	if err := os.WriteFile(leftover, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	generate("#Preview { PiyoView() }", 2)
	if got := readCode(t, paths[0]); !strings.Contains(got, "PiyoView()") {
		t.Errorf("main thunk was not replaced:\n%s", got)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("a thunk of the last attempt is left: %v", err)
	}
	if got := readCode(t, filepath.Join(dir, "thunk_1__main.swift")); !strings.Contains(got, "FugaView()") {
		t.Errorf("the thunk of another attempt was changed:\n%s", got)
	}
}

func TestGenerateMainOnlyThunk_UnusableDirectory(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(file, "thunks"), readOnly} {
		if paths, err := GenerateMainOnlyThunk("MyApp", dir, "/src/HogeView.swift", analysis.PreviewBlock{}, nil, 0); err == nil {
			t.Errorf("thunks in %s = %q, want an error", dir, paths)
		}
	}
}

func TestPerFileThunkPaths_AreUnique(t *testing.T) {
	t.Parallel()
	var files []analysis.FileThunkData
	for _, path := range []string{"/a/Hoge.swift", "/b/Hoge.swift", "/c/Hoge_1.swift", "/d/hoge.swift", "/e/hoge_1.swift"} {
		files = append(files, analysis.FileThunkData{AbsPath: path, Types: []analysis.TypeInfo{{Name: "Hoge"}}})
	}
	files = append(files, analysis.FileThunkData{AbsPath: "/f/_main.swift", Types: files[0].Types})
	seen := map[string]string{"/thunks/thunk_0__main.swift": "the main thunk"}
	for i, path := range PerFileThunkPaths(files, "/thunks", 0) {
		key := strings.ToLower(path) // macOS file systems ignore case by default
		if previous, ok := seen[key]; ok {
			t.Errorf("%s and %s share the thunk %s", previous, files[i].AbsPath, path)
		}
		seen[key] = files[i].AbsPath
	}
}

func TestHasBaseNameCollision(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		newFile  string
		existing []string
		want     bool
	}{
		{
			name:     "no collision",
			newFile:  "/src/A.swift",
			existing: []string{"/src/B.swift", "/src/C.swift"},
			want:     false,
		},
		{
			name:     "exact basename collision different dir",
			newFile:  "/features/Model.swift",
			existing: []string{"/core/Model.swift"},
			want:     true,
		},
		{
			name:     "case-insensitive collision",
			newFile:  "/src/MyView.swift",
			existing: []string{"/src/myview.swift"},
			want:     true,
		},
		{
			name:     "same file is not collision",
			newFile:  "/src/Model.swift",
			existing: []string{"/src/Model.swift", "/src/Other.swift"},
			want:     false,
		},
		{
			name:     "empty existing list",
			newFile:  "/src/View.swift",
			existing: nil,
			want:     false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HasBaseNameCollision(tt.newFile, tt.existing)
			if got != tt.want {
				t.Errorf("HasBaseNameCollision(%q, %v) = %v, want %v", tt.newFile, tt.existing, got, tt.want)
			}
		})
	}
}
