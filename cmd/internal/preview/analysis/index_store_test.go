package analysis

import (
	"os"
	"path/filepath"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

func TestIndexStoreCache_ReferencedTypes(t *testing.T) {
	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			"/project/A.swift": {
				FilePath:            "/project/A.swift",
				ReferencedTypeNames: []string{"BType", "CType"},
				DefinedTypeNames:    []string{"AType"},
			},
		},
		typeMap: map[string][]string{},
	}

	refs := cache.ReferencedTypes("/project/A.swift")
	if len(refs) != 2 {
		t.Fatalf("ReferencedTypes count = %d, want 2", len(refs))
	}
	if refs[0] != "BType" || refs[1] != "CType" {
		t.Errorf("ReferencedTypes = %v, want [BType CType]", refs)
	}
}

func TestIndexStoreCache_DefinedTypes(t *testing.T) {
	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			"/project/A.swift": {
				FilePath:            "/project/A.swift",
				ReferencedTypeNames: []string{},
				DefinedTypeNames:    []string{"AType", "AHelper"},
			},
		},
		typeMap: map[string][]string{},
	}

	defs := cache.DefinedTypes("/project/A.swift")
	if len(defs) != 2 {
		t.Fatalf("DefinedTypes count = %d, want 2", len(defs))
	}
}

func TestIndexStoreCache_ReferencedTypes_UnknownFile(t *testing.T) {
	cache := &IndexStoreCache{
		files:   map[string]*pb.IndexFileData{},
		typeMap: map[string][]string{},
	}

	refs := cache.ReferencedTypes("/project/Unknown.swift")
	if refs != nil {
		t.Errorf("expected nil for unknown file, got %v", refs)
	}
}

func TestIndexStoreCache_TypeFileMultiMap(t *testing.T) {
	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{},
		typeMap: map[string][]string{
			"FooView":  {"/project/Foo.swift"},
			"BarModel": {"/project/Bar.swift"},
		},
	}

	tm := cache.TypeFileMultiMap()
	if len(tm) != 2 {
		t.Fatalf("TypeFileMultiMap size = %d, want 2", len(tm))
	}
	if tm["FooView"][0] != "/project/Foo.swift" {
		t.Errorf("FooView = %v, want /project/Foo.swift", tm["FooView"])
	}
}

func TestIndexStoreCache_FileModuleName(t *testing.T) {
	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			"/project/A.swift": {
				FilePath:   "/project/A.swift",
				ModuleName: "MainApp",
			},
			"/lib/B.swift": {
				FilePath:   "/lib/B.swift",
				ModuleName: "HelperLib",
			},
		},
		typeMap: map[string][]string{},
	}

	if got := cache.FileModuleName("/project/A.swift"); got != "MainApp" {
		t.Errorf("FileModuleName(A.swift) = %q, want %q", got, "MainApp")
	}
	if got := cache.FileModuleName("/lib/B.swift"); got != "HelperLib" {
		t.Errorf("FileModuleName(B.swift) = %q, want %q", got, "HelperLib")
	}
	if got := cache.FileModuleName("/unknown.swift"); got != "" {
		t.Errorf("FileModuleName(unknown) = %q, want empty", got)
	}
}

func TestIndexStoreCache_LookupHandlesPrivateTmpAlias(t *testing.T) {
	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			"/tmp/project/A.swift": {
				FilePath:            "/tmp/project/A.swift",
				ModuleName:          "FeatureUI",
				ReferencedTypeNames: []string{"Dependency"},
				DefinedTypeNames:    []string{"FeatureView"},
			},
		},
		typeMap: map[string][]string{},
	}

	path := "/private/tmp/project/A.swift"
	if got := cache.FileModuleName(path); got != "FeatureUI" {
		t.Fatalf("FileModuleName = %q, want FeatureUI", got)
	}
	if got := cache.ReferencedTypes(path); len(got) != 1 || got[0] != "Dependency" {
		t.Fatalf("ReferencedTypes = %v, want [Dependency]", got)
	}
	if got := cache.DefinedTypes(path); len(got) != 1 || got[0] != "FeatureView" {
		t.Fatalf("DefinedTypes = %v, want [FeatureView]", got)
	}
}

func TestRespellUnder(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link, other := filepath.Join(dir, "real"), filepath.Join(dir, "link"), filepath.Join(dir, "realOther")
	for _, d := range []string{filepath.Join(real, "Sources"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	inProject, outside := filepath.Join("Sources", "HogeView.swift"), filepath.Join(other, "FugaView.swift")
	for _, f := range []string{filepath.Join(real, inProject), outside} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A symlinked file keeps the path it has in the project.
	linkedFile := filepath.Join(real, "Linked.swift")
	if err := os.Symlink(filepath.Join(real, inProject), linkedFile); err != nil {
		t.Fatal(err)
	}

	tests := []struct{ name, root, path, want string }{
		{"recorded with the real path", link, filepath.Join(real, inProject), filepath.Join(link, inProject)},
		{"recorded through the symlink", real, filepath.Join(link, inProject), filepath.Join(real, inProject)},
		{"same spelling", link, filepath.Join(link, inProject), filepath.Join(link, inProject)},
		{"symlinked file", real, linkedFile, linkedFile},
		{"outside the root", real, outside, outside},
		{"deleted file", link, filepath.Join(real, "Gone.swift"), filepath.Join(real, "Gone.swift")},
		{"no root", "", filepath.Join(real, inProject), filepath.Join(real, inProject)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := respellUnder(tt.root, real, tt.path); got != tt.want {
				t.Errorf("respellUnder(%q, %q) = %q, want %q", tt.root, tt.path, got, tt.want)
			}
		})
	}
}

func TestBuildTransitiveDeps_WithCache(t *testing.T) {
	// Test BFS using IndexStoreCache instead of SwiftFileParser.
	target := filepath.Join("/project", "ContentView.swift")
	dep := filepath.Join("/project", "ChildView.swift")

	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			target: {
				FilePath:            target,
				ReferencedTypeNames: []string{"ChildView"},
				DefinedTypeNames:    []string{"ContentView"},
			},
			dep: {
				FilePath:            dep,
				ReferencedTypeNames: nil,
				DefinedTypeNames:    []string{"ChildView"},
			},
		},
		typeMap: map[string][]string{
			"ContentView": {target},
			"ChildView":   {dep},
		},
	}

	graph, err := BuildTransitiveDeps(
		t.Context(), target, cache.TypeFileMultiMap(), cache,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !graph.Contains(target) {
		t.Error("graph should include target file")
	}
	if !graph.Contains(dep) {
		t.Error("graph should include dependency file")
	}
	if graph.Len() != 2 {
		t.Errorf("graph size = %d, want 2", graph.Len())
	}
}

func TestBuildTransitiveDeps_CacheTransitive(t *testing.T) {
	a := filepath.Join("/project", "A.swift")
	b := filepath.Join("/project", "B.swift")
	c := filepath.Join("/project", "C.swift")

	cache := &IndexStoreCache{
		files: map[string]*pb.IndexFileData{
			a: {
				FilePath:            a,
				ReferencedTypeNames: []string{"BType"},
				DefinedTypeNames:    []string{"AType"},
			},
			b: {
				FilePath:            b,
				ReferencedTypeNames: []string{"CType"},
				DefinedTypeNames:    []string{"BType"},
			},
			c: {
				FilePath:            c,
				ReferencedTypeNames: nil,
				DefinedTypeNames:    []string{"CType"},
			},
		},
		typeMap: map[string][]string{
			"AType": {a},
			"BType": {b},
			"CType": {c},
		},
	}

	graph, err := BuildTransitiveDeps(
		t.Context(), a, cache.TypeFileMultiMap(), cache,
	)
	if err != nil {
		t.Fatal(err)
	}

	if graph.Len() != 3 {
		t.Errorf("graph size = %d, want 3", graph.Len())
	}

	direct := graph.DirectDeps()
	if len(direct) != 1 {
		t.Fatalf("DirectDeps count = %d, want 1, got %v", len(direct), direct)
	}
	if direct[0] != filepath.Clean(b) {
		t.Errorf("DirectDeps[0] = %q, want %q", direct[0], filepath.Clean(b))
	}
}
