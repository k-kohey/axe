package build

import (
	"path/filepath"
	"strings"
	"testing"
)

// The same project has to find its earlier build, however its path is given, and must not get
// the build of another one.
func TestNewProjectDirs(t *testing.T) {
	home, src := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(src)

	dirs := func(path string) ProjectDirs {
		t.Helper()
		d, err := NewProjectDirs(path)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	relative := dirs("Hoge.xcodeproj")
	abs, err := filepath.Abs("Hoge.xcodeproj")
	if err != nil {
		t.Fatal(err)
	}
	if got := dirs(abs); got != relative {
		t.Errorf("directories for the absolute path = %v, want %v", got, relative)
	}
	if got := dirs("Fuga.xcodeproj"); got.Root == relative.Root || got.Build == relative.Build {
		t.Errorf("two projects share %v", got)
	}
	if caches := filepath.Join(home, "Library", "Caches", "axe"); filepath.Dir(relative.Root) != caches {
		t.Errorf("root = %s, want it in %s", relative.Root, caches)
	}
	if !strings.HasPrefix(relative.Build, relative.Root+"/") {
		t.Errorf("build directory = %s, want it below %s", relative.Build, relative.Root)
	}
}
