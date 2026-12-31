package preview

import (
	"context"
	"fmt"
	"path/filepath"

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

// runEventLoop is the unified event loop shared by single-stream and multi-stream modes.
// It blocks until the context is cancelled or a fatal event occurs (boot crash, idb error).
func runEventLoop(ctx context.Context, cfg *eventLoopConfig) error {
	sourceFile := cfg.sourceFile

	db := watch.NewDebouncer()
	defer db.Stop()

	// The watcher drops events while nothing receives them, which is before the loop starts and
	// while it reacts to an event.
	catchUp := func() {
		for _, path := range cfg.ws.missedChanges() {
			db.HandleFileChange(path, cfg.ws.trackedSet())
		}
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
			path = filepath.Clean(path)
			if cfg.ws.relevantChange(path) {
				db.HandleFileChange(path, cfg.ws.trackedSet())
			}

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
			catchUp()

		case <-cfg.nextPreviewCh:
			handleNextPreviewCmd(ctx, sourceFile, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
			catchUp()

		case <-cfg.forceRebuildCh:
			rebuildAndRelaunch(ctx, sourceFile, cfg.pc, cfg.bs, cfg.dirs, cfg.wctx, cfg.ws)
			catchUp()

		case input := <-cfg.inputCh:
			if cfg.hid != nil {
				cfg.hid.HandleInput(ctx, input)
			}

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

// runStreamLoop is the per-stream event loop for multi-stream mode.
// It assembles an eventLoopConfig from the stream and delegates to runEventLoop.
func runStreamLoop(ctx context.Context, s *stream, sm *StreamManager,
	bs *build.Settings, idbErrCh <-chan error) error {

	wctx := watchContext{
		device:        s.deviceUDID,
		deviceSetPath: sm.deviceSetPath,
		loaderPath:    s.loaderPath,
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

	cfg := &eventLoopConfig{
		sourceFile:     s.file,
		pc:             sm.pc,
		bs:             bs,
		dirs:           s.dirs,
		wctx:           wctx,
		ws:             s.ws,
		hid:            s.hid,
		fileChangeCh:   s.fileChangeCh,
		switchFileCh:   s.switchFileCh,
		nextPreviewCh:  s.nextPreviewCh,
		forceRebuildCh: s.forceRebuildCh,
		inputCh:        s.inputCh,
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
