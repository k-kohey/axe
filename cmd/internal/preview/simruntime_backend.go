package preview

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/simruntime"
)

type simRuntimeAppRunner struct {
	manager   simruntime.Manager
	sessionID string
}

func newSimRuntimeAppRunner(manager simruntime.Manager, sessionID string) *simRuntimeAppRunner {
	return &simRuntimeAppRunner{manager: manager, sessionID: sessionID}
}

func (r *simRuntimeAppRunner) Terminate(ctx context.Context, _ string, bundleID, _ string) error {
	return r.manager.TerminateApp(ctx, r.sessionID, bundleID)
}

func (r *simRuntimeAppRunner) Install(ctx context.Context, _ string, appPath, _ string) error {
	return r.manager.InstallApp(ctx, r.sessionID, appPath)
}

func (r *simRuntimeAppRunner) Launch(ctx context.Context, _ string, bundleID, _ string, env map[string]string, args []string) (int, error) {
	return r.manager.LaunchApp(ctx, r.sessionID, bundleID, env, args)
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

func (h *simRuntimeInputHandler) HandleTap(ctx context.Context, x, y float64) {
	if h == nil {
		return
	}
	h.sendRuntimeInput(ctx, simruntime.InputEvent{TouchDown: &simruntime.Point{X: x, Y: y}})
	h.sendRuntimeInput(ctx, simruntime.InputEvent{TouchUp: &simruntime.Point{X: x, Y: y}})
}

func (h *simRuntimeInputHandler) HandleSwipe(ctx context.Context, startX, startY, endX, endY, _ float64) {
	if h == nil {
		return
	}
	h.sendRuntimeInput(ctx, simruntime.InputEvent{TouchDown: &simruntime.Point{X: startX, Y: startY}})
	h.sendRuntimeInput(ctx, simruntime.InputEvent{TouchMove: &simruntime.Point{X: endX, Y: endY}})
	h.sendRuntimeInput(ctx, simruntime.InputEvent{TouchUp: &simruntime.Point{X: endX, Y: endY}})
}

func (h *simRuntimeInputHandler) sendRuntimeInput(ctx context.Context, input simruntime.InputEvent) {
	if err := h.manager.SendInput(ctx, h.sessionID, input); err != nil {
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
	sendStatus := func(phase string) {
		if err := sm.ew.Send(&pb.Event{StreamId: s.id, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase}}}); err != nil {
			slog.Warn("Failed to send StreamStatus", "streamId", s.id, "phase", phase, "err", err)
		}
	}

	// Fail before the slow boot and build if there is nothing to preview.
	if _, err := analysis.FindPreview(s.file, initialSelector); err != nil {
		s.sendStopped(sm.ew, "build_error", err.Error(), "")
		return
	}

	sendStatus("booting")
	info, err := sm.runtime.CreateSession(ctx, simruntime.CreateSessionRequest{
		DeviceType: s.deviceType,
		Runtime:    s.runtime,
	})
	if err != nil {
		s.sendStopped(sm.ew, "resource_error", fmt.Sprintf("creating simruntime session: %v", err), "")
		return
	}
	s.runtimeSessionID = info.ID
	s.deviceUDID = info.DeviceUDID
	s.appRunner = newSimRuntimeAppRunner(sm.runtime, info.ID)
	s.hid = newSimRuntimeInputHandler(sm.runtime, info.ID)

	dirs, err := newPreviewDirs(sm.pc.PrimaryPath(), info.DeviceUDID)
	if err != nil {
		s.sendStopped(sm.ew, "resource_error", err.Error(), "")
		return
	}
	s.dirs = dirs

	code := readBaseline([]string{s.file})
	prepared, err := sm.preparer.Prepare(ctx)
	if err != nil {
		s.sendStopped(sm.ew, "build_error", "Build failed", err.Error())
		return
	}
	bs := prepared.Settings.Clone()
	if prepared.Built {
		sendStatus("building")
	} else {
		sendStatus("reusing_build")
	}

	thunk, err := compileLaunchThunk(ctx, sm.launchThunkConfig(s, bs, code, prepared.Built, sendStatus))
	if err != nil {
		s.sendStopped(sm.ew, "build_error", err.Error(), "")
		return
	}

	sendStatus("installing")
	terminateApp(ctx, bs, info.DeviceUDID, sm.deviceSetPath, s.appRunner)
	if _, err := installApp(ctx, bs, s.dirs, info.DeviceUDID, sm.deviceSetPath, s.appRunner, sm.copier); err != nil {
		s.sendStopped(sm.ew, "install_error", err.Error(), "")
		return
	}

	if sm.networkRules != nil {
		// The file may have changed since serve started. If it has a mistake at this moment,
		// the stream starts with the rules from the start of serve, which can be older than
		// the ones that other streams kept. Fixing the mistake updates all streams.
		s.networkRules = sm.networkRules.Latest()
	}
	values := sm.storedValues
	if values != nil {
		// As for the rules, a mistake must not keep the preview from being shown.
		if values, err = values.Latest(); err != nil {
			slog.Warn("Using the stored values from the start of serve", "err", err)
		}
	}
	s.injection, err = prepareInjection(ctx, s.dirs, bs.DeploymentTarget, hooks{rules: s.networkRules, values: values, live: true}, sm.toolchain)
	if err != nil {
		s.sendStopped(sm.ew, "build_error", err.Error(), "")
		return
	}

	sendStatus(resultPhase(thunk.appStale))
	launched, previewErr := showPreview(ctx, bs, s.injection, thunk.dylibPath, s.dirs.Socket, info.DeviceUDID, sm.deviceSetPath, s.appRunner)
	s.injection = s.injection.withoutValues() // a relaunch keeps what the user or the app has stored since
	if !launched {
		s.sendStopped(sm.ew, "runtime_error", previewErr.Error(), "")
		return
	}
	reportPreviewFailure(ctx, previewErr)

	s.ws = newWatchState(thunk, previewErr, initialSelector, sm.indexCache, sm.builds, sm.maxThunkFiles, sm.preThunkDepth)
	if err := sm.ew.Send(&pb.Event{
		StreamId: s.id,
		Payload:  &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: int32(s.ws.previewCount)}},
	}); err != nil {
		slog.Warn("Failed to send StreamStarted", "streamId", s.id, "err", err)
	}

	idbErrCh := make(chan error, 1)
	go relaySimRuntimeVideo(ctx, sm.runtime, info.ID, sm.ew, s.id, info.DeviceUDID, s.file, idbErrCh)
	go relaySimRuntimeEvents(ctx, sm.runtime, info.ID, idbErrCh)

	if sm.watcher != nil {
		sm.watcher.AddListener(s.id, s.fileChangeCh)
	}

	if err := runStreamLoop(ctx, s, sm, bs, idbErrCh); err != nil {
		slog.Info("Stream loop exited", "streamId", s.id, "err", err)
	}
}

// initialSelector is the preview a stream starts with.
const initialSelector = "0"

func (sm *StreamManager) launchThunkConfig(s *stream, bs *build.Settings, code *baseline, justBuilt bool, onStatus func(string)) launchThunkConfig {
	return launchThunkConfig{
		sourceFile:    s.file,
		selector:      initialSelector,
		pc:            sm.pc,
		bs:            bs,
		dirs:          s.dirs,
		indexCache:    sm.indexCache,
		builds:        sm.builds,
		preThunkDepth: sm.preThunkDepth,
		strict:        sm.strict,
		build:         sm.build,
		toolchain:     sm.toolchain,
		code:          code,
		justBuilt:     justBuilt,
		onStatus:      onStatus,
	}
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
			if ew == nil {
				continue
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
