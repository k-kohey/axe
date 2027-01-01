package preview

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-kohey/axe/internal/preview/build"
)

func TestMain(m *testing.M) {
	home, err := temporaryHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// temporaryHome replaces the home directory, where axe keeps files for each project. It shares the
// Swift tools with the real one, since building them takes minutes.
func temporaryHome() (string, error) {
	tools := filepath.Join(build.CacheDir(), "swift-analysis")
	// The path of a socket in the cache has to fit into 104 bytes. os.TempDir is too long for that.
	home, err := os.MkdirTemp("/tmp", "axe")
	if err != nil {
		return "", err
	}
	if err := os.Setenv("HOME", home); err != nil {
		return home, err
	}
	for _, dir := range []string{tools, build.CacheDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return home, err
		}
	}
	return home, os.Symlink(tools, filepath.Join(build.CacheDir(), "swift-analysis"))
}
