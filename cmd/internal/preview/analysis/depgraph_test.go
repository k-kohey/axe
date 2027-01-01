package analysis

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// indexOfTypes returns an index in which the files refer to the given types. A type T is defined
// in /src/T.swift, unless definedIn has other files for it. related has the other parts of the types
// in a file.
func indexOfTypes(refs, definedIn, related map[string][]string) *IndexStoreCache {
	files := make(map[string]*pb.IndexFileData)
	typeMap := make(map[string][]string)
	for path, types := range refs {
		files[path] = &pb.IndexFileData{FilePath: path, ReferencedTypeNames: types, RelatedFiles: related[path]}
	}
	for _, name := range []string{"A", "B", "C", "D"} {
		typeMap[name] = []string{"/src/" + name + ".swift"}
	}
	maps.Copy(typeMap, definedIn)
	return NewIndexStoreCache(files, typeMap)
}

func TestResolveTransitiveDependencies(t *testing.T) {
	t.Parallel()
	const a, b, c, d = "/src/A.swift", "/src/B.swift", "/src/C.swift", "/src/D.swift"
	const aExtension, bExtension = "/src/A+Header.swift", "/src/B+Header.swift"
	tests := []struct {
		name      string
		target    string // a if empty
		refs      map[string][]string
		definedIn map[string][]string
		related   map[string][]string
		want      [][]string // dependencies that are 1, 2, ... steps away
	}{
		{name: "none", refs: map[string][]string{a: nil}},
		{name: "file that is not built yet"},
		{
			name: "chain",
			refs: map[string][]string{a: {"B"}, b: {"C"}, c: {"D"}},
			want: [][]string{{b}, {c}, {d}},
		},
		{
			name: "shortest way counts",
			refs: map[string][]string{a: {"B", "D"}, b: {"C"}, c: {"D"}, d: {"C"}},
			want: [][]string{{b, d}, {c}},
		},
		{
			name: "cycle and own types",
			refs: map[string][]string{a: {"A", "B"}, b: {"A", "B"}},
			want: [][]string{{b}},
		},
		{
			name: "type of a framework",
			refs: map[string][]string{a: {"Text", "B"}},
			want: [][]string{{b}},
		},
		{
			name:      "type that two modules define",
			refs:      map[string][]string{a: {"B"}},
			definedIn: map[string][]string{"B": {"/src/new/B.swift", "/src/old/B.swift"}},
			want:      [][]string{{"/src/new/B.swift", "/src/old/B.swift"}},
		},
		{
			name:    "extension of the target, and what only the extension uses",
			refs:    map[string][]string{a: nil, aExtension: {"B"}, b: {"C"}},
			related: map[string][]string{a: {aExtension}, aExtension: {a}},
			want:    [][]string{{aExtension}, {b}, {c}},
		},
		{
			name:    "extension of a dependency",
			refs:    map[string][]string{a: {"B"}, b: nil, bExtension: nil},
			related: map[string][]string{b: {bExtension}, bExtension: {b}, c: {"/src/C+Header.swift"}},
			want:    [][]string{{b}, {bExtension}},
		},
		{
			name:    "the target extends a type",
			target:  bExtension,
			refs:    map[string][]string{bExtension: nil, b: {"C"}},
			related: map[string][]string{b: {bExtension}, bExtension: {b}},
			want:    [][]string{{b}, {c}},
		},
		{
			name:      "several spellings of a path",
			refs:      map[string][]string{a: {"B", "C"}, b: {"D"}},
			definedIn: map[string][]string{"B": {"/src/x/../B.swift"}, "C": {"/src//B.swift"}},
			want:      [][]string{{b}, {d}},
		},
		{
			// Xcode records /tmp. The target must not become its own dependency.
			name:      "target with another path in the index",
			target:    "/private/tmp/axe/A.swift",
			refs:      map[string][]string{"/tmp/axe/A.swift": {"B"}, b: {"A"}},
			definedIn: map[string][]string{"A": {"/tmp/axe/A.swift"}},
			want:      [][]string{{b}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			target := tt.target
			if target == "" {
				target = a
			}
			graph, direct, err := ResolveTransitiveDependencies(t.Context(), target, indexOfTypes(tt.refs, tt.definedIn, tt.related))
			if err != nil {
				t.Fatal(err)
			}
			check := func(what string, got, want []string) {
				t.Helper()
				if slices.Sort(got); !slices.Equal(got, want) {
					t.Errorf("%s = %q, want %q", what, got, want)
				}
			}
			var all []string
			check("dependencies up to 0 steps", graph.DepsUpTo(0), nil)
			for i, files := range tt.want {
				all = append(all, files...)
				slices.Sort(all)
				check("dependencies up to some steps", graph.DepsUpTo(i+1), all)
				if i == 0 {
					check("direct dependencies", direct, files)
				}
			}
			check("all dependencies", graph.DepsUpTo(-1), all)
			all = append(all, target)
			slices.Sort(all)
			check("files", graph.Files(), all)
			for _, file := range all {
				if !graph.Contains("/src/.." + file) {
					t.Errorf("the graph does not contain %s", file)
				}
			}
			if graph.Contains("/src/Other.swift") || graph.Len() != len(all) {
				t.Errorf("the graph has %d files, want %d", graph.Len(), len(all))
			}
		})
	}
}

func TestResolveTransitiveDependencies_Errors(t *testing.T) {
	t.Parallel()
	if _, _, err := ResolveTransitiveDependencies(t.Context(), "/src/A.swift", nil); err == nil {
		t.Error("expected an error without an index")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	index := indexOfTypes(map[string][]string{"/src/A.swift": {"B"}}, nil, nil)
	if _, _, err := ResolveTransitiveDependencies(canceled, "/src/A.swift", index); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}
