package preview

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// runWatcher follows the source files and the lines of in, each of which asks for the next
// preview, and delegates to the unified event loop.
func runWatcher(ctx context.Context, p *livePreview, in io.Reader, newWatcher newWatcherFunc, runtimeErrCh <-chan error) error {
	watchRoot := p.pc.ProjectRoot()
	sw, err := newWatcher(ctx, watchRoot, p.sources)
	if err != nil {
		return fmt.Errorf("creating file watcher: %w", err)
	}
	defer sw.Close()

	fmt.Fprintf(os.Stderr, "Watching %s for changes (Enter to cycle previews, Ctrl+C to stop)...\n", watchRoot)

	fileChangeCh := make(chan watch.Change, fileChangeBuffer)
	const singleStreamID = "single"
	sw.AddListener(singleStreamID, fileChangeCh)

	nextPreviewCh := make(chan struct{}, 1)
	go cyclePreviews(in, nextPreviewCh)

	return p.runEventLoop(ctx, &eventLoopConfig{
		fileChangeCh:  fileChangeCh,
		nextPreviewCh: nextPreviewCh,
		rulesCh:       watchRules(ctx, p.networkRules),
		runtimeErrCh:  runtimeErrCh,
		onCancel: func() {
			fmt.Fprintln(os.Stderr, "\nStopping watcher...")
		},
	})
}

const hotReloadedMessage = "Preview hot-reloaded."

// showCurrentCode brings the current code of all files that the preview depends on into the
// running app, by hot reload if that is possible. If not, it asks postpone before it rebuilds the app,
// and leaves that to the next call if the answer is true.
func (p *livePreview) showCurrentCode(ctx context.Context, postpone func() bool) {
	ws := p.ws
	ws.updatePreviews()
	ws.seen = ws.readCode(ws.target)

	// Created AFTER updatePreviews so that a selector reset (e.g. preview
	// removed) is reflected in this compile cycle.
	job := p.newJob(ws.target.sourceFile, ws.previewSelector)
	plan := ws.plan(job, ws.target, ws.seen, p.pc.UsesBuildInfo())
	if p.pc.UsesBuildInfo() && len(plan.rejected) > 0 {
		// These changes stay out of the preview until the app is built elsewhere. Accept them as
		// the new baseline, or later body edits would not be hot-reloaded anymore.
		slog.Warn("Rebuild error", "err", errNeedsRebuild)
		ws.acceptUnbuiltCode(plan.rejected, ws.seen, p.bs.SwiftFlagsModule)
		if ws.upToDate() {
			p.sendNeedsRebuild()
			return
		}
		plan = ws.plan(job, ws.target, ws.seen, true)
		plan.needsRebuild = len(ws.unbuilt) > 0
	}
	if plan.added > 0 && ws.incrementalCount >= defaultStaleThreshold {
		plan.missing = fmt.Errorf("the dependencies may be outdated after %d incremental reloads", ws.incrementalCount)
	}
	if plan.missing != nil && !p.pc.UsesBuildInfo() {
		if postpone() {
			return
		}
		slog.Info("Change is not hot-reloadable, performing full rebuild", "reason", plan.missing)
		p.rebuildAndRelaunch(ctx)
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
	err := p.reload(ctx, job, plan)
	if err == nil || ctx.Err() != nil {
		return
	}
	if plan.added > 0 {
		slog.Info("Incremental reload failed, performing full rebuild", "err", err)
		p.rebuildAndRelaunch(ctx)
		return
	}
	slog.Warn("Hot-reload error", "err", err)
	// Usually a mistake in the edit, which a rebuild would only report more slowly. But the edit
	// may also use code from other files that the app does not have yet, or be compiled against
	// modules that do not fit the app. Or the thunk has a member that cannot be replaced.
	if ws.buildErr != nil || ws.savedDuringBuild() || ws.otherFilesChanged(ctx, p.sources, p.pc.ProjectRoot()) {
		slog.Info("The error may have another cause, performing full rebuild")
		p.rebuildAndRelaunch(ctx)
	}
}

// reload compiles a thunk for plan and hot-reloads it.
func (p *livePreview) reload(ctx context.Context, job thunkJob, plan *reloadPlan) error {
	p.sendStatus("compiling_thunk")
	dylibPath, err := p.compilePlan(ctx, job, plan)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	codeErr := err
	if codeErr == nil && plan.missing != nil && !plan.needsRebuild {
		codeErr = cmp.Or(p.ws.buildErr, plan.missing) // the user can only fix the first one
	}
	defer func() { // when it is known whether the app shows the preview
		if plan.needsRebuild && cmp.Or(codeErr, p.ws.previewErr) == nil {
			p.sendNeedsRebuild()
		} else {
			p.sendResult(codeErr)
		}
	}()
	if err != nil {
		return err
	}
	message := hotReloadedMessage
	if plan.added > 0 {
		message = "Preview incrementally reloaded."
	}
	if err := p.deploy(ctx, dylibPath, message); err != nil {
		return err
	}
	p.ws.reloaded(plan)
	cleanOldDylibs(p.dirs.Thunk, job.counter-1)
	return nil
}

// compilePlan compiles a thunk for plan, from which it removes the members that cannot be replaced.
func (p *livePreview) compilePlan(ctx context.Context, job thunkJob, plan *reloadPlan) (string, error) {
	dylibPath, excluded, err := job.compileExcluding(ctx, plan.files, p.ws.unreplacedMembers)
	if err != nil || len(excluded) == 0 {
		return dylibPath, err
	}
	files := plan.files
	plan.files = excludeMembers(files, excluded, job.sourceFile)
	plan.target.files = excludeMembers(plan.target.files, excluded, job.sourceFile)
	reportExcluded(files, plan.files)
	return dylibPath, nil
}

// newJob creates a job for the next thunk, which shows a preview of sourceFile.
func (p *livePreview) newJob(sourceFile, selector string) thunkJob {
	job := thunkJob{
		sourceFile: sourceFile,
		selector:   selector,
		counter:    p.ws.reloadCounter,
		cache:      p.ws.indexCache.Get(),
		bs:         p.bs,
		dirs:       p.dirs,
		toolchain:  p.toolchain,
		strict:     p.strict,
	}
	p.ws.reloadCounter++
	return job
}

// switchFile shows the preview of another source file, by hot reload if the running app contains
// everything that it needs. After an error, the current preview stays.
func (p *livePreview) switchFile(ctx context.Context, newSourceFile string, previewIndex int) error {
	if _, err := os.Stat(newSourceFile); err != nil {
		return fmt.Errorf("source file not found: %s", newSourceFile)
	}

	// A file without a #Preview is not worth the rebuilds below.
	if _, err := analysis.FindPreview(newSourceFile, "0"); err != nil {
		return err
	}

	ws := p.ws
	selector := selectorFor(newSourceFile, previewIndex)
	job := p.newJob(newSourceFile, selector)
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
	var mistaken []string
	if p.pc.UsesBuildInfo() {
		// There is no rebuild to fall back to, so show what compiles, even of the missing changes.
		dylibPath, plan.files, err = job.compileExcludingFailures(ctx, plan.target.files)
		rejected := allMembersOf(plan.target.files)
		plan.target.files, mistaken = retryMembers(plan.target.files, plan.files, func(path string) map[int]bool {
			if slices.Contains(plan.rejected, filepath.Clean(path)) {
				return rejected(path) // it needs a rebuild anyway
			}
			return ws.unreplacedMembers(path)
		}, job.sourceFile)
	} else {
		dylibPath, err = p.compilePlan(ctx, job, plan)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && p.pc.UsesBuildInfo() {
		return err
	}

	var buildErr error
	if reason := cmp.Or(plan.missing, err); reason != nil && !p.pc.UsesBuildInfo() {
		slog.Info("The running app cannot show the current code of the file, rebuilding", "reason", reason)
		var rebuilt *rebuiltPreview
		rebuilt, code, buildErr = p.rebuildPreview(ctx, target, selector)
		if buildErr == nil {
			return p.launchRebuilt(ctx, rebuilt, code, selector)
		}
		if err != nil || plan.wrongModule != nil || ctx.Err() != nil {
			return buildErr
		}
	}

	if err := p.deploy(ctx, dylibPath, hotReloadedMessage); err != nil {
		return err
	}
	ws.adopt(plan.target, selector)
	ws.reloaded(plan)
	ws.seen = code
	cleanOldDylibs(p.dirs.Thunk, job.counter-1)
	if p.pc.UsesBuildInfo() {
		for _, path := range mistaken {
			ws.shown[path], ws.mustRestart = nil, true
		}
		if plan.missing != nil {
			slog.Warn("Rebuild error", "err", errNeedsRebuild)
			ws.acceptUnbuiltCode(plan.rejected, code, p.bs.SwiftFlagsModule)
			ws.loseMembers()
		}
		if !ws.upToDate() { // there is a mistake, or an edit was undone
			p.showCurrentCode(ctx, func() bool { return false })
			return nil
		}
		if plan.missing != nil {
			p.sendNeedsRebuild()
			return nil
		}
	}
	if buildErr != nil {
		reportLastBuildShown(buildErr)
	}
	p.sendResult(cmp.Or(buildErr, plan.missing))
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
func (p *livePreview) rebuildAndRelaunch(ctx context.Context) {
	p.ws.updatePreviews()
	selector := p.ws.previewSelector
	rebuilt, code, err := p.rebuildPreview(ctx, p.ws.target, selector)
	p.ws.seen = code
	if err == nil {
		err = p.launchRebuilt(ctx, rebuilt, code, selector)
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

// rebuildPreview performs an incremental build and generates a thunk for the source file of target,
// whose dependencies can be others afterwards. The running app is not affected. The returned
// baseline is the code that was built, also after an error.
func (p *livePreview) rebuildPreview(ctx context.Context, target *previewTarget, selector string) (_ *rebuiltPreview, code *baseline, err error) {
	ws := p.ws
	// Checked up front, not left to build.Run: the "building" status below would otherwise
	// reach serve clients although nothing is built.
	if p.pc.UsesBuildInfo() {
		return nil, ws.readCode(target), errNeedsRebuild
	}
	fmt.Fprintln(os.Stderr, "\nRebuilding...")
	p.sendStatus("building")
	defer func() {
		if err != nil {
			ws.buildErr = err
			if ctx.Err() == nil {
				p.sendResult(err)
			}
		}
	}()

	code, err = rebuildApp(ctx, p.pc, p.bs, p.dirs, ws.indexCache, ws.builds, ws.knownFiles(target), p.build)
	ws.reportGenerated(code)
	if err != nil {
		return nil, code, err
	}
	p.sendStatus("compiling_thunk")
	job := p.newJob(target.sourceFile, selector)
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
func (p *livePreview) launchRebuilt(ctx context.Context, rebuilt *rebuiltPreview, code *baseline, selector string) error {
	ws := p.ws
	// Until the new app runs there is none, so if this fails, the next change has to try again.
	ws.replaceApp(&baseline{})
	ws.seen = code
	terminateApp(ctx, p.bs, p.app)

	p.sendStatus("installing")
	defer func() { p.sendResult(nil) }() // the new code compiles, but the app can fail to start
	if _, err := installApp(ctx, p.bs, p.dirs, p.app, p.copier); err != nil {
		ws.previewErr = fmt.Errorf("install: %w", err)
		return ws.previewErr
	}
	// The only thunk that matches the installed app, even if the launch fails.
	ws.thunkDylib, ws.previewMissing = rebuilt.dylibPath, rebuilt.target.sourceFile != ws.target.sourceFile
	if err := p.launchPreview(ctx, rebuilt.dylibPath, "Preview rebuilt and relaunched."); err != nil {
		return err
	}

	ws.replaceApp(code)
	ws.adopt(rebuilt.target, selector)
	cleanOldDylibs(p.dirs.Thunk, rebuilt.counter-1)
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

// handleShowCmd goes on to the preview of a command.
func (p *livePreview) handleShowCmd(ctx context.Context, show *pb.Show) {
	p.shownLast = show.GetNumber()
	if show.GetFile() != p.ws.target.sourceFile {
		p.showFile(ctx, show.GetFile(), int(show.GetPreviewIndex()))
		return
	}
	p.ws.updatePreviews() // the watcher may not have reported the last edit yet
	index := int(show.GetPreviewIndex())
	if index >= len(p.ws.previewTitles) {
		index = 0
	}
	if index == p.ws.previewIndex {
		p.sendStarted()
		return
	}
	p.showPreviewAt(ctx, index)
}

// showFile switches to a preview of another file and reports an error to the user.
func (p *livePreview) showFile(ctx context.Context, newFile string, previewIndex int) {
	fmt.Fprintf(os.Stderr, "\nSwitching file to %s...\n", newFile)
	p.sendStatus("compiling_thunk")
	if err := p.switchFile(ctx, newFile, previewIndex); err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "File switch error: %v\n", err)
			p.sendStatus("switch_failed")
		}
		return
	}
	p.sendStarted()
}

// handleForceRebuildCmd rebuilds the app, although the preview may show the current code.
func (p *livePreview) handleForceRebuildCmd(ctx context.Context) {
	if p.pc.UsesBuildInfo() {
		slog.Warn("Rebuild error", "err", build.ErrRebuildUnsupported)
		if p.ws.failure == nil { // the client shows something more important
			p.sendProblem(resultPhase(nil), build.ErrRebuildUnsupported)
		}
		return
	}
	unedited := p.ws.upToDate()
	p.rebuildAndRelaunch(ctx)
	p.ws.failedUnedited = unedited && p.ws.failure != nil
}

// handleNextPreviewCmd goes on to the next preview of the file, after the last one to the first.
func (p *livePreview) handleNextPreviewCmd(ctx context.Context) {
	ws := p.ws
	ws.updatePreviews() // the watcher may not have reported the last edit yet
	if count := len(ws.previewTitles); count > 1 {
		p.showPreviewAt(ctx, (ws.previewIndex+1)%count)
	}
}

// showPreviewAt hot-reloads another preview of the file.
func (p *livePreview) showPreviewAt(ctx context.Context, index int) {
	ws := p.ws
	ws.choosePreview(index)
	p.sendStarted() // at once, because the client can replace the stream before the app shows the preview
	fmt.Fprintf(os.Stderr, "\nSwitching to preview %d/%d...\n", index+1, len(ws.previewTitles))
	job := p.newJob(ws.target.sourceFile, ws.previewSelector)
	ws.seen = ws.readCode(ws.target)
	plan := ws.plan(job, ws.target, ws.seen, true)
	if plan.wrongModule != nil {
		slog.Info("Performing full rebuild", "reason", plan.wrongModule)
		p.rebuildAndRelaunch(ctx)
		return
	}
	err := p.reload(ctx, job, plan)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		fmt.Fprintf(os.Stderr, "Reload error: %v\n", err)
		if ws.buildErr != nil {
			slog.Info("The modules may be from a failed build, performing full rebuild")
			p.rebuildAndRelaunch(ctx)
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
