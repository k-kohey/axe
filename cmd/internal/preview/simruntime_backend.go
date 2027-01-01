package preview

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/simruntime"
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
}

func newSimRuntimeInputHandler(manager simruntime.Manager, sessionID string) *simRuntimeInputHandler {
	return &simRuntimeInputHandler{manager: manager, sessionID: sessionID}
}

func (h *simRuntimeInputHandler) HandleInput(ctx context.Context, input *pb.Input) {
	if h == nil || input == nil {
		return
	}
	if err := h.manager.SendInput(ctx, h.sessionID, inputToRuntimeEvent(input)); err != nil {
		slog.Warn("simruntime input failed", "sessionId", h.sessionID, "err", err)
	}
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
	case input.GetText() != nil:
		return simruntime.InputEvent{Text: input.GetText().GetValue()}
	default:
		return simruntime.InputEvent{}
	}
}

func (sm *StreamManager) simruntimeStreamLauncher(ctx context.Context, s *stream) {
	// Fail before the slow boot and build if there is nothing to preview.
	if _, err := analysis.FindPreview(s.file, initialSelector); err != nil {
		s.sendFailed(ctx, "build_error", err.Error(), "")
		return
	}

	s.sendStatus("booting")
	info, err := sm.runtime.CreateSession(ctx, simruntime.CreateSessionRequest{
		DeviceType: s.deviceType,
		Runtime:    s.runtime,
	})
	if err != nil {
		s.sendFailed(ctx, "resource_error", fmt.Sprintf("creating simruntime session: %v", err), "")
		return
	}
	s.runtimeSessionID = info.ID
	s.appRunner = newSimRuntimeAppRunner(sm.runtime, info.ID)
	s.hid = newSimRuntimeInputHandler(sm.runtime, info.ID)

	dirs, err := newPreviewDirs(sm.opts.PC.PrimaryPath(), info.DeviceUDID)
	if err != nil {
		s.sendFailed(ctx, "resource_error", err.Error(), "")
		return
	}
	s.dirs = dirs

	sm.builds.expect(s.file)
	building := false
	prepared, err := sm.preparer.Prepare(ctx, func() {
		building = true
		s.sendStatus("building")
	})
	if err != nil {
		s.sendFailed(ctx, "build_error", "Build failed", err.Error())
		return
	}
	bs := prepared.Settings.Clone()
	if !building {
		s.sendStatus("reusing_build")
	}

	cfg := sm.launchConfig(s, info.DeviceUDID, bs, prepared.Built)
	thunk, err := compileLaunchThunk(ctx, cfg)
	if err != nil {
		s.sendFailed(ctx, "build_error", err.Error(), "")
		return
	}
	p, err := startPreview(ctx, cfg, thunk, s.appRunner)
	if err != nil {
		var failed *startError
		errors.As(err, &failed) // startPreview returns no other errors
		s.sendFailed(ctx, failed.reason, err.Error(), "")
		return
	}

	if err := s.ew.Send(&pb.Event{
		StreamId: s.streamID,
		Payload:  &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: int32(p.ws.previewCount)}},
	}); err != nil {
		slog.Warn("Failed to send StreamStarted", "streamId", s.streamID, "err", err)
	}

	runtimeErrCh := make(chan error, 1)
	go relaySimRuntimeVideo(ctx, sm.runtime, info.ID, s.ew, s.streamID, info.DeviceUDID, s.file, runtimeErrCh)
	go relaySimRuntimeEvents(ctx, sm.runtime, info.ID, runtimeErrCh)

	sm.watcher.AddListener(s.streamID, s.fileChangeCh)

	if err := runStreamLoop(ctx, s, p, runtimeErrCh); err != nil {
		slog.Info("Stream loop exited", "streamId", s.streamID, "err", err)
	}
}

// initialSelector is the preview a stream starts with.
const initialSelector = "0"

func (sm *StreamManager) launchConfig(s *stream, device string, bs *build.Settings, justBuilt bool) launchConfig {
	return launchConfig{
		opts:         sm.opts,
		runners:      sm.runners,
		sourceFile:   s.file,
		selector:     initialSelector,
		bs:           bs,
		dirs:         s.dirs,
		indexCache:   sm.indexCache,
		builds:       sm.builds,
		justBuilt:    justBuilt,
		device:       device,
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

func relaySimRuntimeVideo(ctx context.Context, manager simruntime.Manager, sessionID string, ew eventSender, streamID, device, file string, errCh chan<- error) {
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
				reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("runtime video stream ended unexpectedly"))
				return
			}
			encoded := base64.StdEncoding.EncodeToString(frame.JPEG)
			if err := ew.Send(&pb.Event{
				StreamId: streamID,
				Payload:  &pb.Event_Frame{Frame: &pb.Frame{Device: device, File: file, Data: encoded}},
			}); err != nil {
				reportSimRuntimeRelayError(ctx, errCh, fmt.Errorf("frame send: %w", err))
				return
			}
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

type eventSender interface {
	Send(*pb.Event) error
}
