package preview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// eventLoopConfig says what livePreview.runEventLoop reacts to. Watch (runWatcher) and serve
// (runStreamLoop) differ in that.
type eventLoopConfig struct {
	hid inputHandler // of inputs

	// Event sources (receive-only channels).
	// A nil channel blocks forever in select, effectively disabling that case.
	fileChangeCh   <-chan watch.Change
	switchFileCh   <-chan string
	nextPreviewCh  <-chan struct{}
	forceRebuildCh <-chan struct{}
	checkCh        <-chan int64 // the numbers of checks (see livePreview.follow)
	inputs         *inputQueue  // nil if nobody sends any
	rulesCh        <-chan *nethook.Rules
	runtimeErrCh   <-chan error

	// onCancel is called when the context is cancelled (e.g. Ctrl+C).
	// May be nil if no cleanup message is needed.
	onCancel func()

	// onFatal is called when the simulator is gone, before returning the error. Multi-stream uses this to send StreamStopped.
	// May be nil for single-stream mode (no protocol events to send).
	onFatal func(reason, message string)
}

// commandWaits reports whether there is something to do first before a check is answered.
func (c *eventLoopConfig) commandWaits() bool {
	return len(c.switchFileCh)+len(c.nextPreviewCh)+len(c.forceRebuildCh)+len(c.fileChangeCh) > 0
}

// fileChangeBuffer is the size of eventLoopConfig.fileChangeCh. The watcher drops events when it is
// full, and the loop does not receive any while it builds.
const fileChangeBuffer = 1000

// receiveAll returns first and what is waiting in ch, but only the last change of each file.
func receiveAll(first watch.Change, ch <-chan watch.Change) []watch.Change {
	changes := []watch.Change{first}
	for {
		select {
		case change := <-ch:
			changes = append(changes, change)
		default:
			slices.SortFunc(changes, func(a, b watch.Change) int {
				return cmp.Or(cmp.Compare(a.Path, b.Path), b.At.Compare(a.At))
			})
			return slices.CompactFunc(changes, func(a, b watch.Change) bool { return a.Path == b.Path })
		}
	}
}

// runEventLoop is the unified event loop shared by single-stream and multi-stream modes.
// It blocks until the context is cancelled or the simulator is gone.
func (p *livePreview) runEventLoop(ctx context.Context, cfg *eventLoopConfig) error {
	inputCtx, stopInput := context.WithCancel(ctx)
	defer stopInput()
	if cfg.inputs != nil {
		go forwardInput(inputCtx, cfg.inputs, cfg.hid, p.sendInputStatus)
	}

	control := p.serveRemote()
	defer p.closeRemote(control)

	db := watch.NewDebouncer()
	defer db.Stop()

	// Undoing an edit that does not compile needs no reload, but the client has to know.
	reportRecovery := func() {
		if p.ws.failure != nil && !p.ws.failedUnedited && p.ws.upToDate() {
			p.ws.updatePreviewCount()
			p.sendResult(nil)
		}
		if p.ws.previewCount != p.sentCount {
			p.sendStarted()
		}
	}
	// Finds changes from before the watcher was started, and those of dropped events.
	catchUp := func() {
		for _, path := range p.ws.missedChanges() {
			db.HandleFileChange(path, p.ws.trackedSet())
		}
		reportRecovery()
	}
	update := func() {
		if !p.ws.upToDate() {
			p.showCurrentCode(ctx, db.PostponeRebuild)
		}
		catchUp()
	}
	catchUp()

	var check int64 // the number of the last check until it is answered
	always := make(chan struct{})
	close(always)
	for {
		var checkNow <-chan struct{}
		if check != 0 && !cfg.commandWaits() {
			checkNow = always
		}
		select {
		case <-ctx.Done():
			if cfg.onCancel != nil {
				cfg.onCancel()
			}
			return nil

		case change := <-cfg.fileChangeCh:
			for _, path := range p.ws.relevantChanges(receiveAll(change, cfg.fileChangeCh)) {
				db.HandleFileChange(path, p.ws.trackedSet())
			}
			reportRecovery()

		case <-db.TrackedCh:
			db.Received()
			update()

		case <-db.DepCh:
			db.Received()
			update()

		case check = <-cfg.checkCh:

		case <-checkNow:
			reportRecovery() // the watcher need not have reported yet that an edit was undone
			isPending := db.Pending()
			db.Reset()
			if p.follow(ctx, isPending) {
				catchUp()
				continue // there can be changes again, or commands
			}
			problem := p.problem(ctx)
			if !p.ws.upToDate() && p.ws.changedSinceTry(nil) {
				continue // edited while the app was asked
			}
			p.sendChecked(check, problem)
			check = 0

		case newFile := <-cfg.switchFileCh:
			before := p.ws.target.sourceFile
			p.handleSwitchFileCmd(ctx, newFile)
			if p.ws.target.sourceFile != before {
				db.Reset() // the new preview is up to date
			}
			control.SetFile(p.ws.target.sourceFile)
			catchUp()

		case <-cfg.nextPreviewCh:
			p.handleNextPreviewCmd(ctx)
			catchUp()

		case <-cfg.forceRebuildCh:
			p.handleForceRebuildCmd(ctx)
			catchUp()

		case rules := <-cfg.rulesCh:
			p.applyRules(ctx, rules)
			catchUp()

		case request := <-control.Relaunches():
			request.Finish(p.relaunchOnRequest(ctx))
			catchUp()

		case err := <-cfg.runtimeErrCh:
			if err == nil {
				continue
			}
			if cfg.onFatal != nil {
				cfg.onFatal("runtime_error", fmt.Sprintf("idb_companion error: %v", err))
			}
			return fmt.Errorf("the simulator stopped: %w", err)
		}
	}
}

// follow brings the code that is on disk now into the app, without waiting for the watcher to report a change
// or for more changes. It returns false if that would make no difference: the app shows the code, or it has
// been tried without success. isPending tells that it has not been tried yet.
//
// It also looks where the watcher need not: a file that the preview uses only since a hot reload is not among
// its dependencies, so the app can have an older version of it. Without a dependency graph, any file may be one.
func (p *livePreview) follow(ctx context.Context, isPending bool) bool {
	ws := p.ws
	projectFiles := func() []string { return projectFiles(ctx, p.sources, p.pc.ProjectRoot()) }
	if ws.target.depGraph == nil && ws.noticeChanges(projectFiles()) {
		isPending = true
	}
	if paths := ws.undoneElsewhere(); len(paths) > 0 && ws.mayUseOtherFiles() {
		ws.acceptUnbuiltCode(paths, readBaseline(paths), p.bs.SwiftFlagsModule)
		isPending = true
	}
	switch {
	case !ws.upToDate():
		if !isPending && !ws.changedSinceTry(projectFiles()) {
			return false
		}
		p.showCurrentCode(ctx, func() bool { return false })
	case ws.failedUnedited:
		if !ws.changedSinceTry(projectFiles()) {
			return false
		}
		p.handleForceRebuildCmd(ctx)
	case p.mayLackCode(ctx) && !p.pc.UsesBuildInfo():
		slog.Info("The preview may have started to use files that have changed, performing full rebuild")
		p.handleForceRebuildCmd(ctx)
	default:
		return false
	}
	return true
}

// mayLackCode reports whether files have changed that the preview may use only since a hot reload.
func (p *livePreview) mayLackCode(ctx context.Context) bool {
	return p.ws.mayUseOtherFiles() && (p.ws.replacedElsewhere() || p.ws.otherFilesChanged(ctx, p.sources, p.pc.ProjectRoot()))
}

// problem returns why the app does not show the current code, or nil if it does. It asks the app, because a
// preview can crash after it was shown, which nothing else tells.
func (p *livePreview) problem(ctx context.Context) error {
	ws := p.ws
	if problem := cmp.Or(ws.failure, ws.previewErr); problem != nil {
		return problem
	}
	if err := codegen.Ping(ctx, p.dirs.Socket); err != nil && ctx.Err() == nil {
		ws.previewFailed, ws.previewErr = true, fmt.Errorf("the app did not survive the preview: %w", err)
		p.sendResult(nil)
		return ws.previewErr
	}
	if ws.lacksUnbuiltCode() || p.pc.UsesBuildInfo() && p.mayLackCode(ctx) {
		return errNeedsRebuild
	}
	if !ws.upToDate() {
		return errors.New("the app shows older code")
	}
	return nil
}

// applyRules restarts the app with new network rules. The rules of a running app
// never change, so no request can see half of an update. A restart also drops the
// responses that the app keeps in memory.
func (p *livePreview) applyRules(ctx context.Context, rules *nethook.Rules) {
	fmt.Fprintln(os.Stderr, "\nNetwork rules changed, relaunching...")
	inj, err := prepareInjection(ctx, p.dirs, p.bs.DeploymentTarget, hooks{rules: rules, live: true}, p.toolchain)
	if err == nil {
		p.injection = inj
		err = p.relaunchCurrent(ctx)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("Failed to apply the network rules", "err", err)
	}
}

// relaunchCurrent restarts the app with the preview that it shows. A failed launch is
// tried once more. The old app is gone by then, and asking for the same change again
// would have no effect.
func (p *livePreview) relaunchCurrent(ctx context.Context) error {
	thunk, missing := p.ws.thunkDylib, p.ws.previewMissing
	err := p.relaunch(ctx, thunk)
	if err != nil && ctx.Err() == nil {
		slog.Warn("Relaunch failed, trying once more", "err", err)
		err = p.relaunch(ctx, thunk)
	}
	if missing {
		p.ws.previewFailed, p.ws.previewMissing = true, true // the thunk is still that of another preview
	}
	if ctx.Err() == nil && p.ws.failure == nil {
		p.sendResult(nil) // the restart can have solved a problem of the preview, or caused one
	}
	return err
}

// runStreamLoop is the event loop of a stream in serve.
func runStreamLoop(ctx context.Context, s *stream, p *livePreview, runtimeErrCh <-chan error) error {
	return p.runEventLoop(ctx, &eventLoopConfig{
		hid:            s.hid,
		fileChangeCh:   s.fileChangeCh,
		switchFileCh:   s.switchFileCh,
		nextPreviewCh:  s.nextPreviewCh,
		forceRebuildCh: s.forceRebuildCh,
		checkCh:        s.checkCh,
		inputs:         s.inputs,
		rulesCh:        watchRules(ctx, p.networkRules),
		runtimeErrCh:   runtimeErrCh,
		onFatal: func(reason, message string) {
			s.sendFailed(ctx, reason, message, "")
		},
	})
}
