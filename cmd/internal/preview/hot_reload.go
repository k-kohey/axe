package preview

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

func sendWatchStatus(wctx watchContext, phase string) {
	if !wctx.serve || wctx.ew == nil {
		return
	}
	if err := wctx.ew.Send(&pb.Event{
		StreamId: wctx.streamID,
		Payload: &pb.Event_StreamStatus{
			StreamStatus: &pb.StreamStatus{Phase: phase},
		},
	}); err != nil {
		slog.Warn("Failed to send StreamStatus in watcher", "phase", phase, "err", err)
	}
}

// runWatcher sets up file watching and command dispatching, then delegates
// to the unified event loop. It uses SharedWatcher for file change detection
// and dispatchStdinCommands / dispatchProtocolCommands for stdin routing.
func runWatcher(ctx context.Context, sourceFile string, pc ProjectConfig,
	bs *build.Settings, dirs previewDirs, wctx watchContext,
	ws *watchState, hid inputHandler,
	idbErrCh <-chan error, bootDiedCh <-chan struct{}) error {

	// Set up shared file watcher.
	watchRoot := pc.ProjectRoot()
	sw, err := watch.NewSharedWatcher(ctx, watchRoot, wctx.sources)
	if err != nil {
		return fmt.Errorf("creating file watcher: %w", err)
	}
	defer sw.Close()

	fmt.Fprintf(os.Stderr, "Watching %s for changes (Enter to cycle previews, Ctrl+C to stop)...\n", watchRoot)

	// Create typed channels for the event loop.
	fileChangeCh := make(chan string, 1)
	switchFileCh := make(chan string, 1)
	nextPreviewCh := make(chan struct{}, 1)
	forceRebuildCh := make(chan struct{}, 1)
	inputCh := make(chan *pb.Input, 1)

	// Register as a listener on the shared watcher.
	const singleStreamID = "single"
	sw.AddListener(singleStreamID, fileChangeCh)

	// Dispatch stdin commands to typed channels.
	if wctx.serve {
		protoCmdCh := make(chan *pb.Command, 1)
		go readProtocolCommands(ctx, wctx.ew, protoCmdCh)
		go dispatchProtocolCommands(ctx, protoCmdCh, switchFileCh, nextPreviewCh, forceRebuildCh, inputCh)
	} else {
		cmdCh := make(chan stdinCommand, 1)
		go readStdinCommands(cmdCh, false)
		go dispatchStdinCommands(ctx, cmdCh, hid, switchFileCh, nextPreviewCh, forceRebuildCh, inputCh)
	}

	cfg := &eventLoopConfig{
		sourceFile:     sourceFile,
		pc:             pc,
		bs:             bs,
		dirs:           dirs,
		wctx:           wctx,
		ws:             ws,
		hid:            hid,
		fileChangeCh:   fileChangeCh,
		switchFileCh:   switchFileCh,
		nextPreviewCh:  nextPreviewCh,
		forceRebuildCh: forceRebuildCh,
		inputCh:        inputCh,
		idbErrCh:       idbErrCh,
		bootDiedCh:     bootDiedCh,
		onCancel: func() {
			fmt.Fprintln(os.Stderr, "\nStopping watcher...")
		},
	}

	return runEventLoop(ctx, cfg)
}

// reloadMultiFile generates a combined thunk for all tracked files and hot-reloads.
func reloadMultiFile(ctx context.Context, sourceFile string, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	ws.mu.Lock()
	if ws.building {
		ws.mu.Unlock()
		slog.Info("Build in progress, skipping hot-reload")
		return nil
	}
	tracked := append([]string{}, ws.trackedFiles...)
	ws.mu.Unlock()

	fmt.Fprintln(os.Stderr, "\nFile changed, reloading...")

	updatePreviewCount(sourceFile, ws)

	// Created AFTER updatePreviewCount so that a selector reset (e.g. preview
	// removed) is reflected in this compile cycle.
	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)

	sendWatchStatus(wctx, "compiling_thunk")
	// The previous version keeps running when anything below fails.
	defer sendWatchStatus(wctx, "running")

	files := ws.restrictToReplaced(parseTrackedFiles(sourceFile, tracked, job.cache))
	dylibPath, err := job.compile(ctx, files)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}

	if err := deploy(ctx, dylibPath, dirs, bs, wctx); err != nil {
		return err
	}

	ws.mu.Lock()
	ws.reloadCounter++
	// Touch all tracked files on successful reload to update LRU state.
	for _, f := range ws.trackedFiles {
		touchTrackedFile(ws, filepath.Clean(f))
	}
	cleanOldDylibs(dirs.Thunk, job.counter-1)
	ws.mu.Unlock()

	return nil
}

// newWatchJob creates a job for the next thunk of the current preview.
func newWatchJob(sourceFile string, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) thunkJob {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return thunkJob{
		sourceFile: sourceFile,
		selector:   ws.previewSelector,
		counter:    ws.reloadCounter,
		cache:      ws.indexCache.Get(),
		bs:         bs,
		dirs:       dirs,
		toolchain:  wctx.toolchain,
		strict:     wctx.strict,
	}
}

// switchFile handles switching to a new source file in serve mode.
// It resolves dependencies, generates a thunk, and attempts a hot-reload.
// Falls back to rebuild+relaunch if compile fails.
func switchFile(ctx context.Context, newSourceFile string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	if _, err := os.Stat(newSourceFile); err != nil {
		return fmt.Errorf("source file not found: %s", newSourceFile)
	}

	ws.mu.Lock()
	building, stale := ws.building, ws.appStale
	ws.mu.Unlock()
	if building {
		slog.Info("Build in progress, skipping file switch")
		return nil
	}
	const selector = "0"
	if stale {
		return buildAndRelaunch(ctx, newSourceFile, selector, pc, bs, dirs, wctx, ws)
	}

	job := newWatchJob(newSourceFile, bs, dirs, wctx, ws)
	job.selector = selector
	target, err := resolveTarget(ctx, newSourceFile, ws.preThunkDepth, job.cache)
	if err != nil {
		return err
	}

	var dylibPath string
	if pc.UsesBuildInfo() {
		// There is no rebuild to fall back to, so show what compiles.
		dylibPath, target.files, err = job.compileExcludingFailures(ctx, target.files)
	} else {
		dylibPath, err = job.compile(ctx, target.files)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if pc.UsesBuildInfo() {
			return err
		}
		slog.Info("Thunk compile failed, rebuilding", "err", err)
		return buildAndRelaunch(ctx, newSourceFile, selector, pc, bs, dirs, wctx, ws)
	}

	if err := deploy(ctx, dylibPath, dirs, bs, wctx); err != nil {
		return err
	}

	ws.adopt(target, selector)
	ws.mu.Lock()
	ws.reloadCounter++
	ws.mu.Unlock()
	cleanOldDylibs(dirs.Thunk, job.counter-1)
	return nil
}

// rebuildAndRelaunch rebuilds the app for changes that hot reload cannot bring in, and
// restarts it with the current preview.
func rebuildAndRelaunch(ctx context.Context, sourceFile string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	updatePreviewCount(sourceFile, ws)
	ws.mu.Lock()
	selector := ws.previewSelector
	ws.mu.Unlock()
	return buildAndRelaunch(ctx, sourceFile, selector, pc, bs, dirs, wctx, ws)
}

// buildAndRelaunch performs an incremental build, regenerates the thunk for sourceFile, and
// restarts the app. If it fails, ws keeps describing the app that is still running, and
// ws.appStale makes the next change try again.
func buildAndRelaunch(ctx context.Context, sourceFile, selector string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	// Checked up front, not left to build.Run: the "building" status below would otherwise
	// reach serve clients although nothing is built.
	if pc.UsesBuildInfo() {
		// The change stays out of the preview until the app is built elsewhere. Accept it as
		// the new baseline, or later body edits would not be hot-reloaded anymore.
		ws.mu.Lock()
		ws.snapshots = takeSnapshots(ws.trackedFiles)
		ws.mu.Unlock()
		return fmt.Errorf("this change needs a rebuild: %w", build.ErrRebuildUnsupported)
	}
	ws.mu.Lock()
	if ws.building {
		ws.mu.Unlock()
		slog.Info("Build already in progress, skipping")
		return nil
	}
	ws.building = true
	ws.appStale = true
	ws.buildCount++
	ws.buildStart = time.Now()
	tracked := append([]string{}, ws.trackedFiles...)
	ws.mu.Unlock()

	defer func() {
		ws.mu.Lock()
		ws.building = false
		ws.mu.Unlock()
	}()

	fmt.Fprintln(os.Stderr, "\nRebuilding...")
	sendWatchStatus(wctx, "building")
	// On failure the previous app keeps running.
	defer sendWatchStatus(wctx, "running")

	// The build picks up the files as they are now. Edits made while it runs have to count as
	// changes afterwards.
	builtSnapshots := takeSnapshots(tracked)
	err := rebuildApp(ctx, pc, bs, dirs, ws.indexCache, wctx.build)
	ws.mu.Lock()
	ws.buildEnd = time.Now()
	ws.mu.Unlock()
	if err != nil {
		return err
	}

	sendWatchStatus(wctx, "compiling_thunk")
	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)
	job.selector = selector
	target, err := resolveTarget(ctx, sourceFile, ws.preThunkDepth, job.cache)
	if err != nil {
		return err
	}
	for path := range target.snapshots {
		if built, ok := builtSnapshots[path]; ok {
			target.snapshots[path] = built
		}
	}
	dylibPath, files, err := job.compileExcludingFailures(ctx, target.files)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	target.files = files

	terminateApp(ctx, bs, wctx.device, wctx.deviceSetPath, wctx.app)

	sendWatchStatus(wctx, "installing")
	if _, err := installApp(ctx, bs, dirs, wctx.device, wctx.deviceSetPath, wctx.app, wctx.copier); err != nil {
		return fmt.Errorf("install: %w", err)
	}

	if err := launchWithHotReload(ctx, bs, wctx.loaderPath, dylibPath, dirs.Socket, wctx.device, wctx.deviceSetPath, wctx.app); err != nil {
		return fmt.Errorf("launch: %w", err)
	}

	ws.adopt(target, selector)
	ws.mu.Lock()
	ws.reloadCounter++
	ws.appStale = false
	ws.unbuiltChanges = false
	ws.mu.Unlock()
	cleanOldDylibs(dirs.Thunk, job.counter-1)

	fmt.Fprintln(os.Stderr, "Preview rebuilt and relaunched.")
	return nil
}

// tryIncrementalReload attempts to add the given dependency files to the
// tracked set and hot-reload without a full rebuild.
//
// Returns true if the incremental reload succeeded (or was a no-op because
// all files were already tracked). Returns false if a full rebuild is needed.
//
// Concurrency: this function uses multiple lock/unlock cycles on ws.mu with
// state mutations between them. This is safe because the only production call
// site is runEventLoop's single-goroutine select loop, which serializes all
// ws state transitions. The mutex is still used because individual critical
// sections must be protected and the function is also called directly by tests.
func tryIncrementalReload(
	ctx context.Context,
	depFiles []string,
	sourceFile string,
	pc ProjectConfig,
	bs *build.Settings,
	dirs previewDirs,
	wctx watchContext,
	ws *watchState,
) bool {
	ws.mu.Lock()
	if ws.building {
		ws.mu.Unlock()
		slog.Info("Build in progress, falling back to rebuild")
		return false
	}
	if ws.appStale {
		ws.mu.Unlock()
		slog.Info("Last rebuild failed, retrying it")
		return false
	}
	if ws.incrementalCount >= defaultStaleThreshold {
		ws.mu.Unlock()
		slog.Info("Stale threshold reached, forcing rebuild",
			"incrementalCount", ws.incrementalCount,
			"threshold", defaultStaleThreshold)
		return false
	}

	// Filter: keep only files that are in the depGraph but not yet tracked.
	trackedSet := buildTrackedSet(ws.trackedFiles)
	graph := ws.depGraph
	ws.mu.Unlock()

	// Without a dependency graph we cannot determine whether the changed files
	// are relevant. Fall back to a full rebuild so the graph is recomputed.
	if graph == nil {
		slog.Info("No dependency graph available, falling back to rebuild")
		return false
	}

	var newFiles []string
	for _, f := range depFiles {
		clean := filepath.Clean(f)
		if trackedSet[clean] {
			continue // already tracked
		}
		if !graph.Contains(clean) {
			continue // outside dependency graph, can't affect preview
		}
		newFiles = append(newFiles, clean)
	}
	if len(newFiles) == 0 {
		slog.Debug("All dep files already tracked or outside graph, no-op")
		return true
	}

	// A tracked file may have changed together with the new ones.
	if !ws.canHotReload() {
		return false
	}

	ws.mu.Lock()
	tracked := append([]string{}, ws.trackedFiles...)
	maxFiles := ws.maxThunkFiles
	lastUsed := maps.Clone(ws.lastUsed)
	ws.mu.Unlock()

	for _, nf := range newFiles {
		if codegen.HasBaseNameCollision(nf, tracked) {
			slog.Info("Basename collision detected, falling back to rebuild",
				"file", nf)
			return false
		}
	}

	// Evict least-recently-used files if adding newFiles would exceed maxThunkFiles.
	if evictCount := len(tracked) + len(newFiles) - maxFiles; maxFiles > 0 && evictCount > 0 {
		tracked = evictLRU(tracked, sourceFile, evictCount, lastUsed)
	}

	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)
	files := ws.restrictToReplaced(parseTrackedFiles(sourceFile, tracked, job.cache))
	added := parseTrackedFiles(sourceFile, newFiles, job.cache)
	if len(added) < len(newFiles) {
		slog.Info("Changed dependency has nothing to replace, falling back to rebuild")
		return false
	}
	files = append(files, added...)
	addedSnapshots := takeSnapshots(newFiles)

	slog.Info("Attempting incremental reload",
		"newFiles", len(newFiles),
		"totalTracked", len(files))
	fmt.Fprintln(os.Stderr, "\nDependency changed, attempting incremental reload...")

	sendWatchStatus(wctx, "compiling_thunk")
	// The previous version keeps running when anything below fails.
	defer sendWatchStatus(wctx, "running")

	dylibPath, err := job.compile(ctx, files)
	if err != nil {
		slog.Info("Incremental compile failed", "err", err)
		return false
	}

	if err := deploy(ctx, dylibPath, dirs, bs, wctx); err != nil {
		slog.Warn("Incremental deploy failed", "err", err)
		return false
	}

	ws.mu.Lock()
	ws.reloadCounter++
	ws.incrementalCount++
	ws.trackedFiles = append(tracked, newFiles...)
	maps.Copy(ws.snapshots, addedSnapshots)
	for _, f := range added {
		clean := filepath.Clean(f.AbsPath)
		ws.replaced[clean] = f.Members()
		touchTrackedFile(ws, clean)
	}
	ws.mu.Unlock()
	cleanOldDylibs(dirs.Thunk, job.counter-1)

	fmt.Fprintln(os.Stderr, "Preview incrementally reloaded.")
	return true
}

// touchTrackedFile bumps the LRU usage tick for a file.
// Must be called with ws.mu held.
func touchTrackedFile(ws *watchState, cleanPath string) {
	ws.usageTick++
	ws.lastUsed[cleanPath] = ws.usageTick
}

// evictLRU removes the least-recently-used entries from tracked to make room
// for new files. The source file is never evicted.
func evictLRU(tracked []string, sourceFile string, evictCount int, lastUsed map[string]int64) []string {
	if evictCount <= 0 || len(tracked) <= 1 {
		return tracked
	}

	cleanSource := filepath.Clean(sourceFile)

	// Collect eviction candidates (everything except source file).
	type entry struct {
		idx  int
		tick int64
	}
	var candidates []entry
	for i, f := range tracked {
		if filepath.Clean(f) == cleanSource {
			continue
		}
		candidates = append(candidates, entry{i, lastUsed[filepath.Clean(f)]})
	}

	// Sort by usage tick ascending (least recently used first).
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].tick < candidates[j].tick
	})

	evictSet := make(map[int]bool, evictCount)
	for i := 0; i < evictCount && i < len(candidates); i++ {
		slog.Debug("Evicting tracked file for capacity (LRU)", "file", tracked[candidates[i].idx])
		evictSet[candidates[i].idx] = true
	}

	var result []string
	for i, f := range tracked {
		if !evictSet[i] {
			result = append(result, f)
		}
	}
	return result
}

// handleSwitchFileCmd handles a file switch command from either legacy stdin or
// the protocol. It returns the source file that is previewed afterwards.
func handleSwitchFileCmd(
	ctx context.Context, newFile, sourceFile string,
	pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState,
) string {
	if newFile == "" {
		return sourceFile
	}
	fmt.Fprintf(os.Stderr, "\nSwitching file to %s...\n", newFile)
	if err := switchFile(ctx, newFile, pc, bs, dirs, wctx, ws); err != nil {
		fmt.Fprintf(os.Stderr, "File switch error: %v\n", err)
		return sourceFile
	}
	return newFile
}

// handleNextPreviewCmd cycles to the next preview index and hot-reloads.
func handleNextPreviewCmd(
	ctx context.Context, sourceFile string,
	bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState,
) {
	ws.mu.Lock()
	count := ws.previewCount
	if count <= 1 {
		ws.mu.Unlock()
		return
	}
	ws.previewIndex = (ws.previewIndex + 1) % count
	ws.previewSelector = strconv.Itoa(ws.previewIndex)
	newIdx := ws.previewIndex
	ws.mu.Unlock()
	fmt.Fprintf(os.Stderr, "\nSwitching to preview %d/%d...\n", newIdx+1, count)
	if err := reloadMultiFile(ctx, sourceFile, bs, dirs, wctx, ws); err != nil {
		fmt.Fprintf(os.Stderr, "Reload error: %v\n", err)
	}
}

// cleanOldDylibs removes thunk dylib, object, and Swift files older than keepAfter.
func cleanOldDylibs(thunkDir string, keepAfter int) {
	for i := range keepAfter {
		// Remove dylib and legacy .o files.
		for _, ext := range []string{".dylib", ".o"} {
			p := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d%s", i, ext))
			if err := os.Remove(p); err == nil {
				slog.Debug("Cleaned old thunk artifact", "path", p)
			}
		}
		// Remove per-file thunk .swift files (thunk_{counter}_*.swift).
		pattern := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d_*.swift", i))
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			if err := os.Remove(m); err == nil {
				slog.Debug("Cleaned old thunk file", "path", m)
			}
		}
	}
}
