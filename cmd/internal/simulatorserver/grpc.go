package simulatorserver

import (
	"context"
	"errors"
	"strings"

	"github.com/k-kohey/axe/internal/simruntime"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type GRPCServer struct {
	simulatorv1.UnimplementedSimulatorServiceServer
	runtime simruntime.Manager
	version string
}

func NewGRPCServer(runtime simruntime.Manager, version string) *GRPCServer {
	return &GRPCServer{runtime: runtime, version: version}
}

func (s *GRPCServer) Health(context.Context, *simulatorv1.HealthRequest) (*simulatorv1.HealthResponse, error) {
	return &simulatorv1.HealthResponse{Status: "ok", Version: s.version}, nil
}

func (s *GRPCServer) ListDevices(ctx context.Context, _ *simulatorv1.ListDevicesRequest) (*simulatorv1.ListDevicesResponse, error) {
	devices, err := s.runtime.ListDevices(ctx)
	if err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.ListDevicesResponse{DeviceTypes: deviceTypesToProto(devices)}, nil
}

func (s *GRPCServer) CreateSession(ctx context.Context, req *simulatorv1.CreateSessionRequest) (*simulatorv1.CreateSessionResponse, error) {
	session, err := s.runtime.CreateSession(ctx, createSessionFromProto(req))
	if err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.CreateSessionResponse{Session: sessionToProto(session)}, nil
}

func (s *GRPCServer) GetSession(_ context.Context, req *simulatorv1.GetSessionRequest) (*simulatorv1.Session, error) {
	session, err := s.runtime.GetSession(req.GetSessionId())
	if err != nil {
		return nil, apiError(err)
	}
	return sessionToProto(session), nil
}

func (s *GRPCServer) StopSession(ctx context.Context, req *simulatorv1.StopSessionRequest) (*simulatorv1.StopSessionResponse, error) {
	if err := s.runtime.StopSession(ctx, req.GetSessionId()); err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.StopSessionResponse{}, nil
}

func (s *GRPCServer) InstallApp(ctx context.Context, req *simulatorv1.InstallAppRequest) (*simulatorv1.InstallAppResponse, error) {
	if err := s.runtime.InstallApp(ctx, req.GetSessionId(), req.GetAppPath()); err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.InstallAppResponse{}, nil
}

func (s *GRPCServer) LaunchApp(ctx context.Context, req *simulatorv1.LaunchAppRequest) (*simulatorv1.LaunchAppResponse, error) {
	for name := range req.GetEnv() {
		// Others would not reach the app, but simctl. With DEVELOPER_DIR a client could run any program.
		if !strings.HasPrefix(name, "SIMCTL_CHILD_") {
			return nil, status.Errorf(codes.InvalidArgument, "environment variable %q has to start with SIMCTL_CHILD_, which the app does not see", name)
		}
	}
	if _, err := s.runtime.LaunchApp(ctx, req.GetSessionId(), req.GetBundleId(), req.GetEnv(), req.GetArgs()); err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.LaunchAppResponse{}, nil
}

func (s *GRPCServer) TerminateApp(ctx context.Context, req *simulatorv1.TerminateAppRequest) (*simulatorv1.TerminateAppResponse, error) {
	if err := s.runtime.TerminateApp(ctx, req.GetSessionId(), req.GetBundleId()); err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.TerminateAppResponse{}, nil
}

func (s *GRPCServer) SendInput(ctx context.Context, req *simulatorv1.SendInputRequest) (*simulatorv1.SendInputResponse, error) {
	if req.GetInput().GetEvent() == nil {
		return nil, status.Error(codes.InvalidArgument, "input needs one of: touch_down, touch_move, touch_up, text, tap, swipe")
	}
	if err := s.runtime.SendInput(ctx, req.GetSessionId(), inputFromProto(req.GetInput())); err != nil {
		return nil, apiError(err)
	}
	return &simulatorv1.SendInputResponse{}, nil
}

func (s *GRPCServer) WatchEvents(req *simulatorv1.WatchEventsRequest, stream simulatorv1.SimulatorService_WatchEventsServer) error {
	events, err := s.runtime.SubscribeEvents(stream.Context(), req.GetSessionId())
	if err != nil {
		return apiError(err)
	}
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case event, ok := <-events:
			if !ok {
				return nil
			}
			if err := stream.Send(eventToProto(event)); err != nil {
				return err
			}
		}
	}
}

func (s *GRPCServer) WatchVideo(req *simulatorv1.WatchVideoRequest, stream simulatorv1.SimulatorService_WatchVideoServer) error {
	frames, err := s.runtime.WatchVideo(stream.Context(), req.GetSessionId(), int(req.GetFps()))
	if err != nil {
		return apiError(err)
	}
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case frame, ok := <-frames:
			if !ok {
				return nil
			}
			if err := stream.Send(videoFrameToProto(frame)); err != nil {
				return err
			}
		}
	}
}

// apiError gives the errors that clients can react to a status code.
func apiError(err error) error {
	switch {
	case errors.Is(err, simruntime.ErrSessionNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, simruntime.ErrInvalidArgument):
		return status.Error(codes.InvalidArgument, err.Error())
	default:
		return err
	}
}
