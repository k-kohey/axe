package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"os"

	"github.com/k-kohey/axe/internal/procgroup"
	"github.com/k-kohey/axe/internal/simdevice"
	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/simulatorserver"
)

var version = "dev"

func main() {
	var (
		httpAddr      = flag.String("http", "127.0.0.1:3977", "HTTP listen address")
		grpcAddr      = flag.String("grpc", "127.0.0.1:3978", "gRPC listen address")
		deviceSetPath = flag.String("device-set", "", "CoreSimulator device set path")
		verbose       = flag.Bool("verbose", false, "verbose logging")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	if err := simdevice.Prepare(ctx); err != nil {
		slog.Error("cannot use simulators", "err", err)
		os.Exit(1)
	}
	opts := []simruntime.Option{}
	if *deviceSetPath != "" {
		opts = append(opts, simruntime.WithDeviceSetPath(*deviceSetPath))
	}
	runtime, err := simruntime.New(ctx, opts...)
	if err != nil {
		slog.Error("failed to initialize runtime", "err", err)
		os.Exit(1)
	}

	httpListener := listen("HTTP", *httpAddr)
	grpcListener := listen("gRPC", *grpcAddr)
	if err := simulatorserver.Serve(ctx, httpListener, grpcListener, runtime, version); err != nil {
		slog.Error("simulator-server failed", "err", err)
		os.Exit(1)
	}
}

func listen(protocol, addr string) net.Listener {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("failed to listen", "protocol", protocol, "addr", addr, "err", err)
		os.Exit(1)
	}
	slog.Info("simulator-server listening", "protocol", protocol, "addr", listener.Addr())
	return listener
}
