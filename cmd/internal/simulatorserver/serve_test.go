package simulatorserver

import (
	"context"
	"net"
	"net/http"
	"testing"

	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestServeUntilTheContextEnds(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	s := startServing(t, manager)

	if got := send(t, s.url, "GET", "/v1/health", "").status; got != http.StatusOK {
		t.Errorf("HTTP status = %d", got)
	}
	if resp, err := s.client.Health(t.Context(), &simulatorv1.HealthRequest{}); err != nil || resp.GetVersion() != "test-version" {
		t.Errorf("gRPC response = %v, %v", resp, err)
	}

	s.stop()
	_ = receive(t, manager.shutdown)
	if err := receive(t, s.done); err != nil {
		t.Errorf("Serve = %v", err)
	}
	for name, listener := range map[string]net.Listener{"HTTP": s.http, "gRPC": s.grpc} {
		if conn, err := net.Dial("tcp", listener.Addr().String()); err == nil {
			_ = conn.Close()
			t.Errorf("the %s server still accepts connections", name)
		}
	}
}

type serving struct {
	http, grpc net.Listener
	url        string
	client     simulatorv1.SimulatorServiceClient
	stop       context.CancelFunc
	done       chan error // what Serve returns
}

func startServing(t *testing.T, manager *fakeManager) serving {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s := serving{http: listen(t), grpc: listen(t), stop: stop, done: make(chan error, 1)}
	go func() { s.done <- Serve(ctx, s.http, s.grpc, manager, "test-version") }()
	s.url = "http://" + s.http.Addr().String()
	conn, err := grpc.NewClient(s.grpc.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s.client = simulatorv1.NewSimulatorServiceClient(conn)
	return s
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestShutdownEndsOpenRequests(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		open func(context.Context, *testing.T, serving)
	}{
		{"HTTP stream", func(ctx context.Context, t *testing.T, s serving) {
			request(ctx, t, "GET", s.url+"/v1/sessions/session-1/events", "")
		}},
		{"gRPC stream", func(ctx context.Context, t *testing.T, s serving) {
			if _, err := s.client.WatchEvents(ctx, &simulatorv1.WatchEventsRequest{SessionId: "session-1"}); err != nil {
				t.Error(err)
			}
		}},
		{"HTTP session that is being created", func(ctx context.Context, t *testing.T, s serving) {
			request(ctx, t, "POST", s.url+"/v1/sessions", "{}")
		}},
		{"gRPC session that is being created", func(ctx context.Context, t *testing.T, s serving) {
			go func() { _, _ = s.client.CreateSession(ctx, &simulatorv1.CreateSessionRequest{}) }()
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			manager.block = true
			s := startServing(t, manager)
			tt.open(t.Context(), t, s)
			requestCtx := receive(t, manager.started)

			s.stop()
			shutdownErr := receive(t, manager.shutdown)
			if requestCtx.Err() == nil {
				t.Error("the runtime shuts down while it still works on a request")
			}
			if shutdownErr != nil {
				t.Errorf("no time is left to stop the simulators: %v", shutdownErr)
			}
			if err := receive(t, s.done); err != nil {
				t.Errorf("Serve = %v", err)
			}
		})
	}
}

func TestServeFailsWithOneOfItsServers(t *testing.T) {
	t.Parallel()
	for name, listenerOf := range map[string]func(serving) net.Listener{
		"HTTP": func(s serving) net.Listener { return s.http },
		"gRPC": func(s serving) net.Listener { return s.grpc },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			s := startServing(t, manager)
			_ = send(t, s.url, "GET", "/v1/health", "")
			if _, err := s.client.Health(t.Context(), &simulatorv1.HealthRequest{}); err != nil {
				t.Fatal(err)
			}
			_ = listenerOf(s).Close()
			_ = receive(t, manager.shutdown)
			if err := receive(t, s.done); err == nil {
				t.Error("Serve reports no error")
			}
		})
	}
}
