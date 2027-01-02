package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/simdevice"
	"github.com/k-kohey/axe/internal/simruntime"
	"golang.org/x/sync/errgroup"
)

// simRuntimeAppRunner is the AppRunner for the simulator of a session.
type simRuntimeAppRunner struct {
	manager   simruntime.Manager
	sessionID string
}

func newSimRuntimeAppRunner(manager simruntime.Manager, sessionID string) *simRuntimeAppRunner {
	return &simRuntimeAppRunner{manager: manager, sessionID: sessionID}
}

func (r *simRuntimeAppRunner) Terminate(ctx context.Context, bundleID string) error {
	return r.manager.TerminateApp(ctx, r.sessionID, bundleID)
}

func (r *simRuntimeAppRunner) Install(ctx context.Context, appPath string) error {
	return r.manager.InstallApp(ctx, r.sessionID, appPath)
}

func (r *simRuntimeAppRunner) Launch(ctx context.Context, bundleID string, env map[string]string) (int, error) {
	return r.manager.LaunchApp(ctx, r.sessionID, bundleID, env, nil)
}

func (r *simRuntimeAppRunner) StartOver(ctx context.Context) (bool, error) {
	return r.manager.StartOver(ctx, r.sessionID)
}

type simRuntimeInputHandler struct {
	manager   simruntime.Manager
	sessionID string
	socket    string // of the loader in the app
}

func (h *simRuntimeInputHandler) HandleInput(ctx context.Context, input *pb.Input) error {
	text := input.GetText().GetValue()
	// Return and Delete do more than to change the text, so they are always keys.
	isText := text != "" && text != "\n" && text != "\b"
	if isText {
		if err := codegen.InsertText(ctx, h.socket, text); !errors.Is(err, codegen.ErrNoFocus) {
			return err
		}
	}
	// A view without a text field can react to keys.
	err := h.manager.SendInput(ctx, h.sessionID, inputToRuntimeEvent(input))
	if isText && errors.Is(err, simdevice.ErrNoKey) {
		return codegen.ErrNoFocus
	}
	return err
}

func inputToRuntimeEvent(input *pb.Input) simruntime.InputEvent {
	switch {
	case input.GetTouchDown() != nil:
		p := input.GetTouchDown()
		return simruntime.InputEvent{TouchDown: &simruntime.Point{X: p.GetX(), Y: p.GetY()}}
	case input.GetTouchMove() != nil:
		p := input.GetTouchMove()
		return simruntime.InputEvent{TouchMove: &simruntime.Point{X: p.GetX(), Y: p.GetY()}}
	case input.GetTouchUp() != nil:
		p := input.GetTouchUp()
		return simruntime.InputEvent{TouchUp: &simruntime.Point{X: p.GetX(), Y: p.GetY()}}
	case input.GetScroll() != nil:
		s := input.GetScroll()
		return simruntime.InputEvent{Scroll: &simruntime.Scroll{X: s.GetX(), Y: s.GetY(), DeltaX: s.GetDeltaX(), DeltaY: s.GetDeltaY()}}
	case input.GetText() != nil:
		return simruntime.InputEvent{Text: input.GetText().GetValue()}
	default:
		return simruntime.InputEvent{}
	}
}

func (sm *StreamManager) simruntimeStreamLauncher(ctx context.Context, s *stream) {
	// Fail before the slow boot and build if there is nothing to preview.
	if _, err := analysis.FindPreview(s.file, s.selector()); err != nil {
		s.sendFailed(ctx, "build_error", err.Error(), "")
		return
	}

	info, prepared, err := sm.bootAndBuild(ctx, s)
	if err != nil {
		s.sendStartError(ctx, err)
		return
	}
	cfg := sm.launchConfig(s, info.DeviceUDID, prepared.Settings, prepared.Built)
	thunk, err := compileLaunchThunk(ctx, cfg)
	if err != nil {
		s.sendFailed(ctx, "build_error", err.Error(), "")
		return
	}
	p, err := startPreview(ctx, cfg, thunk, s.appRunner)
	if err != nil {
		s.sendStartError(ctx, err)
		return
	}

	p.sendStarted()

	runtimeErrCh := make(chan error, 1)
	go relaySimRuntimeVideo(ctx, s.simulators, info.ID, s.streamClient, runtimeErrCh)
	go relaySimRuntimeEvents(ctx, s.simulators, info.ID, runtimeErrCh)

	sm.watcher.AddListener(s.streamID, s.fileChangeCh)

	if err := runStreamLoop(ctx, s, p, runtimeErrCh); err != nil {
		slog.Info("Stream loop exited", "streamId", s.streamID, "err", err)
	}
}

// bootAndBuild gets a simulator for the stream and builds the app, at the same time. The first of the
// two that fails ends the other one. Any error is a *startError.
func (sm *StreamManager) bootAndBuild(ctx context.Context, s *stream) (info *simruntime.SessionInfo, prepared *build.Result, err error) {
	s.sendStatus("booting")
	sm.builds.expect(s.file)
	g, gctx := errgroup.WithContext(ctx)

	booted := make(chan struct{})
	g.Go(func() (err error) {
		defer catchPanic(&err)
		if s.simulators, s.deviceSet, err = sm.runtimeFor(gctx, s.deviceUDID); err != nil {
			return &startError{"resource_error", err}
		}
		info, err = s.simulators.CreateSession(gctx, simruntime.CreateSessionRequest{
			DeviceUDID: s.deviceUDID,
			DeviceType: s.deviceType,
			Runtime:    s.runtime,
		})
		if err != nil {
			return &startError{"resource_error", fmt.Errorf("creating simruntime session: %w", err)}
		}
		s.runtimeSessionID = info.ID
		s.appRunner = newSimRuntimeAppRunner(s.simulators, info.ID)
		if s.dirs, err = newPreviewDirs(sm.opts.PC.PrimaryPath(), info.DeviceUDID); err != nil {
			return &startError{"resource_error", err}
		}
		s.hid = &simRuntimeInputHandler{manager: s.simulators, sessionID: info.ID, socket: s.dirs.Socket}
		close(booted)
		return nil
	})

	// Until both are done, only this part reports to the client. If the other one did as well, a phase
	// could follow the end of the stream and replace its error on the screen.
	building := false
	g.Go(func() (err error) {
		defer catchPanic(&err)
		prepared, err = sm.preparer.Prepare(gctx, func() {
			building = true
			s.sendStatus("building")
		})
		if err != nil {
			// At once, because it takes a while to end a boot. What is reported afterwards has no effect.
			s.sendFailed(gctx, "build_error", "Build failed", err.Error())
			return &startError{"build_error", err}
		}
		select {
		case <-booted:
		default:
			if building {
				s.sendStatus("booting")
			}
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	if !building {
		s.sendStatus("reusing_build")
	}
	return info, prepared, nil
}

// catchPanic has to be deferred. It turns a panic into an error for the goroutine of the stream. Left
// alone, a panic in any other goroutine ends all streams.
func catchPanic(err *error) {
	if r := recover(); r != nil {
		slog.Error("Start of a stream panicked", "panic", r)
		*err = &startError{"internal_error", fmt.Errorf("%v", r)}
	}
}

// selector returns which preview the stream starts with: the one that the client wants, or the first one if an
// edit has removed that.
func (s *stream) selector() string {
	if s.previewIndex > 0 {
		if blocks, err := analysis.PreviewBlocks(s.file); err != nil || s.previewIndex >= len(blocks) {
			return "0"
		}
	}
	return strconv.Itoa(s.previewIndex)
}

func (sm *StreamManager) launchConfig(s *stream, device string, bs *build.Settings, justBuilt bool) launchConfig {
	return launchConfig{
		opts:         sm.opts,
		runners:      sm.runners,
		sourceFile:   s.file,
		selector:     s.selector(),
		bs:           bs,
		dirs:         s.dirs,
		indexCache:   sm.indexCache,
		builds:       sm.builds,
		justBuilt:    justBuilt,
		device:       device,
		deviceSet:    s.deviceSet,
		hooks:        sm.latestHooks,
		streamClient: s.streamClient,
	}
}

// latestHooks reads the files of the rules and values again, which may have changed since serve
// started.
func (sm *StreamManager) latestHooks() hooks {
	rules := sm.opts.NetworkRules
	if rules != nil {
		// If the file has a mistake at this moment, the stream starts with the rules from the
		// start of serve, which can be older than the ones that other streams kept. Fixing the
		// mistake updates all streams.
		rules = rules.Latest()
	}
	values := sm.opts.StoredValues
	if values != nil {
		// As for the rules, a mistake must not keep the preview from being shown.
		var err error
		if values, err = values.Latest(); err != nil {
			slog.Warn("Using the stored values from the start of serve", "err", err)
		}
	}
	return hooks{rules: rules, values: values, live: true}
}

func relaySimRuntimeVideo(ctx context.Context, manager simruntime.Manager, sessionID string, client streamClient, errCh chan<- error) {
	frames, err := manager.WatchVideo(ctx, sessionID, 30)
	if err != nil {
		reportSimRuntimeRelayError(ctx, errCh, err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case frame, ok := <-frames:
			if !ok {
				// Mostly the simulator is gone. The event that says why arrives at about the same time.
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
					reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("runtime video stream ended unexpectedly"))
				}
				return
			}
			client.send(&pb.Event{Payload: &pb.Event_Jpeg{Jpeg: frame.JPEG}})
		}
	}
}

func relaySimRuntimeEvents(ctx context.Context, manager simruntime.Manager, sessionID string, errCh chan<- error) {
	events, err := manager.SubscribeEvents(ctx, sessionID)
	if err != nil {
		reportSimRuntimeRelayError(ctx, errCh, err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("runtime event stream ended unexpectedly"))
				return
			}
			if event.Error != nil {
				reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("runtime event error: %s", event.Error.Message))
				return
			}
			if event.Stopped != nil {
				msg := event.Stopped.Message
				if msg == "" {
					msg = event.Stopped.Reason
				}
				reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("runtime stopped: %s", msg))
				return
			}
		}
	}
}

func reportSimRuntimeRelayError(ctx context.Context, errCh chan<- error, err error) {
	select {
	case errCh <- err:
	case <-ctx.Done():
	}
}
