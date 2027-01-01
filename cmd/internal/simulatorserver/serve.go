package simulatorserver

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/k-kohey/axe/internal/simruntime"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc"
)

const shutdownTimeout = 30 * time.Second

// Serve offers the runtime over HTTP and gRPC until ctx ends or one of the servers fails, and then
// shuts the runtime down. Open requests are canceled, since streams do not end by themselves.
func Serve(ctx context.Context, httpListener, grpcListener net.Listener, runtime simruntime.Manager, version string) error {
	// Waiting for the handlers lets a session that is being created clean up its simulator.
	grpcServer := grpc.NewServer(grpc.WaitForHandlers(true))
	simulatorv1.RegisterSimulatorServiceServer(grpcServer, NewGRPCServer(runtime, version))
	requestsCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	httpServer := &http.Server{
		Handler:           NewHTTPServer(runtime, version).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requestsCtx },
	}

	failed := make(chan error, 2)
	go func() { failed <- fmt.Errorf("gRPC server: %w", grpcServer.Serve(grpcListener)) }()
	go func() { failed <- fmt.Errorf("HTTP server: %w", httpServer.Serve(httpListener)) }()
	var err error
	select {
	case <-ctx.Done():
	case err = <-failed:
	}

	cancelRequests()
	shutdownHTTP(httpServer)
	grpcServer.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	runtime.Shutdown(shutdownCtx)
	return err
}

func shutdownHTTP(server *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		slog.Warn("HTTP requests are still running", "err", err)
		_ = server.Close()
	}
}
