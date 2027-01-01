package watch

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
)

// DirLister abstracts directory listing for Swift source discovery.
// The production implementation uses git for efficiency, and because it knows what is generated.
type DirLister interface {
	// SwiftDirs returns the directories below root that have Swift files.
	SwiftDirs(ctx context.Context, root string) ([]string, error)
	// IgnoredDirs returns those of dirs, which are below root, that are not part of the sources.
	IgnoredDirs(ctx context.Context, root string, dirs []string) ([]string, error)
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
			if isArtifactDir(d.Name()) {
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

// isArtifactDir reports whether directories with this name usually hold dependencies or build
// outputs, or belong to a tool, like .git.
func isArtifactDir(name string) bool {
	return strings.HasPrefix(name, ".") || name == "build" || name == "DerivedData"
}
