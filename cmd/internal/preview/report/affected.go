package report

import (
	"bytes"
	"cmp"
	"context"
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
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func affectedFiles(ctx context.Context, ref string, pc build.ProjectConfig, dirs build.ProjectDirs, preparer *build.Preparer) ([]fileBlocks, map[string][]string, error) {
	root, err := gitOutput(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, err
	}
	rev, err := gitOutput(ctx, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return nil, nil, fmt.Errorf("invalid revision %q: %w", ref, err)
	}
	diff, err := gitOutput(ctx, "-C", root, "diff", "--no-renames", "--name-only", "-z", rev, "--", "*.swift")
	if err != nil || diff == "" {
		return nil, nil, err
	}
	paths, err := gitOutput(ctx, "-C", root, "ls-files", "-z", "--", "*.swift")
	if err != nil {
		return nil, nil, err
	}
	// xcodebuild runs in a process group of its own, so Ctrl-C does not reach it. The other steps
	// are left to the default, which ends axe at once.
	buildCtx, stop := procgroup.NotifyContext(ctx)
	result, err := preparer.Prepare(buildCtx)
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
	return selectAffected(ctx, root, strings.Split(strings.TrimSuffix(paths, "\x00"), "\x00"), strings.Split(strings.TrimSuffix(diff, "\x00"), "\x00"), cache, result.Settings)
}

// The reader's typeFileMap keeps only one path per name. Include every
// indexed declaration and extension so that collisions cost extra captures
// rather than hiding a changed dependency.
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
