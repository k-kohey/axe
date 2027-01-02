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
// with " =" are stored properties. "static " in front of the name makes it a static member. Without
// a type, it is a function or variable at the top level.
type indexedMember struct {
	typeName, name string
	line           int32
}

// indexOf returns a cache in which the file at path has the given members.
func indexOf(path string, members ...indexedMember) *IndexStoreCache {
	data := &pb.IndexFileData{FilePath: path, ModuleName: "Hoge"}
	types := make(map[string]*pb.IndexTypeInfo)
	for _, m := range members {
		name, static := strings.CutPrefix(m.name, "static ")
		name, stored := strings.CutSuffix(name, " =")
		isFunction := strings.HasSuffix(name, ")") && !strings.HasPrefix(name, "subscript(")
		info := &pb.IndexMemberInfo{Name: name, Line: m.line, IsComputed: !isFunction && !stored}
		switch {
		case m.typeName == "" && isFunction:
			info.Kind = pb.MemberKind_MEMBER_KIND_FUNCTION
		case m.typeName == "":
			info.Kind = pb.MemberKind_MEMBER_KIND_VARIABLE
		case static && isFunction:
			info.Kind = pb.MemberKind_MEMBER_KIND_STATIC_METHOD
		case static:
			info.Kind = pb.MemberKind_MEMBER_KIND_STATIC_PROPERTY
		case isFunction:
			info.Kind = pb.MemberKind_MEMBER_KIND_INSTANCE_METHOD
		default:
			info.Kind = pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY
		}
		if m.typeName == "" {
			data.Globals = append(data.Globals, info)
			continue
		}
		if types[m.typeName] == nil {
			types[m.typeName] = &pb.IndexTypeInfo{Name: m.typeName, Kind: pb.TypeKind_TYPE_KIND_STRUCT}
			data.Types = append(data.Types, types[m.typeName])
		}
		types[m.typeName].Members = append(types[m.typeName].Members, info)
	}
	return NewIndexStoreCache(map[string]*pb.IndexFileData{path: data}, nil)
}

// memberBodies returns "Type.member = body" for every member, in source order. Bodies of accessors
// follow their name, as in "Type.member = get 1, set 2".
func memberBodies(types []TypeInfo) []string {
	byPosition := make(map[int]string)
	for _, t := range types {
		for _, m := range t.Members {
			var bodies []string
			for _, b := range m.Bodies {
				bodies = append(bodies, strings.TrimPrefix(b.Accessor+" "+b.Source, " "))
			}
			text := t.FullName(m) + " = " + strings.Join(bodies, ", ")
			if m.Static {
				text = "static " + text
			}
			byPosition[m.Position] = text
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
			name:   "escaped names with parentheses",
			source: "struct A {\n\nvar `a (b) c`: Int { 1 }\nfunc `d (e) f`(g: Int) -> Int { 2 }\nstatic func `h (i)`() -> Int { 3 }\n}\n",
			index:  []indexedMember{{"A", "a (b) c", 2}, {"A", "d (e) f(g:)", 3}, {"A", "static h (i)()", 4}},
			want:   []string{"A.`a (b) c` = 1", "A.`d (e) f`(g:) = 2", "static A.`h (i)`() = 3"},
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
			source: "struct A {\nvar a: Int { _read { yield 1 } }\n}\nprotocol P {\nvar b: Int { get }\n}\nextension P {\nvar b: Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a", 1}, {"P", "b", 4}, {"P", "b", 7}},
			want:   []string{"P.b = 2"},
		},
		{
			name:   "static and instance members with the same name",
			source: "struct A {\n\nstatic var a: Int { 1 }\nvar a: Int { 2 }\nstatic func b() {3}\nfunc b() {4}\n}\n",
			index:  []indexedMember{{"A", "a", 3}, {"A", "static a", 2}, {"A", "static b()", 4}, {"A", "b()", 5}},
			want:   []string{"static A.a = 1", "A.a = 2", "static A.b() = 3", "A.b() = 4"},
		},
		{
			name:   "static member that is not built yet",
			source: "struct A {\nstatic var a: Int { 1 }\nvar a: Int { 2 }\n}\n",
			index:  []indexedMember{{"A", "a", 2}},
			want:   []string{"A.a = 2"},
		},
		{
			// The Index Store does not tell that a subscript is static.
			name:   "subscripts",
			source: "struct A {\n\nsubscript(a: Int) -> Int { 1 }\nstatic subscript(b b: Int) -> Int { 2 }\nvar `subscript`: Int { 3 }\n}\n",
			index:  []indexedMember{{"A", "subscript(_:)", 2}, {"A", "subscript(b:)", 3}, {"A", "subscript", 4}},
			want:   []string{"A.subscript(_:) = 1", "static A.subscript(b:) = 2", "A.`subscript` = 3"},
		},
		{
			name:   "accessors",
			source: "struct A {\nvar a: Int { get { 1 } set(b) { 2 } }\nsubscript(a: Int) -> Int { get { 3 } nonmutating set { 4 } }\n}\n",
			index:  []indexedMember{{"A", "a", 1}, {"A", "subscript(_:)", 2}},
			want:   []string{"A.a = get 1, set(b) 2", "A.subscript(_:) = get 3, nonmutating set 4"},
		},
		{
			name:   "top level",
			source: "\nfunc a() -> Int { 1 }\nvar b: Int { 2 }\nlet c = 3\nstruct A {\nfunc a() -> Int { 4 }\n}\n",
			index:  []indexedMember{{"", "a()", 1}, {"", "b", 2}, {"", "c =", 3}, {"A", "a()", 5}},
			want:   []string{"a() = 1", "b = 2", "A.a() = 4"},
		},
		{
			// Only the type of an extension can have another name in the index.
			name:      "function at the top level that is not built yet",
			source:    "\nfunc a() -> Int { 1 }\nextension [Int] {\nfunc a() -> Int { 2 }\n}\n",
			index:     []indexedMember{{"Array", "a()", 2}},
			ambiguous: []string{"[Int].a() = 2"},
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
		"var d: Int { get { 1 } set {\n#if HOGE\n#endif\n} }\n" +
		"subscript(e: Int) -> Int { 1 }\n" +
		"subscript(f f: Int) -> () async -> Void { {} }\n" +
		"subscript(g g: () async -> Void) -> Int { 1 }\n" +
		"var h: Int { get async { 1 } }\n" +
		"func i() async -> Int { 1 }\n" +
		"}\n"
	path := writeTemp(t, t.TempDir(), "Hoge.swift", source)
	index := indexOf(path, indexedMember{"A", "a", 2}, indexedMember{"A", "b", 3}, indexedMember{"A", "c", 10},
		indexedMember{"A", "d", 11}, indexedMember{"A", "subscript(_:)", 15}, indexedMember{"A", "subscript(f:)", 16},
		indexedMember{"A", "subscript(g:)", 17}, indexedMember{"A", "h", 18}, indexedMember{"A", "i()", 19})
	all := []string{"a", "b", "c", "d", "subscript(_:)", "subscript(f:)", "subscript(g:)", "h", "i()"}
	for module, want := range map[string][]string{"Hoge": all, "": all, "App": {"a", "subscript(_:)", "h", "i()"}} {
		file, err := DependencyFile(path, index, module)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range file.Types[0].Members {
			got = append(got, m.Selector)
		}
		if !slices.Equal(got, want) {
			t.Errorf("replaced members with the flags of module %q = %q, want %q", module, got, want)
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
		{name: "member that became static", old: "var a", new: "static var a"},
		{name: "method that became a property", old: "func b() -> Int", new: "var b: Int"},
		{name: "explicit accessor", old: "{ 1 }", new: "{ get { 3 } }", want: []string{"A.a = get 3", "A.b() = 2"}},
		{name: "accessor that a thunk cannot contain", old: "{ 1 }", new: "{ _read { yield 1 } }"},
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
	member := func(position int, selector string) Member { return Member{Position: position, Selector: selector} }
	static := func(m Member) Member {
		m.Static = true
		return m
	}
	file := FileThunkData{
		AbsPath: "/src/Hoge.swift",
		Types: []TypeInfo{
			{Name: "A", Members: []Member{member(0, "a"), member(1, "b"), member(2, "c(d:)"), member(3, "c(e:)")}},
			{Name: "B", Members: []Member{member(4, "a"), static(member(7, "a"))}},
			{Members: []Member{member(8, "a"), member(9, "b()")}},
		},
		Ambiguous: []TypeInfo{{Name: "B", Members: []Member{member(5, "b"), member(6, "c")}}},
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
		{Name: "B", Members: []Member{member(1, "a"), member(2, "b"), member(3, "gone")}},
		{Name: "A", Members: []Member{member(0, "c(e:)")}},
		{Members: []Member{member(4, "b()")}},
	}}
	common := file.RestrictToNamesIn(old)
	if got, want := memberBodies(common.Types), []string{"A.c(e:) = ", "B.a = ", "b() = "}; !slices.Equal(got, want) {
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
		if m := file.Types[0].Members[i]; m.Line != want.line || m.Bodies[0].Line != want.bodyLine {
			t.Errorf("%s is at line %d with its body at %d, want %d and %d", m.Name, m.Line, m.Bodies[0].Line, want.line, want.bodyLine)
		}
	}
}
