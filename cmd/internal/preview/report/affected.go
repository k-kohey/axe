package report

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/procgroup"
)

func gitOutput(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return "", fmt.Errorf("git: %w", err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// swiftChanges returns the root of the Git repository, the tracked Swift files in it, and those of
// them that differ between rev and the working tree. The paths are relative to the root.
func swiftChanges(ctx context.Context, rev string) (root string, tracked, changed []string, err error) {
	root, err = gitOutput(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, nil, err
	}
	commit, err := gitOutput(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", nil, nil, fmt.Errorf("invalid revision %q: %w", rev, err)
	}
	diff, err := gitOutput(ctx, "-C", root, "diff", "--no-renames", "--name-only", "-z", commit, "--", "*.swift")
	if err != nil {
		return "", nil, nil, err
	}
	files, err := gitOutput(ctx, "-C", root, "ls-files", "-z", "--", "*.swift")
	if err != nil {
		return "", nil, nil, err
	}
	paths := func(out string) []string {
		// Git lists a file once per side of an unresolved conflict.
		return slices.Compact(strings.FieldsFunc(out, func(r rune) bool { return r == 0 }))
	}
	return root, paths(files), paths(diff), nil
}

// affectedFiles returns the files whose previews use a Swift file that has changed since rev, and
// these changes for each of them.
func affectedFiles(ctx context.Context, rev string, pc build.ProjectConfig, dirs build.ProjectDirs, preparer *build.Preparer) ([]fileBlocks, map[string][]string, error) {
	root, tracked, changed, err := swiftChanges(ctx, rev)
	if err != nil || len(changed) == 0 {
		return nil, nil, err
	}
	// xcodebuild runs in a process group of its own, so Ctrl-C does not reach it. The other steps
	// are left to the default, which ends axe at once.
	buildCtx, stop := procgroup.NotifyContext(ctx)
	result, err := preparer.Prepare(buildCtx, nil)
	err = cmp.Or(err, buildCtx.Err())
	stop()
	if err != nil {
		return nil, nil, err
	}
	cache, err := analysis.LoadIndexStore(ctx, dirs.IndexStorePath(), analysis.IndexStoreScope{
		SourceRoot: analysis.IndexSourceRoot(root), // dependencies can lie outside the project
		WorkingDir: pc.ProjectRoot(),
		AppModule:  result.Settings.ModuleName,
	})
	if err != nil {
		return nil, nil, err
	}
	return selectAffected(ctx, root, tracked, changed, cache, result.Settings)
}

// The reader's typeFileMap keeps only one path per name. Include every
// indexed declaration so that collisions cost extra captures rather than
// hiding a changed dependency.
//
// IndexStoreCache.RelatedFiles finds extensions through the members that a file
// uses. But code can need a conformance without naming a member of it, like
// ForEach(["a"]) needs the id in extension String: Identifiable. So if the
// project adds a conformance to a type, the extensions of that type count for
// every file that refers to it.
func reportTypes(root string, paths []string, cache *analysis.IndexStoreCache) map[string][]string {
	types := make(map[string][]string)
	for name, files := range cache.TypeFileMultiMap() {
		types[name] = slices.Clone(files)
	}
	for _, name := range paths {
		path := filepath.Join(root, name)
		data := cache.FileData(path)
		add := func(typ string) {
			if typ != "" && !slices.Contains(types[typ], path) {
				types[typ] = append(types[typ], path)
			}
		}
		for _, typ := range data.GetDefinedTypeNames() {
			add(typ)
		}
		for _, typ := range data.GetTypes() {
			if len(typ.GetInheritedTypes()) == 0 {
				continue
			}
			name := typ.GetName()
			add(name[strings.LastIndex(name, ".")+1:]) // references do not name enclosing types
		}
	}
	return types
}

// isPreviewable reports whether the app contains the file at path. Files of other targets, like
// widgets, can have previews too, but they are not part of the app that shows them. Build info
// names all files that are.
func isPreviewable(path string, cache *analysis.IndexStoreCache, bs *build.Settings) bool {
	if len(bs.SourceModules) > 0 {
		return bs.ModuleForSource(path) != ""
	}
	return cache.FileModuleName(path) == bs.ModuleName
}

func selectAffected(ctx context.Context, root string, paths, changed []string, cache *analysis.IndexStoreCache, bs *build.Settings) ([]fileBlocks, map[string][]string, error) {
	var blocks []fileBlocks
	causes := map[string][]string{}
	indexRoot := analysis.IndexSourceRoot(root)
	types := reportTypes(root, paths, cache)
	indexed := false
	for _, name := range paths {
		path := filepath.Join(root, name)
		if !isPreviewable(path, cache, bs) {
			continue
		}
		indexed = indexed || cache.FileData(path) != nil
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if !bytes.Contains(data, []byte("#Preview")) {
			continue
		}
		graph, err := analysis.BuildTransitiveDeps(ctx, path, types, cache)
		if err != nil {
			return nil, nil, err
		}
		var hits []string
		for _, change := range changed {
			changedPath := filepath.Join(root, change)
			if graph.Contains(changedPath) || (indexRoot != root && graph.Contains(filepath.Join(indexRoot, change))) {
				hits = append(hits, change)
			}
		}
		if len(hits) == 0 {
			continue
		}
		previews, err := analysis.PreviewBlocks(path)
		if err != nil {
			return nil, nil, err
		}
		analysis.WarnAboutUnread(path)
		if len(previews) > 0 {
			blocks = append(blocks, fileBlocks{file: path, previews: previews})
			causes[path] = hits
		}
	}
	if !indexed {
		return nil, nil, fmt.Errorf("no indexed Swift sources for module %q; check the scheme and Index Store", bs.ModuleName)
	}
	return blocks, causes, nil
}
