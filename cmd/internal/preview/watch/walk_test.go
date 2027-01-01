package watch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWalkSwift(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		root  string // below a temporary directory
		files []string
		want  []string // files, relative to root
		dirs  []string
	}{
		{"empty", "App", nil, nil, nil},
		{
			"nested", "App",
			[]string{"App.swift", "Sources/A.swift", "Sources/B.swift", "Sources/Views/C.swift"},
			[]string{"App.swift", "Sources/A.swift", "Sources/B.swift", "Sources/Views/C.swift"},
			[]string{".", "Sources", "Sources/Views"},
		},
		{"other files", "App", []string{"README.md", "Sources/main.go"}, nil, nil},
		{
			"build artifacts", "App",
			[]string{".build/A.swift", "Sources/.hidden/A.swift", "build/A.swift", "DerivedData/A.swift", "builder/A.swift"},
			[]string{"builder/A.swift"}, []string{"builder"},
		},
		// The name of the project itself says nothing.
		{"project named build", "build", []string{"A.swift"}, []string{"A.swift"}, []string{"."}},
		{"hidden project", ".hoge", []string{"A.swift", ".build/B.swift"}, []string{"A.swift"}, []string{"."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := filepath.Join(t.TempDir(), tt.root)
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range tt.files {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, path)
			}
			under := func(names []string) (paths []string) {
				for _, name := range names {
					paths = append(paths, filepath.Join(root, name))
				}
				return paths
			}

			if got, err := WalkSwiftFiles(root); err != nil || !slices.Equal(got, under(tt.want)) {
				t.Errorf("WalkSwiftFiles() = %q, %v, want %q", got, err, under(tt.want))
			}
			if got, err := WalkSwiftDirs(root); err != nil || !slices.Equal(got, under(tt.dirs)) {
				t.Errorf("WalkSwiftDirs() = %q, %v, want %q", got, err, under(tt.dirs))
			}
		})
	}
}

func TestWalkSwift_MissingRoot(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "gone")
	if _, err := WalkSwiftFiles(root); err == nil {
		t.Error("WalkSwiftFiles must fail")
	}
	if _, err := WalkSwiftDirs(root); err == nil {
		t.Error("WalkSwiftDirs must fail")
	}
}

func TestWalkSwiftFiles_SkipsUnreadableDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "a"), 0o000); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "b.swift")
	write(t, path)
	if got, err := WalkSwiftFiles(root); err != nil || !slices.Equal(got, []string{path}) {
		t.Errorf("WalkSwiftFiles() = %q, %v, want %q", got, err, path)
	}
}
