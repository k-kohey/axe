package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// The user and Xcode can spell the path of the same file in different ways.
func TestIndexStoreCache_Lookup(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Hoge.swift", "Fuga.swift"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	hoge := filepath.Join(dir, "Hoge.swift")
	tests := []struct {
		name, recorded, path string
		found                bool
	}{
		{"same", hoge, hoge, true},
		{"not clean", hoge, dir + "/./Hoge.swift", true},
		{"relative", hoge, "Hoge.swift", true},
		{"through a symlink", hoge, filepath.Join(link, "Hoge.swift"), true},
		{"/tmp recorded", "/tmp/axe-gone/A.swift", "/private/tmp/axe-gone/A.swift", true},
		{"/private/tmp recorded", "/private/tmp/axe-gone/A.swift", "/tmp/axe-gone/A.swift", true},
		{"another file", hoge, filepath.Join(dir, "Fuga.swift"), false},
		{"no file", hoge, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := &pb.IndexFileData{ModuleName: "HogeUI", ReferencedTypeNames: []string{"Fuga"}, DefinedTypeNames: []string{"Hoge"}}
			index := NewIndexStoreCache(map[string]*pb.IndexFileData{tt.recorded: data}, nil)
			var module string
			var referenced, defined []string
			want := (*pb.IndexFileData)(nil)
			if tt.found {
				module, referenced, defined, want = "HogeUI", []string{"Fuga"}, []string{"Hoge"}, data
			}
			if got := index.FileData(tt.path); got != want {
				t.Errorf("FileData() = %v, want %v", got, want)
			}
			if got := index.FileModuleName(tt.path); got != module {
				t.Errorf("FileModuleName() = %q, want %q", got, module)
			}
			if got := index.ReferencedTypes(tt.path); !slices.Equal(got, referenced) {
				t.Errorf("ReferencedTypes() = %q, want %q", got, referenced)
			}
			if got := index.DefinedTypes(tt.path); !slices.Equal(got, defined) {
				t.Errorf("DefinedTypes() = %q, want %q", got, defined)
			}
		})
	}
}

func TestIndexSourceRoot(t *testing.T) {
	t.Parallel()
	for root, want := range map[string]string{
		"/private/tmp/axe-gone": "/tmp/axe-gone",
		"/tmp/axe-gone":         "/tmp/axe-gone",
		"/src/axe-gone":         "/src/axe-gone",
		"/src/private/tmp/axe":  "/src/private/tmp/axe",
	} {
		if got := IndexSourceRoot(root); got != want {
			t.Errorf("IndexSourceRoot(%s) = %s, want %s", root, got, want)
		}
	}
}

func TestRespellUnder(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			if got := respellUnder(tt.root, real, tt.path); got != tt.want {
				t.Errorf("respellUnder(%q, %q) = %q, want %q", tt.root, tt.path, got, tt.want)
			}
		})
	}
}
