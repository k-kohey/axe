package preview

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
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

// resultPhase returns the phase after a launch, reload or rebuild. buildFailed means that the
// current code does not compile, so that the preview shows an older version.
func resultPhase(buildFailed bool) string {
	if buildFailed {
		return "build_failed"
	}
	return "running"
}

func sendResult(wctx watchContext, ws *watchState, buildFailed bool) {
	ws.reportedFailure = buildFailed
	sendWatchStatus(wctx, resultPhase(buildFailed))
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
	fileChangeCh := make(chan string, fileChangeBuffer)
	switchFileCh := make(chan string, 1)
	nextPreviewCh := make(chan struct{}, 1)
	forceRebuildCh := make(chan struct{}, 1)
	inputCh := make(chan *pb.Input, inputQueueSize)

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
		rulesCh:        watchRules(ctx, wctx.networkRules),
		idbErrCh:       idbErrCh,
		bootDiedCh:     bootDiedCh,
		onCancel: func() {
			fmt.Fprintln(os.Stderr, "\nStopping watcher...")
		},
	}

	return runEventLoop(ctx, cfg)
}

const hotReloadedMessage = "Preview hot-reloaded."

// showCurrentCode brings the current code of all files that the preview depends on into the
// running app, by hot reload if that is possible.
func showCurrentCode(ctx context.Context, sourceFile string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) {
	updatePreviewCount(sourceFile, ws)
	ws.seen = ws.readCode(ws.target)

	// Created AFTER updatePreviewCount so that a selector reset (e.g. preview
	// removed) is reflected in this compile cycle.
	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)
	plan := ws.plan(job, ws.target, ws.seen, pc.UsesBuildInfo())
	if pc.UsesBuildInfo() && len(plan.rejected) > 0 {
		// These changes stay out of the preview until the app is built elsewhere. Accept them as
		// the new baseline, or later body edits would not be hot-reloaded anymore.
		slog.Warn("Rebuild error", "err", errNeedsRebuild)
		ws.acceptUnbuiltCode(plan.rejected, ws.seen, bs.SwiftFlagsModule)
		if ws.upToDate() {
			return
		}
		plan = ws.plan(job, ws.target, ws.seen, true)
	}
	if plan.added > 0 && ws.incrementalCount >= defaultStaleThreshold {
		plan.missing = fmt.Errorf("the dependencies may be outdated after %d incremental reloads", ws.incrementalCount)
	}
	if plan.missing != nil && !pc.UsesBuildInfo() {
		slog.Info("Change is not hot-reloadable, performing full rebuild", "reason", plan.missing)
		rebuildAndRelaunch(ctx, sourceFile, pc, bs, dirs, wctx, ws)
		return
	}

	if plan.added > 0 {
		fmt.Fprintln(os.Stderr, "\nDependency changed, attempting incremental reload...")
	} else {
		fmt.Fprintln(os.Stderr, "\nFile changed, reloading...")
	}
	// NOTE: The dependency graph is intentionally NOT refreshed after hot-reload.
	// A body-only change could introduce a new type reference (e.g. NewView()),
	// but recomputing the graph here would add latency to the fastest path.
	// The graph is refreshed on the next structural change (rebuild) or file switch.
	err := reload(ctx, job, plan, wctx, ws)
	if err == nil || ctx.Err() != nil {
		return
	}
	if plan.added > 0 {
		slog.Info("Incremental reload failed, performing full rebuild", "err", err)
		rebuildAndRelaunch(ctx, sourceFile, pc, bs, dirs, wctx, ws)
		return
	}
	slog.Warn("Hot-reload error", "err", err)
	// Usually a mistake in the edit, which a rebuild would only report more slowly. But the edit
	// may also use code from other files that the app does not have yet, or be compiled against
	// modules that do not fit the app. Or the thunk has a member that cannot be replaced.
	if ws.buildFailed || ws.savedDuringBuild() || ws.otherFilesChanged(ctx, wctx.sources, pc.ProjectRoot()) {
		slog.Info("The error may have another cause, performing full rebuild")
		rebuildAndRelaunch(ctx, sourceFile, pc, bs, dirs, wctx, ws)
	}
}

// reload compiles a thunk for plan and hot-reloads it.
func reload(ctx context.Context, job thunkJob, plan *reloadPlan, wctx watchContext, ws *watchState) error {
	sendWatchStatus(wctx, "compiling_thunk")
	dylibPath, err := job.compile(ctx, plan.files)
	defer sendResult(wctx, ws, ctx.Err() == nil && cmp.Or(err, plan.missing) != nil)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	message := hotReloadedMessage
	if plan.added > 0 {
		message = "Preview incrementally reloaded."
	}
	if err := deploy(ctx, dylibPath, message, job.dirs, job.bs, wctx, ws); err != nil {
		return err
	}
	ws.reloaded(plan)
	cleanOldDylibs(job.dirs.Thunk, job.counter-1)
	return nil
}

// newWatchJob creates a job for the next thunk of the current preview.
func newWatchJob(sourceFile string, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) thunkJob {
	job := thunkJob{
		sourceFile: sourceFile,
		selector:   ws.previewSelector,
		counter:    ws.reloadCounter,
		cache:      ws.indexCache.Get(),
		bs:         bs,
		dirs:       dirs,
		toolchain:  wctx.toolchain,
		strict:     wctx.strict,
	}
	ws.reloadCounter++
	return job
}

// switchFile shows the preview of another source file, by hot reload if the running app contains
// everything that it needs. After an error, the current preview stays.
func switchFile(ctx context.Context, newSourceFile string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	if _, err := os.Stat(newSourceFile); err != nil {
		return fmt.Errorf("source file not found: %s", newSourceFile)
	}

	// A file without a #Preview is not worth the rebuilds below.
	if _, err := analysis.FindPreview(newSourceFile, "0"); err != nil {
		return err
	}

	const selector = "0"
	job := newWatchJob(newSourceFile, bs, dirs, wctx, ws)
	job.selector = selector
	target, err := job.resolveTarget(ctx, ws.preThunkDepth)
	if err != nil {
		return err
	}
	ws.builds.preview(newSourceFile, ws.sources(target)) // also if this fails, because the user edits the file
	code := ws.readCode(target)
	plan := ws.plan(job, target, code, true)

	// Compiled before a build is tried, because a failed one can leave behind a module that is
	// newer than the running app.
	var dylibPath string
	if pc.UsesBuildInfo() {
		// There is no rebuild to fall back to, so show what compiles, even of the missing changes.
		dylibPath, plan.files, err = job.compileExcludingFailures(ctx, plan.target.files)
		plan.target.files = plan.files
	} else {
		dylibPath, err = job.compile(ctx, plan.files)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && pc.UsesBuildInfo() {
		return err
	}

	var buildErr error
	if reason := cmp.Or(plan.missing, err); reason != nil && !pc.UsesBuildInfo() {
		slog.Info("The running app cannot show the current code of the file, rebuilding", "reason", reason)
		var rebuilt *rebuiltPreview
		rebuilt, code, buildErr = rebuildPreview(ctx, newSourceFile, selector, target, pc, bs, dirs, wctx, ws)
		if buildErr == nil {
			return launchRebuilt(ctx, rebuilt, code, selector, bs, dirs, wctx, ws)
		}
		if err != nil || plan.wrongModule != nil || ctx.Err() != nil {
			return buildErr
		}
	}

	if err := deploy(ctx, dylibPath, hotReloadedMessage, dirs, bs, wctx, ws); err != nil {
		return err
	}
	ws.adopt(plan.target, selector)
	ws.reloaded(plan)
	ws.seen = code
	cleanOldDylibs(dirs.Thunk, job.counter-1)
	switch {
	case plan.missing != nil && pc.UsesBuildInfo():
		slog.Warn("Rebuild error", "err", errNeedsRebuild)
		ws.acceptUnbuiltCode(plan.rejected, code, bs.SwiftFlagsModule)
	case buildErr != nil:
		reportLastBuildShown(buildErr)
	}
	return nil
}

// reportLastBuildShown tells the user why the preview does not contain the current code.
func reportLastBuildShown(reason error) {
	fmt.Fprintf(os.Stderr, "\n%v\nShowing the last successful build. Fix the error and save to rebuild.\n", reason)
}

// errNeedsRebuild is reported for changes that axe cannot bring into an app that it cannot build.
var errNeedsRebuild = fmt.Errorf("this change needs a rebuild: %w", build.ErrRebuildUnsupported)

// rebuildAndRelaunch rebuilds the app for changes that hot reload cannot bring in, and
// restarts it with the current preview. After an error, the previous app keeps running.
func rebuildAndRelaunch(ctx context.Context, sourceFile string, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) {
	updatePreviewCount(sourceFile, ws)
	selector := ws.previewSelector
	rebuilt, code, err := rebuildPreview(ctx, sourceFile, selector, ws.target, pc, bs, dirs, wctx, ws)
	ws.seen = code
	if err == nil {
		err = launchRebuilt(ctx, rebuilt, code, selector, bs, dirs, wctx, ws)
	}
	if err != nil {
		slog.Warn("Rebuild error", "err", err)
	}
}

// rebuiltPreview is a new build of the app with a thunk to launch it with.
type rebuiltPreview struct {
	target    *previewTarget
	dylibPath string
	counter   int // thunkJob.counter
}

// rebuildPreview performs an incremental build and generates a thunk for sourceFile. The running
// app is not affected. target tells which files the preview depended on before. The returned
// baseline is the code that was built, also after an error.
func rebuildPreview(ctx context.Context, sourceFile, selector string, target *previewTarget, pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) (_ *rebuiltPreview, code *baseline, err error) {
	// Checked up front, not left to build.Run: the "building" status below would otherwise
	// reach serve clients although nothing is built.
	if pc.UsesBuildInfo() {
		return nil, ws.readCode(target), errNeedsRebuild
	}
	fmt.Fprintln(os.Stderr, "\nRebuilding...")
	sendWatchStatus(wctx, "building")
	defer func() {
		if err != nil {
			ws.buildFailed = true
			sendResult(wctx, ws, ctx.Err() == nil)
		}
	}()

	code, err = rebuildApp(ctx, pc, bs, dirs, ws.indexCache, ws.builds, ws.knownFiles(target), wctx.build)
	ws.reportGenerated(code)
	if err != nil {
		return nil, code, err
	}
	sendWatchStatus(wctx, "compiling_thunk")
	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)
	job.selector = selector
	rebuilt := &rebuiltPreview{counter: job.counter}
	if rebuilt.target, err = job.resolveTarget(ctx, ws.preThunkDepth); err != nil {
		return nil, code, err
	}
	if rebuilt.dylibPath, err = job.compileForNewApp(ctx, rebuilt.target, code); err != nil {
		return nil, code, cmp.Or(ctx.Err(), err)
	}
	return rebuilt, code, nil
}

// launchRebuilt replaces the running app with a new build of code.
func launchRebuilt(ctx context.Context, rebuilt *rebuiltPreview, code *baseline, selector string, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	// Until the new app runs there is none, so if this fails, the next change has to try again.
	ws.replaceApp(&baseline{})
	ws.seen = code
	terminateApp(ctx, bs, wctx.device, wctx.deviceSetPath, wctx.app)

	sendWatchStatus(wctx, "installing")
	defer sendResult(wctx, ws, false)
	if _, err := installApp(ctx, bs, dirs, wctx.device, wctx.deviceSetPath, wctx.app, wctx.copier); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	ws.thunkDylib = rebuilt.dylibPath // the only one that matches the installed app, even if the launch fails
	if err := launchPreview(ctx, rebuilt.dylibPath, "Preview rebuilt and relaunched.", dirs, bs, wctx, ws); err != nil {
		return err
	}

	ws.replaceApp(code)
	ws.adopt(rebuilt.target, selector)
	cleanOldDylibs(dirs.Thunk, rebuilt.counter-1)
	return nil
}

// touchTrackedFile bumps the LRU usage tick for a file.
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
	pc ProjectConfig, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState,
) {
	count := ws.previewCount
	if count <= 1 {
		return
	}
	ws.previewIndex = (ws.previewIndex + 1) % count
	ws.previewSelector = strconv.Itoa(ws.previewIndex)
	ws.previewFailed = true // until the app shows it
	fmt.Fprintf(os.Stderr, "\nSwitching to preview %d/%d...\n", ws.previewIndex+1, count)
	job := newWatchJob(sourceFile, bs, dirs, wctx, ws)
	ws.seen = ws.readCode(ws.target)
	plan := ws.plan(job, ws.target, ws.seen, true)
	if plan.wrongModule != nil {
		slog.Info("Performing full rebuild", "reason", plan.wrongModule)
		rebuildAndRelaunch(ctx, sourceFile, pc, bs, dirs, wctx, ws)
		return
	}
	err := reload(ctx, job, plan, wctx, ws)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		fmt.Fprintf(os.Stderr, "Reload error: %v\n", err)
		if ws.buildFailed {
			slog.Info("The modules may be from a failed build, performing full rebuild")
			rebuildAndRelaunch(ctx, sourceFile, pc, bs, dirs, wctx, ws)
		}
	case plan.missing != nil:
		reportLastBuildShown(plan.missing)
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
