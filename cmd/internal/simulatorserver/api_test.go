package simulatorserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/simruntime"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// operation is a request that can be made over gRPC and over HTTP, with the same effect.
type operation struct {
	name string

	// HTTP
	method, path, body string
	// gRPC
	call func(context.Context, simulatorv1.SimulatorServiceClient) (proto.Message, error)

	want     proto.Message
	wantCall any // what the manager has to do, nil if that is not recorded
}

func operations() []operation {
	session := &simulatorv1.Session{
		SessionId:    "session-1",
		DeviceUdid:   "UDID-1",
		DeviceType:   "device-type",
		Runtime:      "runtime",
		State:        simulatorv1.SessionState_SESSION_STATE_RUNNING,
		BundleId:     "com.example.App",
		ScreenWidth:  390,
		ScreenHeight: 844,
	}
	create := func(req *simulatorv1.CreateSessionRequest) func(context.Context, simulatorv1.SimulatorServiceClient) (proto.Message, error) {
		return func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
			return c.CreateSession(ctx, req)
		}
	}
	ops := []operation{
		{
			name: "devices", method: "GET", path: "/v1/devices",
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.ListDevices(ctx, &simulatorv1.ListDevicesRequest{})
			},
			want: &simulatorv1.ListDevicesResponse{DeviceTypes: []*simulatorv1.DeviceType{{
				Identifier: "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro",
				Name:       "iPhone 16 Pro",
				Runtimes: []*simulatorv1.Runtime{{
					Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-18-2",
					Name:       "iOS 18.2",
				}},
			}}},
		},
		{
			name: "create with app bundle", method: "POST", path: "/v1/sessions",
			body: `{"deviceType":"d","runtime":"r","appBundle":{"path":"/tmp/App.app","bundleId":"com.example.App"}}`,
			call: create(&simulatorv1.CreateSessionRequest{
				DeviceType: "d", Runtime: "r",
				LaunchTarget: &simulatorv1.CreateSessionRequest_AppBundle{
					AppBundle: &simulatorv1.AppBundle{Path: "/tmp/App.app", BundleId: "com.example.App"},
				},
			}),
			want: &simulatorv1.CreateSessionResponse{Session: session},
			wantCall: createCall{simruntime.CreateSessionRequest{
				DeviceType: "d", Runtime: "r",
				Target: simruntime.LaunchTarget{AppBundle: &simruntime.AppBundle{Path: "/tmp/App.app", BundleID: "com.example.App"}},
			}},
		},
		{
			name: "create with installed app", method: "POST", path: "/v1/sessions",
			body: `{"deviceType":"d","runtime":"r","installedApp":{"bundleId":"com.example.App"}}`,
			call: create(&simulatorv1.CreateSessionRequest{
				DeviceType: "d", Runtime: "r",
				LaunchTarget: &simulatorv1.CreateSessionRequest_InstalledApp{
					InstalledApp: &simulatorv1.InstalledApp{BundleId: "com.example.App"},
				},
			}),
			want: &simulatorv1.CreateSessionResponse{Session: session},
			wantCall: createCall{simruntime.CreateSessionRequest{
				DeviceType: "d", Runtime: "r",
				Target: simruntime.LaunchTarget{InstalledApp: &simruntime.InstalledApp{BundleID: "com.example.App"}},
			}},
		},
		{
			name: "create without app", method: "POST", path: "/v1/sessions",
			body:     `{"deviceType":"d","runtime":"r"}`,
			call:     create(&simulatorv1.CreateSessionRequest{DeviceType: "d", Runtime: "r"}),
			want:     &simulatorv1.CreateSessionResponse{Session: session},
			wantCall: createCall{simruntime.CreateSessionRequest{DeviceType: "d", Runtime: "r"}},
		},
		{
			name: "get", method: "GET", path: "/v1/sessions/session-1",
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.GetSession(ctx, &simulatorv1.GetSessionRequest{SessionId: "session-1"})
			},
			want:     session,
			wantCall: getCall{"session-1"},
		},
		{
			name: "stop", method: "DELETE", path: "/v1/sessions/session-1",
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.StopSession(ctx, &simulatorv1.StopSessionRequest{SessionId: "session-1"})
			},
			want:     &simulatorv1.StopSessionResponse{},
			wantCall: stopCall{"session-1"},
		},
		{
			name: "install", method: "POST", path: "/v1/sessions/session-1/install",
			body: `{"appPath":"/tmp/App.app"}`,
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.InstallApp(ctx, &simulatorv1.InstallAppRequest{SessionId: "session-1", AppPath: "/tmp/App.app"})
			},
			want:     &simulatorv1.InstallAppResponse{},
			wantCall: installCall{"session-1", "/tmp/App.app"},
		},
		{
			name: "launch", method: "POST", path: "/v1/sessions/session-1/launch",
			body: `{"bundleId":"com.example.App","env":{"SIMCTL_CHILD_FOO":"bar"},"args":["--flag","x"]}`,
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.LaunchApp(ctx, &simulatorv1.LaunchAppRequest{
					SessionId: "session-1", BundleId: "com.example.App",
					Env: map[string]string{"SIMCTL_CHILD_FOO": "bar"}, Args: []string{"--flag", "x"},
				})
			},
			want:     &simulatorv1.LaunchAppResponse{},
			wantCall: launchCall{"session-1", "com.example.App", map[string]string{"SIMCTL_CHILD_FOO": "bar"}, []string{"--flag", "x"}},
		},
		{
			name: "terminate", method: "POST", path: "/v1/sessions/session-1/terminate",
			body: `{"bundleId":"com.example.App"}`,
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.TerminateApp(ctx, &simulatorv1.TerminateAppRequest{SessionId: "session-1", BundleId: "com.example.App"})
			},
			want:     &simulatorv1.TerminateAppResponse{},
			wantCall: terminateCall{"session-1", "com.example.App"},
		},
	}
	for _, in := range []struct {
		name, body string
		event      *simulatorv1.InputEvent
		want       simruntime.InputEvent
	}{
		{
			"touch down", `{"touchDown":{"x":0.1,"y":0.2}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_TouchDown{TouchDown: &simulatorv1.TouchEvent{X: 0.1, Y: 0.2}}},
			simruntime.InputEvent{TouchDown: &simruntime.Point{X: 0.1, Y: 0.2}},
		},
		{
			"touch move", `{"touchMove":{"x":0.1,"y":0.2}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_TouchMove{TouchMove: &simulatorv1.TouchEvent{X: 0.1, Y: 0.2}}},
			simruntime.InputEvent{TouchMove: &simruntime.Point{X: 0.1, Y: 0.2}},
		},
		{
			"touch up", `{"touchUp":{"x":0.1,"y":0.2}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_TouchUp{TouchUp: &simulatorv1.TouchEvent{X: 0.1, Y: 0.2}}},
			simruntime.InputEvent{TouchUp: &simruntime.Point{X: 0.1, Y: 0.2}},
		},
		{
			"text", `{"text":{"value":"hello"}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_Text{Text: &simulatorv1.TextEvent{Value: "hello"}}},
			simruntime.InputEvent{Text: "hello"},
		},
		{
			"tap", `{"tap":{"x":0.1,"y":0.2}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_Tap{Tap: &simulatorv1.TapEvent{X: 0.1, Y: 0.2}}},
			simruntime.InputEvent{Tap: &simruntime.Point{X: 0.1, Y: 0.2}},
		},
		{
			"swipe", `{"swipe":{"startX":0.1,"startY":0.2,"endX":0.3,"endY":0.4,"durationSeconds":0.5}}`,
			&simulatorv1.InputEvent{Event: &simulatorv1.InputEvent_Swipe{Swipe: &simulatorv1.SwipeEvent{
				StartX: 0.1, StartY: 0.2, EndX: 0.3, EndY: 0.4, DurationSeconds: 0.5,
			}}},
			simruntime.InputEvent{Swipe: &simruntime.Swipe{StartX: 0.1, StartY: 0.2, EndX: 0.3, EndY: 0.4, DurationSeconds: 0.5}},
		},
	} {
		ops = append(ops, operation{
			name: "input " + in.name, method: "POST", path: "/v1/sessions/session-1/input",
			body: `{"input":` + in.body + `}`,
			call: func(ctx context.Context, c simulatorv1.SimulatorServiceClient) (proto.Message, error) {
				return c.SendInput(ctx, &simulatorv1.SendInputRequest{SessionId: "session-1", Input: in.event})
			},
			want:     &simulatorv1.SendInputResponse{},
			wantCall: inputCall{"session-1", in.want},
		})
	}
	return ops
}

func TestOperations(t *testing.T) {
	t.Parallel()
	for _, op := range operations() {
		check := func(t *testing.T, manager *fakeManager, got proto.Message) {
			t.Helper()
			if !proto.Equal(got, op.want) {
				t.Errorf("response = %v, want %v", got, op.want)
			}
			if op.wantCall != nil && !reflect.DeepEqual(manager.recorded(), []any{op.wantCall}) {
				t.Errorf("manager calls = %+v, want %+v", manager.recorded(), op.wantCall)
			}
		}
		t.Run("HTTP "+op.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			resp := send(t, serveHTTP(t, manager), op.method, op.path, op.body)
			if resp.status != http.StatusOK || resp.header.Get("Content-Type") != "application/json" {
				t.Fatalf("status = %d, content type = %q", resp.status, resp.header.Get("Content-Type"))
			}
			got := op.want.ProtoReflect().New().Interface()
			if err := protojson.Unmarshal(resp.body, got); err != nil {
				t.Fatal(err)
			}
			check(t, manager, got)
		})
		t.Run("gRPC "+op.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			got, err := op.call(t.Context(), dialGRPC(t, manager))
			if err != nil {
				t.Fatal(err)
			}
			check(t, manager, got)
		})
	}
}

func TestErrorsOfTheManagerReachTheClient(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		err      error
		wantHTTP int
		wantGRPC codes.Code
	}{
		{"failure", errors.New("simctl exploded"), http.StatusInternalServerError, codes.Unknown},
		{"missing session", fmt.Errorf("%w: session-1", simruntime.ErrSessionNotFound), http.StatusNotFound, codes.NotFound},
		{"incomplete request", fmt.Errorf("%w: hoge is required", simruntime.ErrInvalidArgument), http.StatusBadRequest, codes.InvalidArgument},
	} {
		for _, op := range operations() {
			t.Run(tt.name+"/"+op.name, func(t *testing.T) {
				t.Parallel()
				manager := newFakeManager()
				manager.err = tt.err

				resp := send(t, serveHTTP(t, manager), op.method, op.path, op.body)
				body := struct{ Error string }{}
				if err := json.Unmarshal(resp.body, &body); err != nil {
					t.Error(err)
				}
				if resp.status != tt.wantHTTP || body.Error != tt.err.Error() {
					t.Errorf("HTTP status = %d, error = %q", resp.status, body.Error)
				}
				_, err := op.call(t.Context(), dialGRPC(t, manager))
				if got := status.Convert(err); got.Code() != tt.wantGRPC || got.Message() != tt.err.Error() {
					t.Errorf("gRPC error = %v", err)
				}
			})
		}
	}
}

// The manager is a real one here, because it decides what a request needs. It does not get as far
// as to a simulator.
func TestIncompleteRequestsAreTheFaultOfTheClient(t *testing.T) {
	t.Parallel()
	manager, err := simruntime.New(t.Context(), simruntime.WithDeviceSetPath(t.TempDir()), simruntime.WithSkipOrphanCleanup(true))
	if err != nil {
		t.Fatal(err)
	}
	url, client := serveHTTP(t, manager), dialGRPC(t, manager)
	for body, want := range map[string]string{
		`{}`:                 "device type is required",
		`{"deviceType":"d"}`: "runtime is required",
		`{"deviceType":"d","runtime":"r","appBundle":{}}`:    "app bundle path is required",
		`{"deviceType":"d","runtime":"r","installedApp":{}}`: "bundle id of the installed app is required",
	} {
		if resp := send(t, url, "POST", "/v1/sessions", body); resp.status != http.StatusBadRequest || !strings.Contains(string(resp.body), want) {
			t.Errorf("HTTP %s: status = %d, body = %s", body, resp.status, resp.body)
		}
		req := &simulatorv1.CreateSessionRequest{}
		if err := protojson.Unmarshal([]byte(body), req); err != nil {
			t.Fatal(err)
		}
		if _, err := client.CreateSession(t.Context(), req); status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), want) {
			t.Errorf("gRPC %s: %v", body, err)
		}
	}
}

func TestGRPCRejectsInputWithoutAnEvent(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	for _, input := range []*simulatorv1.InputEvent{nil, {}} {
		_, err := dialGRPC(t, manager).SendInput(t.Context(), &simulatorv1.SendInputRequest{SessionId: "session-1", Input: input})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("input %v: %v", input, err)
		}
	}
	if calls := manager.recorded(); len(calls) > 0 {
		t.Errorf("the manager was asked for %+v", calls)
	}
}

// simctl runs on the Mac, and DEVELOPER_DIR decides which program that is.
func TestLaunchRejectsVariablesForSimctl(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	resp := send(t, serveHTTP(t, manager), "POST", "/v1/sessions/session-1/launch",
		`{"bundleId":"com.example.App","env":{"SIMCTL_CHILD_FOO":"bar","DEVELOPER_DIR":"/tmp/evil"}}`)
	if resp.status != http.StatusBadRequest {
		t.Errorf("HTTP status = %d", resp.status)
	}
	_, err := dialGRPC(t, manager).LaunchApp(t.Context(), &simulatorv1.LaunchAppRequest{
		SessionId: "session-1", BundleId: "com.example.App", Env: map[string]string{"DEVELOPER_DIR": "/tmp/evil"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("gRPC error = %v", err)
	}
	if calls := manager.recorded(); len(calls) > 0 {
		t.Errorf("the manager was asked for %+v", calls)
	}
}

func TestHealth(t *testing.T) {
	t.Parallel()
	want := &simulatorv1.HealthResponse{Status: "ok", Version: "test-version"}

	got := &simulatorv1.HealthResponse{}
	if err := protojson.Unmarshal(send(t, serveHTTP(t, newFakeManager()), "GET", "/v1/health", "").body, got); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, want) {
		t.Errorf("HTTP response = %v, want %v", got, want)
	}
	got, err := dialGRPC(t, newFakeManager()).Health(t.Context(), &simulatorv1.HealthRequest{})
	if err != nil || !proto.Equal(got, want) {
		t.Errorf("gRPC response = %v, %v, want %v", got, err, want)
	}
}

func TestSessionStates(t *testing.T) {
	t.Parallel()
	for state, want := range map[simruntime.SessionState]simulatorv1.SessionState{
		simruntime.SessionStarting: simulatorv1.SessionState_SESSION_STATE_STARTING,
		simruntime.SessionRunning:  simulatorv1.SessionState_SESSION_STATE_RUNNING,
		simruntime.SessionStopped:  simulatorv1.SessionState_SESSION_STATE_STOPPED,
		simruntime.SessionFailed:   simulatorv1.SessionState_SESSION_STATE_FAILED,
		"something new":            simulatorv1.SessionState_SESSION_STATE_UNSPECIFIED,
	} {
		if got := sessionToProto(&simruntime.SessionInfo{State: state}).GetState(); got != want {
			t.Errorf("%s becomes %v, want %v", state, got, want)
		}
	}
}

// serveHTTP returns the URL of an HTTP server.
func serveHTTP(t *testing.T, manager simruntime.Manager) string {
	t.Helper()
	server := httptest.NewServer(NewHTTPServer(manager, "test-version").Handler())
	t.Cleanup(server.Close)
	t.Cleanup(server.CloseClientConnections)
	return server.URL
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func send(t *testing.T, url, method, path, body string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return do(t, req)
}

func do(t *testing.T, req *http.Request) response {
	t.Helper()
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the URL is that of a test server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{resp.StatusCode, resp.Header, body}
}

func dialGRPC(t *testing.T, manager simruntime.Manager) simulatorv1.SimulatorServiceClient {
	t.Helper()
	listener := bufconn.Listen(1 << 16)
	server := grpc.NewServer()
	simulatorv1.RegisterSimulatorServiceServer(server, NewGRPCServer(manager, "test-version"))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:test",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return simulatorv1.NewSimulatorServiceClient(conn)
}
