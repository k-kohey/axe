package preview

import (
	"cmp"
	"context"
	"log/slog"
	"strings"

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
	sentCount int // the number of #Preview blocks that the client knows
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

	cfg.sendProblem(resultPhase(thunk.buildErr), thunk.buildErr)
	done = cfg.progress.begin("Launching app...")
	launched, previewErr := showPreview(ctx, cfg.bs, inj, thunk.dylibPath, cfg.dirs.Socket, app)
	done()
	inj = inj.withoutValues() // a relaunch keeps what the user or the app has stored since
	if !launched {
		return nil, &startError{"runtime_error", previewErr}
	}
	reportPreviewFailure(ctx, previewErr)
	if previewErr != nil && thunk.buildErr == nil {
		cfg.sendProblem(resultPhase(nil), previewErr)
	}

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

func (c streamClient) sendStatus(phase string) { c.sendProblem(phase, nil) }

// sendProblem sends a status with what is wrong, unless problem is nil.
func (c streamClient) sendProblem(phase string, problem error) {
	if c.ew == nil {
		return
	}
	status := &pb.StreamStatus{Phase: phase}
	if problem != nil {
		status.Diagnostic = limitDiagnostic(problem.Error())
	}
	if err := c.ew.Send(&pb.Event{
		StreamId: c.streamID,
		Payload:  &pb.Event_StreamStatus{StreamStatus: status},
	}); err != nil {
		slog.Warn("Failed to send StreamStatus", "streamId", c.streamID, "phase", phase, "err", err)
	}
}

// sendInputStatus tells why input does not reach the app, or with nil that it does again.
func (c streamClient) sendInputStatus(problem error) {
	if c.ew == nil {
		return
	}
	status := &pb.InputStatus{}
	if problem != nil {
		status.Error = problem.Error()
	}
	if err := c.ew.Send(&pb.Event{
		StreamId: c.streamID,
		Payload:  &pb.Event_InputStatus{InputStatus: status},
	}); err != nil {
		slog.Warn("Failed to send InputStatus", "streamId", c.streamID, "err", err)
	}
}

// maxDiagnostic is about what a user would still read. Clients keep the text and show it as a whole.
const maxDiagnostic = 64 << 10

// limitDiagnostic shortens the output of a compiler. The first error matters most, and a project with
// many warnings can have them all before it.
func limitDiagnostic(text string) string {
	if len(text) <= maxDiagnostic {
		return text
	}
	if i := strings.Index(text, "error:"); i >= 0 {
		text = text[strings.LastIndexByte(text[:i], '\n')+1:]
	}
	if len(text) > maxDiagnostic {
		text = strings.ToValidUTF8(text[:maxDiagnostic], "") + "\n(axe has printed the rest)"
	}
	return text
}

// sendStarted tells how many #Preview blocks the file of the stream has.
func (p *livePreview) sendStarted() {
	p.sentCount = p.ws.previewCount
	if p.ew == nil {
		return
	}
	if err := p.ew.Send(&pb.Event{
		StreamId: p.streamID,
		Payload:  &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: int32(p.sentCount)}},
	}); err != nil {
		slog.Warn("Failed to send StreamStarted", "streamId", p.streamID, "err", err)
	}
}

// resultPhase returns the phase after a launch, reload or rebuild. buildErr is why the current code
// does not compile, so that the preview shows an older version.
func resultPhase(buildErr error) string {
	if buildErr != nil {
		return "build_failed"
	}
	return "running"
}

// sendResult ends the progress that the client shows. buildErr is as for resultPhase.
func (p *livePreview) sendResult(buildErr error) {
	p.ws.reportedFailure, p.ws.failedUnedited = buildErr != nil, false
	p.sendProblem(resultPhase(buildErr), cmp.Or(buildErr, p.ws.previewErr))
}

// sendNeedsRebuild is sendResult for a preview that lacks a change which axe cannot build. The change
// counts as built from then on, so there is no failure that could end.
func (p *livePreview) sendNeedsRebuild() {
	p.ws.reportedFailure = false
	p.sendProblem(resultPhase(nil), errNeedsRebuild)
}
