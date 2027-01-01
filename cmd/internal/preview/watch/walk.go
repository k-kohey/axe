package watch

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
)

// DirLister abstracts directory listing for Swift source discovery.
// The production implementation uses git ls-files for efficiency.
type DirLister interface {
	SwiftDirs(ctx context.Context, root string) ([]string, error)
}

// WalkSwiftDirs returns the directories of the files that WalkSwiftFiles finds.
func WalkSwiftDirs(root string) ([]string, error) {
	files, err := WalkSwiftFiles(root)
	return DirsOf(files), err
}

// DirsOf returns the directories of the files, each of them once.
func DirsOf(files []string) []string {
	seen := make(map[string]bool)
	var dirs []string
	for _, path := range files {
		if dir := filepath.Dir(path); !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// WalkSwiftFiles is the fallback for non-git projects. It walks the directory tree
// skipping hidden directories and common dependency/build artifact directories, but not root
// itself. Of the directories that cannot be read, only root is an error.
func WalkSwiftFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return nil
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "build" || name == "DerivedData" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".swift") {
			files = append(files, path)
		}
		return nil
	})
	return files, err
}
