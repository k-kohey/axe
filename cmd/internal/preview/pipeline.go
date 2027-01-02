package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

// previewTarget is a source file with everything a thunk for its preview replaces.
type previewTarget struct {
	sourceFile string
	depGraph   *analysis.DependencyGraph // nil = dependencies are unknown
	files      []analysis.FileThunkData  // sourceFile and the dependencies with members to replace
	code       *baseline                 // of files when they were resolved
}

// paths returns the clean paths of the files.
func (t *previewTarget) paths() []string {
	paths := make([]string, len(t.files))
	for i, f := range t.files {
		paths[i] = filepath.Clean(f.AbsPath)
	}
	return paths
}

// sources returns the clean paths of the files and of all known dependencies, with duplicates.
func (t *previewTarget) sources() []string {
	paths := t.paths()
	if t.depGraph != nil {
		paths = append(paths, t.depGraph.Files()...)
	}
	return paths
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
}

// resolveTarget collects the source file and its dependencies up to depth.
func (j thunkJob) resolveTarget(ctx context.Context, depth int) (*previewTarget, error) {
	graph, _, err := analysis.ResolveTransitiveDependencies(ctx, j.sourceFile, j.cache)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.Warn("Failed to resolve dependencies, proceeding with target only", "err", err)
	}
	var dependencies []string
	if graph != nil {
		dependencies = graph.DepsUpTo(depth)
	}
	code := readBaseline(append([]string{j.sourceFile}, dependencies...))
	source, err := analysis.SourceFile(j.sourceFile, j.cache, j.bs.SwiftFlagsModule)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", j.sourceFile, err)
	}
	if j.cache != nil && j.cache.FileData(j.sourceFile) == nil {
		slog.Warn("Source file is not in the Index Store, so every edit will rebuild the app", "path", j.sourceFile)
	}
	files := append([]analysis.FileThunkData{source}, j.mapDependencies(dependencies)...)
	slog.Debug("Resolved preview target", "source", j.sourceFile, "files", len(files))
	return &previewTarget{sourceFile: j.sourceFile, depGraph: graph, files: files, code: code}, nil
}

// mapDependencies finds the members to replace in the files at paths. Files without any are left
// out, so that changes to them trigger a rebuild.
func (j thunkJob) mapDependencies(paths []string) []analysis.FileThunkData {
	var files []analysis.FileThunkData
	for _, path := range paths {
		file, err := analysis.DependencyFile(path, j.cache, j.bs.SwiftFlagsModule)
		if err != nil {
			slog.Debug("Skipping dependency", "path", path, "err", err)
			continue
		}
		if len(file.Types) > 0 || len(file.Ambiguous) > 0 {
			files = append(files, file)
		}
	}
	return files
}

// compile generates a thunk that replaces the members in files and returns its dylib path. It
// fails for ambiguous members, because the app may have to be rebuilt to replace them.
func (j thunkJob) compile(ctx context.Context, files []analysis.FileThunkData) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("no types found in tracked files")
	}
	for _, f := range files {
		for _, t := range f.Ambiguous {
			for _, m := range t.Members {
				return "", fmt.Errorf("%s was edited since the last build, which may contain another declaration of %s",
					f.AbsPath, t.FullName(m))
			}
		}
	}

	moduleName := moduleNameForSettings(j.sourceFile, j.bs, j.cache)
	thunkPaths, err := codegen.GenerateThunks(files, moduleName, j.dirs.Thunk, j.selector, j.sourceFile, j.counter)
	if err != nil {
		return "", fmt.Errorf("thunk: %w", err)
	}

	cfg := compileConfigFromSettings(j.bs)
	cfg.ModuleName = moduleName
	dylibPath, err := codegen.CompileThunk(ctx, thunkPaths, cfg, j.dirs.Thunk, j.dirs.Build, j.counter, j.sourceFile, j.toolchain)
	if err != nil {
		return "", fmt.Errorf("compile: %w", err)
	}
	return dylibPath, nil
}

// maxExclusionRounds limits how often compileExcluding retries. One round is not
// enough because swiftc only runs its later checks once all files type-check.
const maxExclusionRounds = 3

// compileExcluding compiles like compile, but leaves out members that the compiler rejects, if they
// are among those that spare returns for their file. It returns what it has left out. Both are
// Member.Position values by AbsPath.
//
// A thunk cannot express every valid declaration, and swiftc compiles all members together, so
// without this a single one of them would take hot reload away from the whole preview. Members are
// only spare if the app has their current code: otherwise the errors are more likely the
// user's, and should be reported instead.
func (j thunkJob) compileExcluding(ctx context.Context, files []analysis.FileThunkData, spare func(path string) map[int]bool) (string, map[string]map[int]bool, error) {
	excluded := make(map[string]map[int]bool)
	kept := files
	dylibPath, err := j.compile(ctx, kept)
	for range maxExclusionRounds {
		compileErr, ok := errors.AsType[*codegen.CompileError](err)
		if !ok || j.strict || ctx.Err() != nil {
			break
		}
		found := false
		for path, failing := range compileErr.FailingMembers(kept, j.dirs.Thunk, j.counter) {
			positions := spare(path)
			maps.DeleteFunc(failing, func(p int, _ bool) bool { return !positions[p] })
			if len(failing) == 0 {
				continue
			}
			found = true
			if excluded[path] == nil {
				excluded[path] = make(map[int]bool)
			}
			maps.Copy(excluded[path], failing)
		}
		if !found {
			break
		}
		slog.Debug("Thunk does not compile, excluding the failing members", "err", err)
		kept = excludeMembers(files, excluded, j.sourceFile)
		dylibPath, err = j.compile(ctx, kept)
	}
	return dylibPath, excluded, err
}

// compileExcludingFailures compiles like compile, but leaves out ambiguous members and those the
// compiler rejects. It returns the files with the members that were kept. Only use it when the app
// was built from the same source (see compileExcluding).
func (j thunkJob) compileExcludingFailures(ctx context.Context, files []analysis.FileThunkData) (string, []analysis.FileThunkData, error) {
	if j.strict {
		dylibPath, err := j.compile(ctx, files)
		return dylibPath, files, err
	}

	unambiguous := excludeMembers(files, nil, j.sourceFile)
	dylibPath, excluded, err := j.compileExcluding(ctx, unambiguous, allMembersOf(unambiguous))
	if err == nil {
		kept := excludeMembers(files, excluded, j.sourceFile)
		reportExcluded(files, kept)
		return dylibPath, kept, nil
	}
	if _, ok := errors.AsType[*codegen.CompileError](err); !ok || ctx.Err() != nil {
		return "", nil, err
	}

	// The errors cannot be pinned on members. Replace nothing: the preview still shows, and
	// edits outside of #Preview are picked up by rebuilding.
	var kept []analysis.FileThunkData
	for _, f := range files {
		if f.AbsPath == j.sourceFile {
			kept = append(kept, f.Restrict(nil))
		}
	}
	dylibPath, lastErr := j.compile(ctx, kept)
	if lastErr != nil {
		slog.Debug("Thunk does not compile without replacements either", "err", lastErr)
		return "", nil, err
	}
	reportExcluded(files, kept)
	return dylibPath, kept, nil
}

// allMembersOf returns a function for compileExcluding for when the app has the current code of files.
func allMembersOf(files []analysis.FileThunkData) func(path string) map[int]bool {
	positions := make(map[string]map[int]bool, len(files))
	for _, f := range files {
		positions[f.AbsPath] = f.Positions()
	}
	return func(path string) map[int]bool { return positions[path] }
}

// compileForNewApp compiles the thunk to launch an app with that has just been built from code. It
// removes the members from target that cannot be hot-reloaded.
//
// Files that have been edited since are left out, because the user can have made a mistake in
// them. The next reload brings them in or reports it.
func (j thunkJob) compileForNewApp(ctx context.Context, target *previewTarget, code *baseline) (string, error) {
	var files, edited []analysis.FileThunkData
	for _, f := range target.files {
		path := filepath.Clean(f.AbsPath)
		if code.matches(path, target.code.content(path)) {
			files = append(files, f)
			continue
		}
		edited = append(edited, f.Restrict(f.Positions())) // without the ambiguous ones
		if f.AbsPath == j.sourceFile {
			files = append(files, f.Restrict(nil)) // for its #Preview
		}
	}
	dylibPath, kept, err := j.compileExcludingFailures(ctx, files)
	if err != nil {
		return "", err
	}
	target.files = edited
	for _, f := range kept {
		if !slices.ContainsFunc(edited, func(e analysis.FileThunkData) bool { return e.AbsPath == f.AbsPath }) {
			target.files = append(target.files, f)
		}
	}
	return dylibPath, nil
}

// excludeMembers returns files without ambiguous members and without the failing ones
// (Member.Position values by AbsPath). Dependencies that have no members left are dropped.
func excludeMembers(files []analysis.FileThunkData, failing map[string]map[int]bool, sourceFile string) []analysis.FileThunkData {
	var kept []analysis.FileThunkData
	for _, f := range files {
		positions := f.Positions()
		maps.DeleteFunc(positions, func(p int, _ bool) bool { return failing[f.AbsPath][p] })
		f = f.Restrict(positions)
		if len(f.Types) > 0 || f.AbsPath == sourceFile {
			kept = append(kept, f)
		}
	}
	return kept
}

// retryMembers returns what to track after only the members in kept have compiled: those of files without the excluded
// ones that are spare (see compileExcluding). The others are more likely a mistake, which the next reload has to
// report. mistaken are the clean paths of the files with those.
func retryMembers(files, kept []analysis.FileThunkData, spare func(path string) map[int]bool, sourceFile string) (tracked []analysis.FileThunkData, mistaken []string) {
	excluded := make(map[string]map[int]bool)
	for _, f := range files {
		positions := f.Positions()
		for _, k := range kept {
			if k.AbsPath == f.AbsPath {
				maps.DeleteFunc(positions, func(p int, _ bool) bool { return k.Positions()[p] })
			}
		}
		count, spare := len(positions), spare(f.AbsPath)
		maps.DeleteFunc(positions, func(p int, _ bool) bool { return !spare[p] })
		if len(positions) < count {
			mistaken = append(mistaken, filepath.Clean(f.AbsPath))
		}
		excluded[f.AbsPath] = positions
	}
	return excludeMembers(files, excluded, sourceFile), mistaken
}

// reportExcluded tells the user which members of files are missing in kept.
func reportExcluded(files, kept []analysis.FileThunkData) {
	keptMembers := make(map[string]map[int]bool, len(kept))
	for _, f := range kept {
		keptMembers[f.AbsPath] = f.Positions()
	}
	var excluded []string
	for _, f := range files {
		for _, t := range slices.Concat(f.Types, f.Ambiguous) {
			for _, m := range t.Members {
				if !keptMembers[f.AbsPath][m.Position] {
					excluded = append(excluded, fmt.Sprintf("  %s (%s:%d)", t.FullName(m), f.FileName, m.Line))
				}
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

// resolvePreview returns the preview to show: expr if there is one, or else the #Preview of
// sourceFile that selector names.
func resolvePreview(sourceFile, selector, expr string) (analysis.PreviewBlock, error) {
	if expr != "" {
		return analysis.ExpressionPreview(expr), nil
	}
	return analysis.FindPreview(sourceFile, selector)
}

// compileMainOnlyPipeline runs the lightweight "main-only" thunk pipeline.
// It extracts imports from the source file, generates a single main thunk
// (no per-file dynamic replacements), and compiles it into a dylib.
func compileMainOnlyPipeline(
	ctx context.Context,
	sourceFile string,
	bs *build.Settings,
	dirs previewDirs,
	preview analysis.PreviewBlock,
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
		if cache, err := analysis.LoadIndexStore(ctx, dirs.IndexStorePath(), analysis.IndexStoreScope{AppModule: bs.ModuleName}); err == nil {
			moduleName = moduleNameForSource(sourceFile, bs.ModuleName, cache)
		} else {
			slog.Debug("Failed to load index store for main-only module resolution", "err", err)
		}
	}

	thunkPaths, err := codegen.GenerateMainOnlyThunk(moduleName, dirs.Thunk, sourceFile, preview, imports, reloadCounter)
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

// deploy attempts hot-reload via socket, falling back to a restart of the app. message tells the
// user that the hot reload worked. It returns nil once the thunk is in the app, even if its preview
// cannot be shown.
func (p *livePreview) deploy(ctx context.Context, dylibPath, message string) error {
	if p.ws.mustRestart {
		err := p.relaunch(ctx, dylibPath)
		p.ws.mustRestart = err != nil
		return err
	}
	err := codegen.SendReloadCommand(ctx, p.dirs.Socket, dylibPath)
	var previewErr *codegen.PreviewError
	if errors.As(err, &previewErr) {
		p.ws.runs(dylibPath, err)
		reportPreviewFailure(ctx, err)
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		slog.Warn("Hot-reload failed, falling back to full relaunch", "err", err)
		return p.relaunch(ctx, dylibPath)
	}
	p.ws.runs(dylibPath, nil)
	fmt.Fprintln(os.Stderr, message)
	return nil
}

// relaunch restarts the installed app with the given thunk. Like deploy, it returns
// nil once the thunk is in the app.
func (p *livePreview) relaunch(ctx context.Context, dylibPath string) error {
	terminateApp(ctx, p.bs, p.app)
	return p.launchPreview(ctx, dylibPath, "Preview relaunched (full restart).")
}

// launchPreview launches the installed app, which must not be running, with the given thunk. It
// prints message when the preview is shown. Like deploy, it returns nil once the thunk is in the app.
func (p *livePreview) launchPreview(ctx context.Context, dylibPath, message string) error {
	p.ws.previewFailed = true // until the app shows it
	launched, previewErr := showPreview(ctx, p.bs, p.injection, dylibPath, p.dirs.Socket, p.app)
	if !launched {
		p.ws.previewErr = previewErr
		return previewErr
	}
	p.ws.runs(dylibPath, previewErr)
	reportPreviewFailure(ctx, previewErr)
	if previewErr == nil {
		fmt.Fprintln(os.Stderr, message)
	}
	return nil
}
