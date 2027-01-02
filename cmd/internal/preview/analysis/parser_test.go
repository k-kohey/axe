package analysis

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// writeTemp writes a Swift file. It resets the parse cache, because the file may have been
// written and parsed just before.
func writeTemp(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetCache()
	return path
}

func TestDependencyFile(t *testing.T) {
	t.Parallel()
	const source = `import SwiftUI
import HogeKit

@available(iOS 18, *)
struct HogeView: View {
    var title = "stored"
    static var all: Int { 0 }
    static func make() -> Int { 0 }

    @ViewBuilder @available(iOS 19, *) var body: some View {
        Text(title)
            .bold()
    }

    mutating func rename(
        _ old: String,
        to new: String
    ) -> Bool {
        true
    }
}

extension HogeView where Self: Sendable {
    func old() {}
}
`
	path := writeTemp(t, t.TempDir(), "HogeView.swift", source)
	index := indexOf(path,
		indexedMember{"HogeView", "title =", 6}, indexedMember{"HogeView", "body", 10},
		indexedMember{"HogeView", "rename(_:to:)", 15}, indexedMember{"HogeView", "old()", 24})
	data := index.FileData(path)
	data.Types[0].InheritedTypes = []string{"Sendable", "View"}
	data.Types = append(data.Types, // how the index describes extensions
		&pb.IndexTypeInfo{Name: "HogeView", InheritedTypes: []string{"Sendable", "View"}},
		&pb.IndexTypeInfo{Name: "FugaView", Kind: pb.TypeKind_TYPE_KIND_CLASS, InheritedTypes: []string{"Other"}})

	got, err := DependencyFile(path, index, "")
	if err != nil {
		t.Fatal(err)
	}
	const property, method = pb.MemberSourceKind_MEMBER_SOURCE_KIND_PROPERTY, pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD
	available := "@available(iOS 18, *)"
	// The compiler takes @ViewBuilder from the property that is replaced.
	want := FileThunkData{
		FileName: "HogeView.swift", AbsPath: path, Imports: []string{"import HogeKit"}, ModuleName: "Hoge",
		Types: []TypeInfo{{
			Name: "HogeView", Kind: "struct", AccessLevel: "internal", InheritedTypes: []string{"Sendable", "View"},
			Members: []Member{
				{
					Position: 2, Line: 10, Kind: property, Name: "body", Selector: "body", Modifiers: "@available(iOS 19, *)", Signature: ": some View",
					Bodies: []Body{{Line: 11, EndLine: 13, Source: "        Text(title)\n            .bold()"}}, Context: ExtensionContext{Attributes: available},
				},
				{
					Position: 3, Line: 15, Kind: method, Name: "rename", Selector: "rename(_:to:)", Modifiers: "mutating",
					Signature: "(\n        _ old: String,\n        to new: String\n    ) -> Bool",
					Bodies:    []Body{{Line: 19, EndLine: 20, Source: "        true"}}, Context: ExtensionContext{Attributes: available},
				},
				{
					Position: 4, Line: 24, Kind: method, Name: "old", Selector: "old()", Signature: "()",
					Bodies: []Body{{Line: 24, EndLine: 24}}, Context: ExtensionContext{Requirements: "Self: Sendable"},
				},
			},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DependencyFile() =\n%+v\nwant\n%+v", got, want)
	}

	// Nothing is replaced in a file that is not in the last build.
	want.ModuleName, want.Types = "", nil
	for name, index := range map[string]*IndexStoreCache{"no index": nil, "index without the file": indexOf("/other.swift")} {
		if got, err := DependencyFile(path, index, ""); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DependencyFile() = %+v, %v, want %+v", name, got, err, want)
		}
	}
	if _, err := DependencyFile(path+".gone", index, ""); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestSourceFile_NeedsSomethingToShow(t *testing.T) {
	t.Parallel()
	const view = "struct Hoge: View {\nvar body: Int { 1 }\n}\n"
	tests := []struct {
		name, source string
		conformance  string
		index        []indexedMember
		wantErr      bool
	}{
		{name: "View", source: view, conformance: "View", index: []indexedMember{{"Hoge", "body", 2}}},
		{name: "View with its module", source: view, conformance: "SwiftUI.View", index: []indexedMember{{"Hoge", "body", 2}}},
		{
			name: "View of which one alternative is built", conformance: "View", index: []indexedMember{{"Hoge", "body", 1}},
			source: "struct Hoge: View {\n#if A\nvar body: Int { 1 }\n#else\nvar body: Int { 2 }\n#endif\n}\n",
		},
		{name: "#Preview only", source: "extension Hoge {\nvar a: Int { 1 }\n}\n#Preview { Hoge() }\n", index: []indexedMember{{"Hoge", "a", 2}}},
		{name: "#Preview without a build", source: "#Preview { Hoge() }\n"},
		{name: "body of another type", source: view, conformance: "Request", index: []indexedMember{{"Hoge", "body", 2}}, wantErr: true},
		{name: "extension of a View", source: "extension Hoge {\nvar a: Int { 1 }\n}\n", conformance: "View", index: []indexedMember{{"Hoge", "a", 2}}, wantErr: true},
		{name: "View that is not built yet", source: view, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, t.TempDir(), "Hoge.swift", tt.source)
			index := indexOf(path, tt.index...)
			for _, typ := range index.FileData(path).GetTypes() {
				typ.InheritedTypes = []string{"Identifiable", tt.conformance}
			}
			file, err := SourceFile(path, index, "")
			if (err != nil) != tt.wantErr {
				t.Errorf("SourceFile() = %+v, %v, want an error: %v", file, err, tt.wantErr)
			}
			if err == nil && file.AbsPath != path {
				t.Errorf("SourceFile() is about %q, want %q", file.AbsPath, path)
			}
		})
	}
	if _, err := SourceFile(filepath.Join(t.TempDir(), "gone.swift"), nil, ""); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestPreviewBlocks(t *testing.T) {
	t.Parallel()
	const first, second = "#Preview {\n    HogeView()\n}", "#Preview(\"Dark\", traits: .landscapeLeft) {\n    HogeView()\n        .preferredColorScheme(.dark)\n}"
	path := writeTemp(t, t.TempDir(), "HogeView.swift", "import SwiftUI\n\n"+first+"\n\n"+second+"\n")
	got, err := PreviewBlocks(path)
	want := []PreviewBlock{{StartLine: 3, Source: first}, {StartLine: 7, Title: "Dark", Source: second}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("PreviewBlocks() = %+v, %v, want %+v", got, err, want)
	}
	if got, err := FindPreview(path, "Dark"); err != nil || got != want[1] {
		t.Errorf("FindPreview() = %+v, %v, want %+v", got, err, want[1])
	}
}

func TestSelectPreview(t *testing.T) {
	t.Parallel()
	blocks := []PreviewBlock{{Title: "Light"}, {Title: "Dark"}, {Title: ""}, {Title: "2024"}, {Title: "0"}}
	tests := []struct {
		name, selector string
		want           int // -1 for an error
	}{
		{"default", "", 0},
		{"title", "Dark", 1},
		{"first index", "0", 0},
		{"last index", "4", 4},
		{"number as the title", "2024", 3},
		{"index too high", "5", -1},
		{"negative index", "-1", -1},
		{"unknown title", "dark", -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := SelectPreview(blocks, tt.selector)
			if tt.want < 0 {
				if err == nil {
					t.Errorf("SelectPreview(%q) = %+v, want an error", tt.selector, got)
				}
				return
			}
			if err != nil || got != blocks[tt.want] {
				t.Errorf("SelectPreview(%q) = %+v, %v, want %+v", tt.selector, got, err, blocks[tt.want])
			}
		})
	}
	if got, err := SelectPreview(nil, ""); err == nil {
		t.Errorf("without previews: SelectPreview() = %+v, want an error", got)
	}
}

func TestFindPreview_NothingToPreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, source, selector, want string
	}{
		{"no #Preview", "import SwiftUI\nstruct HogeView: View { var body: some View { EmptyView() } }\n", "", "no #Preview"},
		{"PreviewProvider only", "import SwiftUI\nstruct Hoge_Previews: PreviewProvider { static var previews: some View { EmptyView() } }\n", "", "no #Preview"},
		{"unknown title", "import SwiftUI\n#Preview(\"A\") { EmptyView() }\n", "B", `"B"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := writeTemp(t, t.TempDir(), "HogeView.swift", tt.source)
			_, err := FindPreview(src, tt.selector)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "HogeView.swift") {
				t.Errorf("err = %v, want one that names HogeView.swift and contains %q", err, tt.want)
			}
		})
	}
}

// unreadable lacks the end of a string, which hides everything behind it and is noticed in line 4. Syntax
// that is newer than the parser can do the same, but the next version of the parser would understand that.
const unreadable = "import SwiftUI\nlet text = \"\"\"\nstruct HogeView: View { var body: some View { EmptyView() } }\n#Preview { HogeView() }"

// Without the line, the error is that the file lacks what the user can see in it.
func TestUnreadCode_ExplainsWhatIsMissing(t *testing.T) {
	t.Parallel()
	path := writeTemp(t, t.TempDir(), "HogeView.swift", unreadable)
	_, previewErr := FindPreview(path, "")
	_, sourceErr := SourceFile(path, nil, "")
	for want, err := range map[string]error{"no #Preview": previewErr, "no type conforming to View": sourceErr} {
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "does not understand line 4") {
			t.Errorf("err = %v, want one that contains %q and names line 4", err, want)
		}
	}

	// Nothing is hidden here.
	path = writeTemp(t, t.TempDir(), "HogeView.swift", "import SwiftUI\n")
	if _, err := FindPreview(path, ""); err == nil || strings.Contains(err.Error(), "does not understand") {
		t.Errorf("err = %v, want one without a line", err)
	}
}

// Hot reload replaces bodies. Every other edit needs a build, and an edit that is taken for one
// of a body would never show up.
func TestSnapshot(t *testing.T) {
	t.Parallel()
	const source = `import SwiftUI

struct Hoge: View {
    var body: some View {
        Text("Hello")
    }

    func greet(name: String) -> String {
        "Hello"
    }
}

#Preview {
    Hoge()
}
`
	tests := []struct {
		name, old, new string
		onlyBodies     bool
		members        []int // whose bodies differ
	}{
		{name: "nothing", onlyBodies: true},
		{name: "body of a property", old: `Text("Hello")`, new: "Text(\"Hi\")\n            .bold()", onlyBodies: true, members: []int{0}},
		{name: "body of a method", old: `        "Hello"`, new: `        "Hi"`, onlyBodies: true, members: []int{1}},
		{name: "body of the preview", old: "    Hoge()\n", new: "    Hoge()\n        .bold()\n", onlyBodies: true},
		{name: "new import", old: "import SwiftUI", new: "import SwiftUI\nimport HogeKit"},
		{name: "new stored property", old: "    var body", new: "    @State var count = 0\n\n    var body"},
		{name: "new type", old: "struct Hoge", new: "struct Fuga {}\n\nstruct Hoge"},
		{name: "new preview", old: "#Preview", new: "#Preview(\"Dark\") { Hoge() }\n\n#Preview"},
		{name: "signature", old: "(name: String)", new: "(name: String, loud: Bool)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, t.TempDir(), "Hoge.swift", strings.Replace(source, tt.old, tt.new, 1))
			edited, err := TakeSnapshot(path)
			if err != nil {
				t.Fatal(err)
			}
			old, err := SnapshotOf([]byte(source))
			if err != nil {
				t.Fatal(err)
			}
			if got := edited.DiffersOnlyInBodies(old); got != tt.onlyBodies {
				t.Errorf("DiffersOnlyInBodies() = %v, want %v", got, tt.onlyBodies)
			}
			for _, allowed := range [][]int{nil, {0}, {1}, {0, 1}} {
				members := make(map[int]bool)
				for _, m := range allowed {
					members[m] = true
				}
				want := tt.onlyBodies && !slices.ContainsFunc(tt.members, func(m int) bool { return !members[m] })
				if got := edited.DiffersOnlyIn(members, old); got != want {
					t.Errorf("DiffersOnlyIn(%v) = %v, want %v", allowed, got, want)
				}
			}
			if edited.DiffersOnlyInBodies(Snapshot{}) || edited.DiffersOnlyIn(map[int]bool{0: true, 1: true}, Snapshot{}) {
				t.Error("the zero value matches the file")
			}
		})
	}
	if _, err := TakeSnapshot(filepath.Join(t.TempDir(), "gone.swift")); err == nil {
		t.Error("expected an error for a missing file")
	}
}

// Parsing takes a process for each file, so a file is only parsed again after an edit.
func TestSourceImports_Cache(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "Hoge.swift")
	edited := time.Now().Add(-time.Hour)
	importsAfter := func(module string, modified time.Time) []string {
		t.Helper()
		if err := os.WriteFile(path, []byte("import "+module+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
		imports, err := SourceImports(path)
		if err != nil {
			t.Fatal(err)
		}
		return imports
	}
	if got := importsAfter("HogeKit", edited); !slices.Equal(got, []string{"import HogeKit"}) {
		t.Errorf("imports = %q, want HogeKit", got)
	}
	if got := importsAfter("FugaKit", edited.Add(time.Nanosecond)); !slices.Equal(got, []string{"import FugaKit"}) {
		t.Errorf("imports after an edit = %q, want FugaKit", got)
	}
	// An older file, such as one that is restored from a backup, is an edit as well.
	if got := importsAfter("HogeKit", edited); !slices.Equal(got, []string{"import HogeKit"}) {
		t.Errorf("imports of an older file = %q, want HogeKit", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, err := SourceImports(path); err == nil {
		t.Errorf("imports of a missing file = %q, want an error", got)
	}
}
