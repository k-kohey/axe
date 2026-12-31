package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestSourceList_NamesThatGitQuotes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	dir := filepath.Join(root, "画面")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "一覧 View.swift")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := (&SourceList{}).SwiftFiles(t.Context(), root)
	if want := []string{file}; err != nil || !slices.Equal(files, want) {
		t.Errorf("SwiftFiles() = %q, %v, want %q", files, err, want)
	}
	dirs, err := (&SourceList{}).SwiftDirs(t.Context(), root)
	if err != nil || !slices.Contains(dirs, dir) {
		t.Errorf("SwiftDirs() = %q, %v, want %q in it", dirs, err, dir)
	}
}
