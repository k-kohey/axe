package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

// parseTrackedFiles parses all tracked files and builds fileThunkData slices.
// sourceFile is treated specially: parseSourceFile is used instead of parseDependencyFile,
// and it is kept even without members to replace, because the thunk still shows its #Preview.
// All parse errors (including sourceFile) are skipped with a debug log (lenient mode).
// This is intentional: hot-reload triggers while the user is editing, so syntax errors
// in the source file are expected and should not be fatal.
// Callers that need stricter behavior should use resolveTarget.
func parseTrackedFiles(sourceFile string, trackedFiles []string, cache *analysis.IndexStoreCache) []analysis.FileThunkData {
	var files []analysis.FileThunkData
	for _, tf := range trackedFiles {
		var types []analysis.TypeInfo
		var imports []string
		var err error
		if tf == sourceFile {
			types, imports, err = analysis.SourceFile(tf, cache)
		} else {
			types, imports, err = analysis.DependencyFile(tf, cache)
		}
		if err != nil {
			slog.Debug("Skipping tracked file", "path", tf, "err", err)
			continue
		}
		if len(types) == 0 && tf != sourceFile {
			continue
		}
		var moduleName string
		if cache != nil {
			moduleName = cache.FileModuleName(tf)
		}
		files = append(files, analysis.FileThunkData{
			FileName:   filepath.Base(tf),
			AbsPath:    tf,
			Types:      types,
			Imports:    imports,
			ModuleName: moduleName,
		})
	}

	return files
}

// previewTarget is a source file with everything a thunk for its preview replaces.
type previewTarget struct {
	sourceFile string
	depGraph   *analysis.DependencyGraph // nil = dependencies are unknown
	files      []analysis.FileThunkData  // sourceFile and the dependencies with members to replace

	// snapshots holds the code of files as it was when the target was resolved, by clean path.
	snapshots map[string]analysis.Snapshot
}

// resolveTarget collects sourceFile and its dependencies up to depth. Dependencies without
// anything to replace are left out, so that changes to them trigger a rebuild.
func resolveTarget(ctx context.Context, sourceFile string, depth int, cache *analysis.IndexStoreCache) (*previewTarget, error) {
	graph, _, err := analysis.ResolveTransitiveDependencies(ctx, sourceFile, cache)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.Warn("Failed to resolve dependencies, proceeding with target only", "err", err)
	}
	paths := []string{sourceFile}
	if graph != nil {
		paths = append(paths, graph.DepsUpTo(depth)...)
	}
	if _, _, err := analysis.SourceFile(sourceFile, cache); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", sourceFile, err)
	}
	if cache != nil && cache.FileData(sourceFile) == nil {
		slog.Warn("Source file is not in the Index Store, so every edit will rebuild the app", "path", sourceFile)
	}
	files := parseTrackedFiles(sourceFile, paths, cache)
	target := &previewTarget{sourceFile: sourceFile, depGraph: graph, files: files}
	target.snapshots = takeSnapshots(target.paths())
	slog.Debug("Resolved preview target", "source", sourceFile, "files", len(files))
	return target, nil
}

func (t *previewTarget) paths() []string {
	paths := make([]string, len(t.files))
	for i, f := range t.files {
		paths[i] = f.AbsPath
	}
	return paths
}

// takeSnapshots captures the given files by clean path. Files that cannot be parsed are left
// out, which makes any later version of them count as changed.
func takeSnapshots(paths []string) map[string]analysis.Snapshot {
	snapshots := make(map[string]analysis.Snapshot, len(paths))
	for _, path := range paths {
		snapshot, err := analysis.TakeSnapshot(path)
		if err != nil {
			slog.Debug("Failed to take snapshot", "path", path, "err", err)
			continue
		}
		snapshots[filepath.Clean(path)] = snapshot
	}
	return snapshots
}

// thunkJob holds what it takes to compile thunks for a preview, apart from the replaced files.
type thunkJob struct {
	sourceFile string
	selector   string
	counter    int
	cache      *analysis.IndexStoreCache
	bs         *build.Settings
	dirs       previewDirs
	toolchain  ToolchainRunner
	strict     bool // fail instead of excluding members

	reportAllErrors bool
}

// compile generates a thunk that replaces the members in files and returns its dylib path.
func (j thunkJob) compile(ctx context.Context, files []analysis.FileThunkData) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("no types found in tracked files")
	}

	moduleName := moduleNameForSettings(j.sourceFile, j.bs, j.cache)
	thunkPaths, err := codegen.GenerateThunks(files, moduleName, j.dirs.Thunk, j.selector, j.sourceFile, j.counter)
	if err != nil {
		return "", fmt.Errorf("thunk: %w", err)
	}

	cfg := compileConfigFromSettings(j.bs)
	cfg.ModuleName = moduleName
	cfg.ReportAllErrors = j.reportAllErrors
	dylibPath, err := codegen.CompileThunk(ctx, thunkPaths, cfg, j.dirs.Thunk, j.dirs.Build, j.counter, j.sourceFile, j.toolchain)
	if err != nil {
		return "", fmt.Errorf("compile: %w", err)
	}
	return dylibPath, nil
}

// maxExclusionRounds limits how often compileExcludingFailures retries. One round is not
// enough because swiftc only runs its later checks once a file type-checks.
const maxExclusionRounds = 3

// compileExcludingFailures compiles like compile, but leaves out members the compiler rejects.
// It returns the files with the members that were kept.
//
// A thunk cannot express every valid declaration, and swiftc compiles all members together, so
// without this a single one of them would take hot reload away from the whole preview. Only use
// it when the app was built from the same source: otherwise the errors are more likely the
// user's, and should be reported instead.
func (j thunkJob) compileExcludingFailures(ctx context.Context, files []analysis.FileThunkData) (string, []analysis.FileThunkData, error) {
	j.reportAllErrors = !j.strict
	dylibPath, err := j.compile(ctx, files)
	if err == nil || j.strict {
		return dylibPath, files, err
	}

	firstErr := err
	kept := files
	for range maxExclusionRounds {
		var compileErr *codegen.CompileError
		if ctx.Err() != nil || !errors.As(err, &compileErr) {
			return "", nil, err
		}
		slog.Debug("Thunk does not compile, excluding the failing members", "err", err)
		failing := compileErr.FailingMembers(kept, j.dirs.Thunk, j.counter)
		if len(failing) == 0 {
			break
		}
		kept = excludeMembers(kept, failing, j.sourceFile)
		if dylibPath, err = j.compile(ctx, kept); err == nil {
			reportExcluded(files, kept)
			return dylibPath, kept, nil
		}
	}

	// The errors cannot be pinned on members. Replace nothing: the preview still shows, and
	// edits outside of #Preview are picked up by rebuilding.
	kept = nil
	for _, f := range files {
		if f.AbsPath == j.sourceFile {
			kept = append(kept, f.Restrict(nil))
		}
	}
	if dylibPath, err = j.compile(ctx, kept); err != nil {
		slog.Debug("Thunk does not compile without replacements either", "err", err)
		return "", nil, firstErr
	}
	reportExcluded(files, kept)
	return dylibPath, kept, nil
}

// excludeMembers returns files without the failing members (Replacement.Member values by
// AbsPath). Dependencies that have no members left are dropped.
func excludeMembers(files []analysis.FileThunkData, failing map[string]map[int]bool, sourceFile string) []analysis.FileThunkData {
	var kept []analysis.FileThunkData
	for _, f := range files {
		members := f.Members()
		maps.DeleteFunc(members, func(m int, _ bool) bool { return failing[f.AbsPath][m] })
		f = f.Restrict(members)
		if len(f.Types) > 0 || f.AbsPath == sourceFile {
			kept = append(kept, f)
		}
	}
	return kept
}

// reportExcluded tells the user which members of files are missing in kept.
func reportExcluded(files, kept []analysis.FileThunkData) {
	keptMembers := make(map[string]map[int]bool, len(kept))
	for _, f := range kept {
		keptMembers[f.AbsPath] = f.Members()
	}
	var excluded []string
	for _, f := range files {
		describe := func(typeName, member string, r analysis.Replacement) {
			if !keptMembers[f.AbsPath][r.Member] {
				excluded = append(excluded, fmt.Sprintf("  %s.%s (%s:%d)", typeName, member, f.FileName, r.Line))
			}
		}
		for _, t := range f.Types {
			for _, p := range t.Properties {
				describe(t.Name, p.Name, p.Replacement)
			}
			for _, m := range t.Methods {
				describe(t.Name, m.Selector, m.Replacement)
			}
		}
	}
	if len(excluded) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "\nThese members cannot be hot-reloaded; editing them rebuilds the app instead (-v shows why):\n%s\n",
		strings.Join(excluded, "\n"))
}

// moduleNameForSettings prefers the module recorded in build info, then the index store;
// bs.ModuleName (the host app) is the last fallback.
func moduleNameForSettings(sourceFile string, bs *build.Settings, cache *analysis.IndexStoreCache) string {
	if m := bs.ModuleForSource(sourceFile); m != "" {
		return m
	}
	return moduleNameForSource(sourceFile, bs.ModuleName, cache)
}

func moduleNameForSource(sourceFile, fallback string, cache *analysis.IndexStoreCache) string {
	if cache == nil {
		return fallback
	}
	if moduleName := cache.FileModuleName(sourceFile); moduleName != "" {
		return moduleName
	}
	if abs, err := filepath.Abs(sourceFile); err == nil {
		if moduleName := cache.FileModuleName(abs); moduleName != "" {
			return moduleName
		}
	}
	return fallback
}

// compileMainOnlyPipeline runs the lightweight "main-only" thunk pipeline.
// It extracts imports from the source file, generates a single main thunk
// (no per-file dynamic replacements), and compiles it into a dylib.
func compileMainOnlyPipeline(
	ctx context.Context,
	sourceFile string,
	bs *build.Settings,
	dirs previewDirs,
	previewSelector string,
	reloadCounter int,
	tc ToolchainRunner,
) (string, error) {
	imports, err := analysis.SourceImports(sourceFile)
	if err != nil {
		return "", fmt.Errorf("source imports: %w", err)
	}

	moduleName := bs.ModuleForSource(sourceFile)
	if moduleName == "" {
		moduleName = bs.ModuleName
		if cache, err := analysis.LoadIndexStore(ctx, dirs.IndexStorePath(), ""); err == nil {
			moduleName = moduleNameForSource(sourceFile, bs.ModuleName, cache)
		} else {
			slog.Debug("Failed to load index store for main-only module resolution", "err", err)
		}
	}

	thunkPaths, err := codegen.GenerateMainOnlyThunk(moduleName, dirs.Thunk, sourceFile, previewSelector, imports, reloadCounter)
	if err != nil {
		return "", fmt.Errorf("main-only thunk: %w", err)
	}

	compileCfg := compileConfigFromSettings(bs)
	compileCfg.ModuleName = moduleName
	dylibPath, err := codegen.CompileThunk(ctx, thunkPaths, compileCfg, dirs.Thunk, dirs.Build, reloadCounter, sourceFile, tc)
	if err != nil {
		return "", fmt.Errorf("main-only compile: %w", err)
	}

	return dylibPath, nil
}

// deploy attempts hot-reload via socket, falling back to full app relaunch.
func deploy(ctx context.Context, dylibPath string, dirs previewDirs, bs *build.Settings, wctx watchContext) error {
	if err := codegen.SendReloadCommand(ctx, dirs.Socket, dylibPath); err != nil {
		slog.Warn("Hot-reload failed, falling back to full relaunch", "err", err)
		terminateApp(ctx, bs, wctx.device, wctx.deviceSetPath, wctx.app)
		if err := launchWithHotReload(ctx, bs, wctx.loaderPath, dylibPath, dirs.Socket, wctx.device, wctx.deviceSetPath, wctx.app); err != nil {
			return fmt.Errorf("launch: %w", err)
		}
		fmt.Fprintln(os.Stderr, "Preview relaunched (full restart).")
		return nil
	}
	fmt.Fprintln(os.Stderr, "Preview hot-reloaded.")
	return nil
}

// updatePreviewCount re-parses #Preview blocks from sourceFile and updates
// the preview count/index in ws. Called before hot-reload to detect newly
// added or removed previews.
func updatePreviewCount(sourceFile string, ws *watchState) {
	blocks, err := analysis.PreviewBlocks(sourceFile)
	if err != nil || len(blocks) == 0 {
		return
	}
	ws.mu.Lock()
	ws.previewCount = len(blocks)
	if ws.previewIndex >= len(blocks) {
		ws.previewIndex = 0
		ws.previewSelector = "0"
	}
	ws.mu.Unlock()
}
