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

	if got := send(t, s.url, "GET", "/v1/health", "").StatusCode; got != http.StatusOK {
		t.Errorf("HTTP status = %d", got)
	}
	if resp, err := s.client.Health(t.Context(), &simulatorv1.HealthRequest{}); err != nil || resp.GetVersion() != "test-version" {
		t.Errorf("gRPC response = %v, %v", resp, err)
	}

	s.stop()
	receive(t, manager.shutdown)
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
