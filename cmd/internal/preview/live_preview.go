package preview

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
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

	device    string // UDID of the simulator
	deviceSet string // path of the device set that contains it, if there is a client
	streamClient
	sent      *pb.StreamStarted // what the client knows
	shownLast int64             // number of the last pb.Show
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
		deviceSet:    cfg.deviceSet,
		streamClient: cfg.streamClient,
	}, nil
}

// streamClient tells the client of Serve about a stream. The zero value, in watch, tells nobody.
type streamClient struct {
	streamID string
	emit     func(*pb.Event)
}

// send passes on an event, whose ID it sets.
func (c streamClient) send(event *pb.Event) {
	if c.emit != nil {
		event.StreamId = c.streamID
		c.emit(event)
	}
}

func (c streamClient) sendStatus(phase string) { c.sendProblem(phase, nil) }

// sendProblem sends a status with what is wrong, unless problem is nil.
func (c streamClient) sendProblem(phase string, problem error) {
	status := &pb.StreamStatus{Phase: phase}
	if problem != nil {
		status.Diagnostic = limitDiagnostic(problem.Error())
	}
	c.send(&pb.Event{Payload: &pb.Event_StreamStatus{StreamStatus: status}})
}

// sendInputStatus tells why input does not reach the app, or with nil that it does again.
func (c streamClient) sendInputStatus(problem error) {
	status := &pb.InputStatus{}
	if problem != nil {
		status.Error = limitDiagnostic(problem.Error())
	}
	c.send(&pb.Event{Payload: &pb.Event_InputStatus{InputStatus: status}})
}

// sendChecked answers the checks up to number. problem is why the simulator does not show the current code.
func (c streamClient) sendChecked(number int64, problem error) {
	checked := &pb.Checked{Number: number}
	if problem != nil {
		checked.Problem = limitDiagnostic(problem.Error())
	}
	c.send(&pb.Event{Payload: &pb.Event_Checked{Checked: checked}})
}

// maxDiagnostic is about what a user would still read. Clients keep the text and show it as a whole.
const maxDiagnostic = 64 << 10

// limitDiagnostic shortens the output of a compiler. The first error matters most, and a project with
// many warnings can have them all before it. Clients need valid UTF-8, unlike the source that swiftc quotes.
func limitDiagnostic(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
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

// sendStarted tells where the app runs, which #Preview blocks the file of the stream has, and which one is
// chosen.
func (p *livePreview) sendStarted() {
	p.sent = &pb.StreamStarted{
		PreviewTitles: p.ws.previewTitles, DeviceUdid: p.device, DeviceSet: p.deviceSet,
		File: p.ws.target.sourceFile, PreviewIndex: int32(p.ws.previewIndex), Show: p.shownLast,
	}
	p.send(&pb.Event{Payload: &pb.Event_StreamStarted{StreamStarted: p.sent}})
}

// sendPreviews is sendStarted if an edit has changed the #Preview blocks since.
func (p *livePreview) sendPreviews() {
	if !slices.Equal(p.ws.previewTitles, p.sent.GetPreviewTitles()) || int32(p.ws.previewIndex) != p.sent.GetPreviewIndex() {
		p.sendStarted()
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
	p.ws.failure, p.ws.failedUnedited = buildErr, false
	p.sendProblem(resultPhase(buildErr), cmp.Or(buildErr, p.ws.previewErr))
}

// sendNeedsRebuild is sendResult for a preview that lacks a change which axe cannot build. The change
// counts as built from then on, so there is no failure that could end.
func (p *livePreview) sendNeedsRebuild() {
	p.ws.failure = nil
	p.sendProblem(resultPhase(nil), errNeedsRebuild)
}
