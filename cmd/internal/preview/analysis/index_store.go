package analysis

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// IndexStoreCache holds project-wide Index Store data in memory.
// It is loaded once after a build and provides fast lookups for
// type→file mapping, per-file type references, and defined types.
//
// The cache is immutable after construction: callers must not modify
// the maps or slices returned by its accessor methods.
type IndexStoreCache struct {
	mu      sync.RWMutex
	files   map[string]*pb.IndexFileData // filePath → per-file data
	typeMap map[string][]string          // typeName → []filePath

	// sourceRoot is what the paths of the project's files in files start with, resolvedRoot is
	// the same directory without symlinks.
	sourceRoot, resolvedRoot string
}

// NewIndexStoreCache creates an IndexStoreCache from pre-built maps.
// Used by tests that need to construct a cache without invoking the index reader.
func NewIndexStoreCache(files map[string]*pb.IndexFileData, typeMap map[string][]string) *IndexStoreCache {
	return &IndexStoreCache{files: files, typeMap: typeMap}
}

func indexPathCandidates(path string) []string {
	if path == "" {
		return nil
	}

	seen := map[string]bool{}
	var paths []string
	add := func(candidate string) {
		if candidate == "" {
			return
		}
		candidate = filepath.Clean(candidate)
		if !seen[candidate] {
			seen[candidate] = true
			paths = append(paths, candidate)
		}
	}

	add(path)
	if abs, err := filepath.Abs(path); err == nil {
		add(abs)
		if eval, err := filepath.EvalSymlinks(abs); err == nil {
			add(eval)
		}
	}

	for _, candidate := range append([]string(nil), paths...) {
		if suffix, ok := strings.CutPrefix(candidate, "/private/tmp/"); ok {
			add("/tmp/" + suffix)
		}
		if suffix, ok := strings.CutPrefix(candidate, "/tmp/"); ok {
			add("/private/tmp/" + suffix)
		}
	}

	return paths
}

// IndexSourceRoot selects the short alias used by Xcode for a physical Git worktree.
func IndexSourceRoot(root string) string {
	for _, candidate := range indexPathCandidates(root) {
		if len(candidate) < len(root) {
			root = candidate
		}
	}
	return root
}

func (c *IndexStoreCache) fileDataLocked(path string) *pb.IndexFileData {
	// Dependency graphs look up many files by the path from the index. Resolving symbolic links is
	// slow in comparison, so only do it for the others.
	if fd := c.files[filepath.Clean(path)]; fd != nil {
		return fd
	}
	for _, candidate := range indexPathCandidates(path) {
		if fd := c.files[candidate]; fd != nil {
			return fd
		}
	}
	return c.files[respellUnder(c.sourceRoot, c.resolvedRoot, path)]
}

// respellUnder returns path the way it is spelled below root, when it is a file of root that is
// recorded through a different symlink. Xcode records /tmp/App for a project that was opened as
// /private/tmp/App, for example, and the real path for its local packages.
func respellUnder(root, resolvedRoot, path string) string {
	if root == "" || isUnder(root, path) {
		return path
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !isUnder(resolvedRoot, resolved) {
		return path
	}
	return filepath.Join(root, strings.TrimPrefix(resolved, resolvedRoot))
}

func isUnder(root, path string) bool {
	return strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// IndexStoreScope says which files of an Index Store to load, and how.
type IndexStoreScope struct {
	// SourceRoot, if set, limits the files to those under it. Their paths start with SourceRoot as
	// given, so they can be compared with source file paths.
	SourceRoot string
	// WorkingDir is the directory that the build ran in, SourceRoot by default. Index stores written
	// with a file prefix map (e.g. Bazel's -file-prefix-map <execroot>=.) record paths relative to it.
	WorkingDir string
	// AppModule is the module of files that several modules compile, if it is one of them.
	AppModule string
}

func (s IndexStoreScope) workingDir() string {
	return cmp.Or(s.WorkingDir, s.SourceRoot)
}

// LoadIndexStore invokes the extended axe-index-reader and caches all data. All paths must be
// absolute.
func LoadIndexStore(ctx context.Context, indexStorePath string, scope IndexStoreScope) (*IndexStoreCache, error) {
	result, err := readIndexStore(ctx, indexStorePath, scope)
	if err != nil {
		return nil, err
	}

	sourceRoot := scope.SourceRoot
	base := scope.workingDir() // to make relative paths match source file paths
	if base == "" {
		base, _ = os.Getwd()
	}
	resolvedRoot, err := filepath.EvalSymlinks(sourceRoot)
	if err != nil {
		resolvedRoot = sourceRoot
	}
	cache := &IndexStoreCache{
		files:        make(map[string]*pb.IndexFileData, len(result.GetFiles())),
		typeMap:      make(map[string][]string, len(result.GetTypeFileMap())),
		sourceRoot:   sourceRoot,
		resolvedRoot: resolvedRoot,
	}
	localPath := func(p string) string {
		if p == "" {
			return p
		}
		if !filepath.IsAbs(p) && base != "" {
			p = filepath.Join(base, p)
		}
		return respellUnder(sourceRoot, resolvedRoot, p)
	}

	for _, fd := range result.GetFiles() {
		fd.FilePath = localPath(fd.GetFilePath())
		for i, path := range fd.GetRelatedFiles() {
			fd.RelatedFiles[i] = localPath(path)
		}
		cache.files[fd.GetFilePath()] = fd
	}

	for typeName, filePath := range result.GetTypeFileMap() {
		cache.typeMap[typeName] = []string{localPath(filePath)}
	}

	slog.Debug("Loaded index store cache",
		"files", len(cache.files),
		"typeMapEntries", len(cache.typeMap),
	)
	return cache, nil
}

// TypeFileMultiMap returns the type→file mapping for dependency resolution.
func (c *IndexStoreCache) TypeFileMultiMap() map[string][]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.typeMap
}

// ReferencedTypes returns the referenced type names for a file.
func (c *IndexStoreCache) ReferencedTypes(path string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fd := c.fileDataLocked(path)
	if fd == nil {
		return nil
	}
	return fd.GetReferencedTypeNames()
}

// DefinedTypes returns the defined type names for a file.
func (c *IndexStoreCache) DefinedTypes(path string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fd := c.fileDataLocked(path)
	if fd == nil {
		return nil
	}
	return fd.GetDefinedTypeNames()
}

// RelatedFiles returns the other files with parts of the types that a file defines or extends, and
// those that declare what it uses in an extension or at the top level.
func (c *IndexStoreCache) RelatedFiles(path string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fileDataLocked(path).GetRelatedFiles()
}

// FileData returns the per-file Index Store data for the given path.
// Returns nil if the file is not in the cache.
func (c *IndexStoreCache) FileData(path string) *pb.IndexFileData {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fileDataLocked(path)
}

// FileModuleName returns the Swift module name for the given file path.
// Returns empty string if the file is not in the cache or has no module info.
func (c *IndexStoreCache) FileModuleName(path string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fd := c.fileDataLocked(path)
	if fd == nil {
		return ""
	}
	return fd.GetModuleName()
}
