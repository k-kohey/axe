package analysis

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// indexedMember is a member in the Index Store. Names with parentheses are methods, and those
// with " =" are stored properties.
type indexedMember struct {
	typeName, name string
	line           int32
}

// indexOf returns a cache in which the file at path has the given members.
func indexOf(path string, members ...indexedMember) *IndexStoreCache {
	types := make(map[string]*pb.IndexTypeInfo)
	for _, m := range members {
		if types[m.typeName] == nil {
			types[m.typeName] = &pb.IndexTypeInfo{Name: m.typeName, Kind: pb.TypeKind_TYPE_KIND_STRUCT}
		}
		info := &pb.IndexMemberInfo{Name: m.name, Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_METHOD, Line: m.line}
		if name, stored := strings.CutSuffix(m.name, " ="); !strings.Contains(m.name, "(") {
			info.Name, info.Kind, info.IsComputed = name, pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, !stored
		}
		types[m.typeName].Members = append(types[m.typeName].Members, info)
	}
	data := &pb.IndexFileData{FilePath: path, ModuleName: "Hoge", Types: slices.Collect(maps.Values(types))}
	return NewIndexStoreCache(map[string]*pb.IndexFileData{path: data}, nil)
}

// memberBodies returns "Type.member = body" for every member, in source order.
func memberBodies(types []TypeInfo) []string {
	byPosition := make(map[int]string)
	for _, t := range types {
		for _, p := range t.Properties {
			byPosition[p.Member] = t.Name + "." + p.Name + " = " + p.Source
		}
		for _, m := range t.Methods {
			byPosition[m.Member] = t.Name + "." + m.Selector + " = " + m.Source
		}
	}
	var bodies []string
	for _, position := range slices.Sorted(maps.Keys(byPosition)) {
		bodies = append(bodies, byPosition[position])
	}
	return bodies
}

// The source can be newer than the build that the index describes. The members then still have
// to be found, and where that is impossible it has to be noticed.
func TestDependencyFile_FindsMembersOfLastBuild(t *testing.T) {
	t.Parallel()
	const conditional = "struct A {\n#if HOGE\nvar a: Int { 1 }\n#else\nvar a: Int { 2 }\n#endif\n}\n"
	tests := []struct {
		name      string
		source    string
		index     []indexedMember
		want      []string
		ambiguous []string
	}{
		{
			name:   "unchanged file",
			source: "struct A {\nvar a: Int { 1 }\nfunc b(c: Int) -> Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}, {"A", "b(c:)", 3}},
			want:   []string{"A.a = 1", "A.b(c:) = 2"},
		},
		{
			name:   "lines moved",
			source: "struct A {\n\n\nvar a: Int { 1 }\nvar b: Int { 2 }\n}\nstruct B {\nvar a: Int { 3 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}, {"A", "b", 4}, {"B", "a", 7}},
			want:   []string{"A.a = 1", "A.b = 2", "B.a = 3"},
		},
		{
			name:   "same type name in two namespaces",
			source: "enum X { struct A {\n\nvar a: Int { 1 }\n} }\nenum Y { struct A {\nvar a: Int { 2 }\n} }\n",
			index:  []indexedMember{{"Y.A", "a", 5}, {"X.A", "a", 2}},
			want:   []string{"X.A.a = 1", "Y.A.a = 2"},
		},
		{
			name:   "overloads",
			source: "struct A {\n\nfunc a(b: Int) -> Int { 1 }\nfunc a(c: Int) -> Int { 2 }\nvar a: Int { 3 }\n}\n",
			index:  []indexedMember{{"A", "a", 4}, {"A", "a(c:)", 3}, {"A", "a(b:)", 2}},
			want:   []string{"A.a(b:) = 1", "A.a(c:) = 2", "A.a = 3"},
		},
		{
			name:   "escaped names",
			source: "struct `Type` {\n\nvar `default`: Int { 1 }\nfunc `repeat`() -> Int { 2 }\n}\n",
			index:  []indexedMember{{"Type", "default", 2}, {"Type", "repeat()", 3}},
			want:   []string{"`Type`.`default` = 1", "`Type`.`repeat`() = 2"},
		},
		{
			name:   "one of two alternatives is active",
			source: conditional,
			index:  []indexedMember{{"A", "a", 5}},
			want:   []string{"A.a = 2"},
		},
		{
			// The line that the active alternative had is now that of the other one.
			name:      "alternatives behind an edit",
			source:    "struct B {\n\n\nvar b: Int { 0 }\n}\n" + conditional,
			index:     []indexedMember{{"B", "b", 2}, {"A", "a", 8}},
			want:      []string{"B.b = 0"},
			ambiguous: []string{"A.a = 1", "A.a = 2"},
		},
		{
			name:   "extension of a sugared type",
			source: "extension [Int] {\nvar a: Int { 1 }\n}\n",
			index:  []indexedMember{{"Array", "a", 2}},
			want:   []string{"[Int].a = 1"},
		},
		{
			name:      "extension of a sugared type behind an edit",
			source:    "\nextension [Int] {\nvar a: Int { 1 }\n}\n",
			index:     []indexedMember{{"Array", "a", 2}},
			ambiguous: []string{"[Int].a = 1"},
		},
		{
			name:   "member that is not built yet",
			source: "struct A {\nvar a: Int { 1 }\nvar b: Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}},
			want:   []string{"A.a = 1"},
		},
		{
			name:      "overload that is not built yet",
			source:    "struct A {\nfunc a(b: Int) -> Int { 1 }\nfunc a(c: Int) -> Int { 2 }\nvar d: Int { 3 }\n}\n",
			index:     []indexedMember{{"A", "a(c:)", 2}, {"A", "d", 3}},
			want:      []string{"A.d = 3"},
			ambiguous: []string{"A.a(b:) = 1", "A.a(c:) = 2"},
		},
		{
			name:   "member that a macro adds",
			source: "@Hoge struct A {\n\nvar a: Int { 1 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}, {"A", "hoge", 1}, {"A", "hoge()", 1}},
			want:   []string{"A.a = 1"},
		},
		{
			name:   "file of two targets",
			source: "struct A {\n\nvar a: Int { 1 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}, {"A", "a", 2}},
			want:   []string{"A.a = 1"},
		},
		{
			name:   "moved overloads of a file of two targets",
			source: "struct A {\n\nfunc a(b: Int) -> Int { 1 }\nfunc a(c: Int) -> Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a(b:)", 2}, {"A", "a(c:)", 3}, {"A", "a(b:)", 2}, {"A", "a(c:)", 3}},
			want:   []string{"A.a(b:) = 1", "A.a(c:) = 2"},
		},
		{
			name:   "stored property that became a computed one",
			source: "struct A {\nvar a: Int { 1 }\n}\n",
			index:  []indexedMember{{"A", "a =", 2}},
		},
		{
			name: "extension of a sugared type next to other members",
			source: "\nextension [Int] {\nvar a: Int { 1 }\nvar b: Int { 2 }\nfunc a() -> Int { 3 }\n}\n" +
				"struct A {\nvar a: Int { 4 }\n}\n",
			index:     []indexedMember{{"Array", "a", 2}, {"A", "a", 7}},
			want:      []string{"A.a = 4"},
			ambiguous: []string{"[Int].a = 1"},
		},
		{
			name:   "members that a thunk cannot replace",
			source: "struct A {\nvar a: Int { get { 1 } }\n}\nprotocol P {\nvar b: Int { get }\n}\nextension P {\nvar b: Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a", 1}, {"P", "b", 4}, {"P", "b", 7}},
			want:   []string{"P.b = 2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, t.TempDir(), "Hoge.swift", tt.source)
			file, err := DependencyFile(path, indexOf(path, tt.index...), "")
			if err != nil {
				t.Fatal(err)
			}
			if got := memberBodies(file.Types); !slices.Equal(got, tt.want) {
				t.Errorf("members = %q\nwant %q", got, tt.want)
			}
			if got := memberBodies(file.Ambiguous); !slices.Equal(got, tt.ambiguous) {
				t.Errorf("ambiguous members = %q\nwant %q", got, tt.ambiguous)
			}
		})
	}
}

// Thunks are compiled with the flags of the app's module only.
func TestDependencyFile_ForeignFlags(t *testing.T) {
	t.Parallel()
	const source = "struct A {\n" +
		"var a: Int { 1 }\n" +
		"var b: Int {\n#if HOGE\n1\n#else\n2\n#endif\n}\n" +
		"var c: () async -> Void { {} }\n" +
		"}\n"
	path := writeTemp(t, t.TempDir(), "Hoge.swift", source)
	index := indexOf(path, indexedMember{"A", "a", 2}, indexedMember{"A", "b", 3}, indexedMember{"A", "c", 10})
	for module, want := range map[string]int{"Hoge": 3, "": 3, "App": 1} {
		file, err := DependencyFile(path, index, module)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(file.Members()); got != want {
			t.Errorf("replaced members with the flags of module %q = %d, want %d", module, got, want)
		}
	}
}

func TestFileThunkData_Update(t *testing.T) {
	t.Parallel()
	const source = "import Hoge\nstruct A {\nvar a: Int { 1 }\nfunc b() -> Int { 2 }\n}\n"
	tests := []struct {
		name        string
		old, new    string
		flagsModule string
		want        []string // nil = needs a rebuild
	}{
		{name: "other bodies and lines", old: "{ 1 }\n", new: "{\n3\n}\n", want: []string{"A.a = 3", "A.b() = 2"}},
		{name: "body of a method", old: "{ 2 }", new: "{ 4 }", want: []string{"A.a = 1", "A.b() = 4"}},
		{name: "#if in a body", old: "{ 1 }", new: "{\n#if HOGE\n1\n#endif\n}", want: []string{"A.a = #if HOGE\n1\n#endif", "A.b() = 2"}},
		{name: "#if in a body of another module", old: "{ 1 }", new: "{\n#if HOGE\n1\n#endif\n}", flagsModule: "App"},
		{name: "new member in front", old: "var a", new: "var c: Int { 3 }\nvar a"},
		{name: "removed member", old: "func b() -> Int { 2 }\n", new: ""},
		{name: "renamed type", old: "struct A", new: "struct B"},
		{name: "new selector", old: "func b()", new: "func b(c: Int)"},
		{name: "body that a thunk cannot contain", old: "{ 1 }", new: "{ get { 1 } }"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := writeTemp(t, dir, "Hoge.swift", source)
			file, err := DependencyFile(path, indexOf(path, indexedMember{"A", "a", 3}, indexedMember{"A", "b()", 4}), tt.flagsModule)
			if err != nil {
				t.Fatal(err)
			}
			writeTemp(t, dir, "Hoge.swift", strings.Replace(source, tt.old, tt.new, 1))

			updated, err := file.Update()
			if tt.want == nil {
				if err == nil {
					t.Errorf("Update() = %q, want an error", memberBodies(updated.Types))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := memberBodies(updated.Types); !slices.Equal(got, tt.want) {
				t.Errorf("members = %q, want %q", got, tt.want)
			}
			if !slices.Equal(updated.Imports, []string{"import Hoge"}) {
				t.Errorf("imports = %q, want those of the file", updated.Imports)
			}
			if got := memberBodies(file.Types); !slices.Equal(got, []string{"A.a = 1", "A.b() = 2"}) {
				t.Errorf("Update changed the original to %q", got)
			}
		})
	}
}

func TestFileThunkData_Update_Imports(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := writeTemp(t, dir, "Hoge.swift", "import Hoge\n")
	file, err := DependencyFile(path, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	writeTemp(t, dir, "Hoge.swift", "import Fuga\n")
	if updated, err := file.Update(); err != nil || !slices.Equal(updated.Imports, []string{"import Fuga"}) {
		t.Errorf("Update() = %+v, %v, want the import of Fuga", updated, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if updated, err := file.Update(); err == nil {
		t.Errorf("Update() of a missing file = %+v, want an error", updated)
	}
}

func TestFileThunkData_Restrict(t *testing.T) {
	t.Parallel()
	member := func(position int) Replacement { return Replacement{Member: position} }
	file := FileThunkData{
		AbsPath: "/src/Hoge.swift",
		Types: []TypeInfo{
			{
				Name:       "A",
				Properties: []PropertyInfo{{Name: "a", Replacement: member(0)}, {Name: "b", Replacement: member(1)}},
				Methods:    []MethodInfo{{Name: "c", Selector: "c(d:)", Replacement: member(2)}, {Name: "c", Selector: "c(e:)", Replacement: member(3)}},
			},
			{Name: "B", Properties: []PropertyInfo{{Name: "a", Replacement: member(4)}}},
		},
		Ambiguous: []TypeInfo{{Name: "B", Properties: []PropertyInfo{{Name: "b", Replacement: member(5)}, {Name: "c", Replacement: member(6)}}}},
	}
	all := memberBodies(file.Types)

	restricted := file.Restrict(map[int]bool{1: true, 2: true, 5: true})
	if got, want := memberBodies(restricted.Types), []string{"A.b = ", "A.c(d:) = "}; !slices.Equal(got, want) {
		t.Errorf("Restrict() keeps %q, want %q", got, want)
	}
	if len(restricted.Types) != 1 || restricted.Ambiguous != nil || restricted.AbsPath != file.AbsPath {
		t.Errorf("Restrict() = %+v, want the file with only A", restricted)
	}

	// The members had other positions in the old version, which also had more of them.
	old := FileThunkData{Types: []TypeInfo{
		{Name: "B", Properties: []PropertyInfo{{Name: "a", Replacement: member(1)}, {Name: "b", Replacement: member(2)}, {Name: "gone", Replacement: member(3)}}},
		{Name: "A", Methods: []MethodInfo{{Name: "c", Selector: "c(e:)", Replacement: member(0)}}},
	}}
	common := file.RestrictToNamesIn(old)
	if got, want := memberBodies(common.Types), []string{"A.c(e:) = ", "B.a = "}; !slices.Equal(got, want) {
		t.Errorf("RestrictToNamesIn() keeps %q, want %q", got, want)
	}
	if got, want := memberBodies(common.Ambiguous), []string{"B.b = "}; !slices.Equal(got, want) {
		t.Errorf("RestrictToNamesIn() keeps %q as ambiguous, want %q", got, want)
	}
	if got := memberBodies(file.Types); !slices.Equal(got, all) {
		t.Errorf("the original has the members %q afterwards, want %q", got, all)
	}
}

// The Index Store does not report access levels reliably.
func TestDependencyFile_AccessLevel(t *testing.T) {
	t.Parallel()
	path := writeTemp(t, t.TempDir(), "Hoge.swift", "private struct A {\nvar a: Int { 1 }\n}\nextension B {\nvar b: Int { 1 }\n}\n")
	cache := indexOf(path, indexedMember{"A", "a", 2}, indexedMember{"B", "b", 5})
	for _, typ := range cache.FileData(path).GetTypes() {
		typ.AccessLevel = "public"
	}
	file, err := DependencyFile(path, cache, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, typ := range file.Types {
		got[typ.Name] = typ.AccessLevel
	}
	if want := map[string]string{"A": "private", "B": "public"}; !maps.Equal(got, want) {
		t.Errorf("access levels = %v, want %v", got, want)
	}
}

// Editors on Windows and some generators write CRLF. Compiler errors are traced back to members
// by line, so the lines have to be right.
func TestDependencyFile_WindowsLineEndings(t *testing.T) {
	t.Parallel()
	source := strings.ReplaceAll("struct A {\nvar a: Int {\n1\n}\nvar b: Int {\n2\n}\n}\n", "\n", "\r\n")
	path := writeTemp(t, t.TempDir(), "Hoge.swift", source)
	file, err := DependencyFile(path, indexOf(path, indexedMember{"A", "a", 2}, indexedMember{"A", "b", 5}), "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := memberBodies(file.Types), []string{"A.a = 1", "A.b = 2"}; !slices.Equal(got, want) {
		t.Fatalf("members = %q, want %q", got, want)
	}
	for i, want := range []struct{ line, bodyLine int }{{2, 3}, {5, 6}} {
		if p := file.Types[0].Properties[i]; p.Line != want.line || p.BodyLine != want.bodyLine {
			t.Errorf("%s is at line %d with its body at %d, want %d and %d", p.Name, p.Line, p.BodyLine, want.line, want.bodyLine)
		}
	}
}
