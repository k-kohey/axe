package preview

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// eventLoopConfig holds all parameters for the unified event loop.
// Both single-stream (runWatcher) and multi-stream (runStreamLoop) paths
// build this struct and delegate to runEventLoop.
type eventLoopConfig struct {
	sourceFile string
	pc         ProjectConfig
	bs         *build.Settings
	dirs       previewDirs
	wctx       watchContext
	ws         *watchState
	hid        inputHandler

	// Event sources (receive-only channels).
	// A nil channel blocks forever in select, effectively disabling that case.
	fileChangeCh   <-chan string
	switchFileCh   <-chan string
	nextPreviewCh  <-chan struct{}
	forceRebuildCh <-chan struct{}
	inputCh        <-chan *pb.Input
	rulesCh        <-chan *nethook.Rules
	idbErrCh       <-chan error
	bootDiedCh     <-chan struct{}

	// onCancel is called when the context is cancelled (e.g. Ctrl+C).
	// May be nil if no cleanup message is needed.
	onCancel func()

	// bootErr returns the error from the boot companion process, if available.
	// Used to enrich the boot crash error message. May be nil.
	bootErr func() error

	// onFatal is called when a fatal event occurs (boot crash, idb error)
	// before returning the error. Multi-stream uses this to send StreamStopped.
	// May be nil for single-stream mode (no protocol events to send).
	onFatal func(reason, message string)
}

// fileChangeBuffer is the size of eventLoopConfig.fileChangeCh. The watcher drops events when it is
// full, and the loop does not receive any while it builds.
const fileChangeBuffer = 1000

// receiveAll returns first and what is waiting in ch.
func receiveAll(first string, ch <-chan string) []string {
	paths := []string{filepath.Clean(first)}
	for {
		select {
		case path := <-ch:
			paths = append(paths, filepath.Clean(path))
		default:
			slices.Sort(paths)
			return slices.Compact(paths)
		}
	}
}

// runEventLoop is the unified event loop shared by single-stream and multi-stream modes.
// It blocks until the context is cancelled or a fatal event occurs (boot crash, idb error).
func runEventLoop(ctx context.Context, cfg *eventLoopConfig) error {
	sourceFile := cfg.sourceFile

	inputCtx, stopInput := context.WithCancel(ctx)
	defer stopInput()
	go forwardInput(inputCtx, cfg.inputCh, cfg.hid)

	control := serveRemote(cfg.dirs, cfg.wctx.device, sourceFile)
	defer closeRemote(control, cfg.dirs)

	db := watch.NewDebouncer()
	defer db.Stop()

	// Undoing an edit that does not compile needs no reload, but the client has to know.
	reportRecovery := func() {
		if cfg.ws.reportedFailure && cfg.ws.upToDate() {
			sendResult(cfg.wctx, cfg.ws, false)
		}
	}
	// Finds changes from before the watcher was started, and those of dropped events.
	catchUp := func() {
		for _, path := range cfg.ws.missedChanges() {
			db.HandleFileChange(path, cfg.ws.trackedSet())
		}
		reportRecovery()
	}
	update := func() {
		if !cfg.ws.upToDate() {
			showCurrentCode(ctx, sourceFile, cfg.pc, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
		}
		catchUp()
	}
	catchUp()

	for {
		select {
		case <-ctx.Done():
			if cfg.onCancel != nil {
				cfg.onCancel()
			}
			return nil

		case path := <-cfg.fileChangeCh:
			for _, path := range cfg.ws.relevantChanges(receiveAll(path, cfg.fileChangeCh)) {
				db.HandleFileChange(path, cfg.ws.trackedSet())
			}
			reportRecovery()

		case <-db.TrackedCh:
			update()

		case <-db.DepCh:
			db.ClearDepTimer()
			update()

		case newFile := <-cfg.switchFileCh:
			shown := handleSwitchFileCmd(ctx, newFile, sourceFile, cfg.pc, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
			if shown != sourceFile {
				db.Reset() // the new preview is up to date
			}
			sourceFile = shown
			control.SetFile(sourceFile)
			catchUp()

		case <-cfg.nextPreviewCh:
			handleNextPreviewCmd(ctx, sourceFile, cfg.pc, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
			catchUp()

		case <-cfg.forceRebuildCh:
			rebuildAndRelaunch(ctx, sourceFile, cfg.pc, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
			catchUp()

		case rules := <-cfg.rulesCh:
			applyRules(ctx, rules, cfg.bs, cfg.dirs, &cfg.wctx, cfg.ws)
			catchUp()

		case request := <-control.Relaunches():
			request.Finish(relaunchOnRequest(ctx, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws))
			catchUp()

		case <-cfg.bootDiedCh:
			msg := "simulator crashed unexpectedly"
			if cfg.bootErr != nil {
				if err := cfg.bootErr(); err != nil {
					msg = fmt.Sprintf("simulator crashed: %v", err)
				}
			}
			if cfg.onFatal != nil {
				cfg.onFatal("runtime_error", msg)
			}
			return fmt.Errorf("boot companion died")

		case err, ok := <-cfg.idbErrCh:
			if ok && err != nil {
				msg := fmt.Sprintf("idb_companion error: %v", err)
				if cfg.onFatal != nil {
					cfg.onFatal("runtime_error", msg)
				}
				return fmt.Errorf("idb error: %w", err)
			}
		}
	}
}

// applyRules restarts the app with new network rules. The rules of a running app
// never change, so no request can see half of an update. A restart also drops the
// responses that the app keeps in memory.
func applyRules(ctx context.Context, rules *nethook.Rules, bs *build.Settings, dirs previewDirs, wctx *watchContext, ws *watchState) {
	fmt.Fprintln(os.Stderr, "\nNetwork rules changed, relaunching...")
	inj, err := prepareInjection(ctx, dirs, bs.DeploymentTarget, hooks{rules: rules, live: true}, wctx.toolchain)
	if err == nil {
		wctx.injection = inj
		err = relaunchCurrent(ctx, bs, dirs, *wctx, ws)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("Failed to apply the network rules", "err", err)
	}
}

// relaunchCurrent restarts the app with the preview that it shows. A failed launch is
// tried once more. The old app is gone by then, and asking for the same change again
// would have no effect.
func relaunchCurrent(ctx context.Context, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	thunk := ws.thunkDylib
	err := relaunch(ctx, thunk, dirs, bs, wctx, ws)
	if err != nil && ctx.Err() == nil {
		slog.Warn("Relaunch failed, trying once more", "err", err)
		err = relaunch(ctx, thunk, dirs, bs, wctx, ws)
	}
	return err
}

// runStreamLoop is the per-stream event loop for multi-stream mode.
// It assembles an eventLoopConfig from the stream and delegates to runEventLoop.
func runStreamLoop(ctx context.Context, s *stream, sm *StreamManager,
	bs *build.Settings, idbErrCh <-chan error) error {

	cfg := &eventLoopConfig{
		sourceFile:     s.file,
		pc:             sm.pc,
		bs:             bs,
		dirs:           s.dirs,
		wctx:           newStreamWatchContext(s, sm),
		ws:             s.ws,
		hid:            s.hid,
		fileChangeCh:   s.fileChangeCh,
		switchFileCh:   s.switchFileCh,
		nextPreviewCh:  s.nextPreviewCh,
		forceRebuildCh: s.forceRebuildCh,
		inputCh:        s.inputCh,
		rulesCh:        watchRules(ctx, s.networkRules),
		idbErrCh:       idbErrCh,
		onFatal: func(reason, message string) {
			s.sendStopped(sm.ew, reason, message, "")
		},
	}

	return runEventLoop(ctx, cfg)
}

func streamAppRunner(s *stream, fallback AppRunner) AppRunner {
	if s.appRunner != nil {
		return s.appRunner
	}
	return fallback
}

func newStreamWatchContext(s *stream, sm *StreamManager) watchContext {
	return watchContext{
		device:        s.deviceUDID,
		deviceSetPath: sm.deviceSetPath,
		injection:     s.injection,
		networkRules:  s.networkRules,
		streamID:      s.id,
		serve:         true,
		strict:        sm.strict,
		ew:            sm.ew,
		build:         sm.build,
		toolchain:     sm.toolchain,
		app:           streamAppRunner(s, sm.app),
		copier:        sm.copier,
		sources:       sm.sources,
	}
}
