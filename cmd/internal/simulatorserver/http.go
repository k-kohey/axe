package simulatorserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"

	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/webguard"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The same as the default of gRPC.
const maxRequestBytes = 4 << 20

// HTTPServer offers the service as JSON over HTTP. The methods of GRPCServer do the work, except
// for the streams, which look different over HTTP.
type HTTPServer struct {
	runtime simruntime.Manager
	service *GRPCServer
	mux     *http.ServeMux
}

func NewHTTPServer(runtime simruntime.Manager, version string) *HTTPServer {
	s := &HTTPServer{
		runtime: runtime,
		service: NewGRPCServer(runtime, version),
		mux:     http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *HTTPServer) Handler() http.Handler {
	return webguard.RejectWebsites(s.mux)
}

func (s *HTTPServer) routes() {
	s.mux.HandleFunc("/v1/health", s.handleHealth)
	s.mux.HandleFunc("/v1/devices", s.handleDevices)
	s.mux.HandleFunc("/v1/sessions", s.handleSessions)
	s.mux.HandleFunc("/v1/sessions/", s.handleSessionResource)
}

func (s *HTTPServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	resp, err := s.service.Health(r.Context(), &simulatorv1.HealthRequest{})
	respond(w, resp, err)
}

func (s *HTTPServer) handleDevices(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	resp, err := s.service.ListDevices(r.Context(), &simulatorv1.ListDevicesRequest{})
	respond(w, resp, err)
}

func (s *HTTPServer) handleSessions(w http.ResponseWriter, r *http.Request) {
	req := &simulatorv1.CreateSessionRequest{}
	if !readPost(w, r, req) {
		return
	}
	resp, err := s.service.CreateSession(r.Context(), req)
	respond(w, resp, err)
}

func (s *HTTPServer) handleSessionResource(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/sessions/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	sessionID := parts[0]
	if len(parts) == 1 {
		s.handleSession(w, r, sessionID)
		return
	}
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	switch parts[1] {
	case "input":
		s.handleInput(w, r, sessionID)
	case "install":
		s.handleInstall(w, r, sessionID)
	case "launch":
		s.handleLaunch(w, r, sessionID)
	case "terminate":
		s.handleTerminate(w, r, sessionID)
	case "events":
		s.handleEvents(w, r, sessionID)
	case "video":
		s.handleVideo(w, r, sessionID)
	default:
		http.NotFound(w, r)
	}
}

func (s *HTTPServer) handleSession(w http.ResponseWriter, r *http.Request, sessionID string) {
	switch r.Method {
	case http.MethodGet:
		session, err := s.service.GetSession(r.Context(), &simulatorv1.GetSessionRequest{SessionId: sessionID})
		respond(w, session, err)
	case http.MethodDelete:
		resp, err := s.service.StopSession(r.Context(), &simulatorv1.StopSessionRequest{SessionId: sessionID})
		respond(w, resp, err)
	default:
		methodNotAllowed(w)
	}
}

func (s *HTTPServer) handleInput(w http.ResponseWriter, r *http.Request, sessionID string) {
	req := &simulatorv1.SendInputRequest{}
	if !readPost(w, r, req) {
		return
	}
	req.SessionId = sessionID
	resp, err := s.service.SendInput(r.Context(), req)
	respond(w, resp, err)
}

func (s *HTTPServer) handleInstall(w http.ResponseWriter, r *http.Request, sessionID string) {
	req := &simulatorv1.InstallAppRequest{}
	if !readPost(w, r, req) {
		return
	}
	req.SessionId = sessionID
	resp, err := s.service.InstallApp(r.Context(), req)
	respond(w, resp, err)
}

func (s *HTTPServer) handleLaunch(w http.ResponseWriter, r *http.Request, sessionID string) {
	req := &simulatorv1.LaunchAppRequest{}
	if !readPost(w, r, req) {
		return
	}
	req.SessionId = sessionID
	resp, err := s.service.LaunchApp(r.Context(), req)
	respond(w, resp, err)
}

func (s *HTTPServer) handleTerminate(w http.ResponseWriter, r *http.Request, sessionID string) {
	req := &simulatorv1.TerminateAppRequest{}
	if !readPost(w, r, req) {
		return
	}
	req.SessionId = sessionID
	resp, err := s.service.TerminateApp(r.Context(), req)
	respond(w, resp, err)
}

func (s *HTTPServer) handleEvents(w http.ResponseWriter, r *http.Request, sessionID string) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	events, err := s.runtime.SubscribeEvents(r.Context(), sessionID)
	if err != nil {
		writeAPIError(w, apiError(err))
		return
	}
	stream := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	if err := stream.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			data, err := protojson.Marshal(eventToProto(event))
			if err != nil {
				slog.Debug("failed to marshal event", "err", err)
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			if err := stream.Flush(); err != nil {
				return
			}
		}
	}
}

func (s *HTTPServer) handleVideo(w http.ResponseWriter, r *http.Request, sessionID string) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	frames, err := s.runtime.WatchVideo(r.Context(), sessionID, 30)
	if err != nil {
		writeAPIError(w, apiError(err))
		return
	}
	stream := http.NewResponseController(w)
	mw := multipart.NewWriter(w)
	defer func() {
		if err := mw.Close(); err != nil {
			slog.Debug("failed to close multipart writer", "err", err)
		}
	}()
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+mw.Boundary())
	if err := stream.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case frame, ok := <-frames:
			if !ok {
				return
			}
			part, err := mw.CreatePart(textproto.MIMEHeader{
				"Content-Type": {"image/jpeg"},
			})
			if err != nil {
				return
			}
			if _, err := part.Write(frame.JPEG); err != nil {
				return
			}
			if err := stream.Flush(); err != nil {
				return
			}
		}
	}
}

func allow(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		methodNotAllowed(w)
		return false
	}
	return true
}

// readPost reads the message in the body of a POST request. It returns false if it has already
// answered with an error.
func readPost(w http.ResponseWriter, r *http.Request, msg proto.Message) bool {
	if !allow(w, r, http.MethodPost) {
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeError(w, http.StatusRequestEntityTooLarge, err)
		return false
	}
	if err == nil {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(data, msg)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

func respond(w http.ResponseWriter, msg proto.Message, err error) {
	if err != nil {
		writeAPIError(w, err)
		return
	}
	data, err := protojson.MarshalOptions{EmitDefaultValues: true}.Marshal(msg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	//nolint:gosec // data is produced by protojson marshaling, not user-provided HTML.
	if _, err := w.Write(data); err != nil {
		slog.Debug("failed to write response", "err", err)
	}
}

// writeAPIError answers with an error of GRPCServer.
func writeAPIError(w http.ResponseWriter, err error) {
	s := status.Convert(err)
	var code int
	switch s.Code() {
	case codes.InvalidArgument:
		code = http.StatusBadRequest
	case codes.NotFound:
		code = http.StatusNotFound
	default:
		code = http.StatusInternalServerError
	}
	writeError(w, code, errors.New(s.Message()))
}

func writeError(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func methodNotAllowed(w http.ResponseWriter) {
	writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("method not allowed"))
}
