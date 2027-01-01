package simulatorserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/simruntime"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc"
)

// Serve offers the runtime over HTTP and gRPC until ctx ends or one of the servers fails, and then
// shuts the runtime down.
func Serve(ctx context.Context, httpListener, grpcListener net.Listener, runtime simruntime.Manager, version string) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	grpcServer := grpc.NewServer()
	simulatorv1.RegisterSimulatorServiceServer(grpcServer, NewGRPCServer(runtime, version))
	httpServer := &http.Server{
		Handler:           NewHTTPServer(runtime, version).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		if err := grpcServer.Serve(grpcListener); err != nil {
			slog.Error("gRPC server stopped", "err", err)
			stop()
		}
	})
	wg.Go(func() {
		if err := httpServer.Serve(httpListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP server stopped", "err", err)
			stop()
		}
	})

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	grpcServer.GracefulStop()
	runtime.Shutdown(shutdownCtx)
	wg.Wait()
	return nil
}
