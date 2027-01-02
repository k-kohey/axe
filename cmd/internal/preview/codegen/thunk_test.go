package codegen

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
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
	const (
		property  = pb.MemberSourceKind_MEMBER_SOURCE_KIND_PROPERTY
		method    = pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD
		subscript = pb.MemberSourceKind_MEMBER_SOURCE_KIND_SUBSCRIPT
	)
	body := func(line int, source string) []analysis.Body {
		return []analysis.Body{{Line: line, EndLine: line + strings.Count(source, "\n") + 1, Source: source}}
	}
	iOS18 := analysis.ExtensionContext{Attributes: "@available(iOS 18, *)", Requirements: "Content == Text"}
	files := []analysis.FileThunkData{
		{
			FileName: `Hoge\View.swift`, AbsPath: target, Imports: []string{"import HogeKit", "import Charts"},
			Types: []analysis.TypeInfo{
				{
					Name: "HogeView.Row",
					Members: []analysis.Member{
						{Line: 8, Kind: property, Name: "body", Selector: "body", Signature: ": some View", Bodies: body(9, `Text("row")`)},
					},
				},
				{
					Name: "HogeView",
					Members: []analysis.Member{
						{Kind: property, Name: "body", Selector: "body", Signature: ": some View", Bodies: body(21, "Row()\n    .padding()")},
						{Kind: property, Name: "`default`", Selector: "`default`", Modifiers: "@MainActor static", Signature: ": Int", Bodies: body(30, "1"), Context: iOS18},
						{Line: 40, Kind: method, Name: "greet", Selector: "greet(name:)", Modifiers: "mutating", Signature: "(name: String) -> String", Bodies: body(41, `"Hello \(name)"`)},
						{Kind: method, Name: "old", Selector: "old()", Signature: "()", Bodies: body(50, ""), Context: iOS18},
						{
							Line: 60, Kind: property, Name: "size", Selector: "size", Signature: ": Int",
							Bodies: []analysis.Body{{Accessor: "get", Line: 62, EndLine: 63, Source: "1"}, {Accessor: "nonmutating set(value)", Line: 66, EndLine: 67, Source: "print(value)"}},
						},
						{
							Line: 70, Kind: subscript, Name: "subscript", Selector: "subscript(_:)", Modifiers: "static", Signature: "(__preview__ i: Int) -> Int",
							Bodies: body(71, "i"),
						},
					},
				},
				{
					Members: []analysis.Member{
						{Line: 80, Kind: method, Name: "max", Selector: "max(_:)", Signature: "<T: View>(_ t: T) -> T", Bodies: body(81, "t")},
						{Line: 90, Kind: property, Name: "count", Selector: "count", Signature: ": Int", Bodies: []analysis.Body{{Accessor: "get", Line: 91, EndLine: 92, Source: "2"}}},
					},
				},
			},
		},
		{FileName: "Model.swift", AbsPath: "/src/Model.swift", Imports: []string{"import MapKit"}}, // nothing to replace
		{
			FileName: "FugaView.swift", AbsPath: "/lib/FugaView.swift", ModuleName: "FugaUI", Imports: []string{"import Charts", "import FugaKit"},
			Types: []analysis.TypeInfo{{Name: "FugaView", Members: []analysis.Member{{Kind: property, Name: "body", Selector: "body", Signature: ": some View", Bodies: body(5, "Chart()")}}}},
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
#sourceLocation(file: "FILE", line: 10)
}
#sourceLocation()
}
extension HogeView {
@_dynamicReplacement(for: body) private var __preview__body: some View {
#sourceLocation(file: "FILE", line: 21)
Row()
.padding()
#sourceLocation(file: "FILE", line: 23)
}
#sourceLocation()
#sourceLocation(file: "FILE", line: 40)
@_dynamicReplacement(for: greet(name:)) mutating private func __preview__greet(name: String) -> String {
#sourceLocation(file: "FILE", line: 41)
"Hello \(name)"
#sourceLocation(file: "FILE", line: 42)
}
#sourceLocation()
#sourceLocation(file: "FILE", line: 60)
@_dynamicReplacement(for: size) private var __preview__size: Int { get {
#sourceLocation(file: "FILE", line: 62)
1
#sourceLocation(file: "FILE", line: 63)
} nonmutating set(value) {
#sourceLocation(file: "FILE", line: 66)
print(value)
#sourceLocation(file: "FILE", line: 67)
} }
#sourceLocation()
#sourceLocation(file: "FILE", line: 70)
@_dynamicReplacement(for: subscript(_:)) static private subscript(__preview__ i: Int) -> Int {
#sourceLocation(file: "FILE", line: 71)
i
#sourceLocation(file: "FILE", line: 72)
}
#sourceLocation()
}
@available(iOS 18, *)
extension HogeView where Content == Text {
@_dynamicReplacement(for: ` + "`default`) @MainActor static private var `__preview__default`" + `: Int {
#sourceLocation(file: "FILE", line: 30)
1
#sourceLocation(file: "FILE", line: 31)
}
#sourceLocation()
@_dynamicReplacement(for: old()) private func __preview__old() {
#sourceLocation(file: "FILE", line: 50)
#sourceLocation(file: "FILE", line: 51)
}
#sourceLocation()
}
#sourceLocation(file: "FILE", line: 80)
@_dynamicReplacement(for: max(_:)) private func __preview__max<T: View>(_ t: T) -> T {
#sourceLocation(file: "FILE", line: 81)
t
#sourceLocation(file: "FILE", line: 82)
}
#sourceLocation()
#sourceLocation(file: "FILE", line: 90)
@_dynamicReplacement(for: count) private var __preview__count: Int { get {
#sourceLocation(file: "FILE", line: 91)
2
#sourceLocation(file: "FILE", line: 92)
} }
#sourceLocation()`,
		`@_private(sourceFile: "FugaView.swift") import FugaUI
import SwiftUI
import Charts
import FugaKit
extension FugaView {
@_dynamicReplacement(for: body) private var __preview__body: some View {
#sourceLocation(file: "/lib/FugaView.swift", line: 5)
Chart()
#sourceLocation(file: "/lib/FugaView.swift", line: 6)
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
