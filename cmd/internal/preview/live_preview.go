package preview

import (
	"context"
	"log/slog"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

// livePreview is a preview in a running app that follows its source, in watch and serve. Only the
// goroutine of its event loop may use it.
type livePreview struct {
	pc     ProjectConfig
	strict bool            // see Options
	bs     *build.Settings // of the last build
	dirs   previewDirs
	runners
	app          AppRunner
	injection    injection      // for the next launch of the app
	networkRules *nethook.Rules // the rules at launch, whose file the loop follows
	ws           *watchState

	device string // UDID of the simulator, for other axe commands
	streamClient
}

// startError is why a preview did not start.
type startError struct {
	reason string // for StreamStopped
	err    error
}

func (e *startError) Error() string { return e.err.Error() }

func (e *startError) Unwrap() error { return e.err }

// startPreview installs the app, launches it with thunk and has it show the preview. A preview that
// fails in the running app is no error, because the user fixes the cause by editing the source. Any
// error is a *startError.
func startPreview(ctx context.Context, cfg launchConfig, thunk *launchThunk, app AppRunner) (*livePreview, error) {
	cfg.sendStatus("installing")
	terminateApp(ctx, cfg.bs, app)
	done := cfg.progress.begin("Installing app on simulator...")
	_, err := installApp(ctx, cfg.bs, cfg.dirs, app, cfg.copier)
	done()
	if err != nil {
		return nil, &startError{"install_error", err}
	}

	attached := cfg.hooks()
	inj, err := prepareInjection(ctx, cfg.dirs, cfg.bs.DeploymentTarget, attached, cfg.toolchain)
	if err != nil {
		return nil, &startError{"build_error", err}
	}

	cfg.sendStatus(resultPhase(thunk.appStale))
	done = cfg.progress.begin("Launching app...")
	launched, previewErr := showPreview(ctx, cfg.bs, inj, thunk.dylibPath, cfg.dirs.Socket, app)
	done()
	inj = inj.withoutValues() // a relaunch keeps what the user or the app has stored since
	if !launched {
		return nil, &startError{"runtime_error", previewErr}
	}
	reportPreviewFailure(ctx, previewErr)

	return &livePreview{
		pc:           cfg.opts.PC,
		strict:       cfg.opts.Strict,
		bs:           cfg.bs,
		dirs:         cfg.dirs,
		runners:      cfg.runners,
		app:          app,
		injection:    inj,
		networkRules: attached.rules,
		ws:           newWatchState(thunk, previewErr, cfg.selector, cfg.indexCache, cfg.builds, cfg.opts.MaxThunkFiles, cfg.opts.PreThunkDepth),
		device:       cfg.device,
		streamClient: cfg.streamClient,
	}, nil
}

// streamClient tells the client of serve about a stream. The zero value, in watch, tells nobody.
type streamClient struct {
	streamID string
	ew       *protocol.EventWriter
}

func (c streamClient) sendStatus(phase string) {
	if c.ew == nil {
		return
	}
	if err := c.ew.Send(&pb.Event{
		StreamId: c.streamID,
		Payload:  &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase}},
	}); err != nil {
		slog.Warn("Failed to send StreamStatus", "streamId", c.streamID, "phase", phase, "err", err)
	}
}

// sendStarted tells how many #Preview blocks the file of the stream has.
func (c streamClient) sendStarted(previewCount int) {
	if c.ew == nil {
		return
	}
	if err := c.ew.Send(&pb.Event{
		StreamId: c.streamID,
		Payload:  &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: int32(previewCount)}},
	}); err != nil {
		slog.Warn("Failed to send StreamStarted", "streamId", c.streamID, "err", err)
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

func (p *livePreview) sendResult(buildFailed bool) {
	p.ws.reportedFailure = buildFailed
	p.sendStatus(resultPhase(buildFailed))
}
