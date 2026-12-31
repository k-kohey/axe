package codegen

import (
	"bufio"
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/k-kohey/axe/internal/simdylib"
)

// loaderSource is an Objective-C source that acts as a dylib loader injected
// into the simulator app via DYLD_INSERT_LIBRARIES.
//
// On load (__attribute__((constructor))):
//  1. Reads the Unix domain socket path from AXE_PREVIEW_SOCKET_PATH env var
//  2. Spawns a background pthread that listens on that socket
//  3. For each connection: reads a dylib path, dlopen()s it, calls
//     axe_preview_refresh via dlsym to replace rootViewController with preview content.
//     Instead of a path it also takes the launch frame commands (see ShowLaunchFrame)
//  4. Registers a UIApplicationDidBecomeActiveNotification observer (+fallback timer)
//     for initial preview refresh on app launch
//
//go:embed loader_source/loader.m
var loaderSource string

// CompileLoader builds the loader dylib into loaderDir, reusing a cached one when possible.
func CompileLoader(ctx context.Context, loaderDir, deploymentTarget string, tc ToolchainRunner) (string, error) {
	return simdylib.Build(ctx, simdylib.Source{
		Name:       "axe-preview-loader",
		Code:       loaderSource,
		Frameworks: []string{"Foundation", "UIKit"},
	}, loaderDir, deploymentTarget, tc)
}

var (
	waitForReadyBackoffs = []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		800 * time.Millisecond,
		1 * time.Second,
		1 * time.Second,
		1 * time.Second,
	}
	sendReloadBackoffs = []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
	}
)

// dialWithRetry connects to a Unix domain socket with exponential backoff.
// It respects context cancellation between retries.
func dialWithRetry(ctx context.Context, socketPath string, backoffs []time.Duration) (net.Conn, error) {
	var lastErr error
	for _, d := range backoffs {
		conn, err := net.DialTimeout("unix", socketPath, 1*time.Second)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		slog.Debug("Socket not ready, retrying", "backoff", d, "err", err)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("connecting to loader socket: %w (last dial error: %w)", ctx.Err(), lastErr)
		case <-time.After(d):
		}
	}
	return nil, fmt.Errorf("connecting to loader socket: %w", lastErr)
}

// WaitForReady connects to the loader socket to verify the app runtime is
// ready, then immediately disconnects. This is safe because the loader's
// read() returns 0 bytes on disconnect and simply continues accepting.
func WaitForReady(ctx context.Context, socketPath string) error {
	conn, err := dialWithRetry(ctx, socketPath, waitForReadyBackoffs)
	if err != nil {
		return fmt.Errorf("waiting for loader ready: %w", err)
	}
	_ = conn.Close()
	return nil
}

// SendReloadCommand connects to the loader's Unix domain socket and sends
// a dylib path for hot-reload. It retries with exponential backoff if the
// socket is not yet ready.
func SendReloadCommand(ctx context.Context, socketPath, dylibPath string) error {
	return sendCommand(ctx, socketPath, dylibPath)
}

// ShowLaunchFrame draws a frame along the edges of the preview window, above its
// content. It fails while the app has no window. Calling it again moves the frame back
// to the top, e.g. after a reload has replaced the content.
func ShowLaunchFrame(ctx context.Context, socketPath string) error {
	return sendCommand(ctx, socketPath, "axe:show-launch-frame")
}

// HideLaunchFrame removes the frame drawn by ShowLaunchFrame.
func HideLaunchFrame(ctx context.Context, socketPath string) error {
	return sendCommand(ctx, socketPath, "axe:hide-launch-frame")
}

// sendCommand sends one line to the loader and waits for its answer.
func sendCommand(ctx context.Context, socketPath, command string) error {
	conn, err := dialWithRetry(ctx, socketPath, sendReloadBackoffs)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := fmt.Fprintf(conn, "%s\n", command); err != nil {
		return fmt.Errorf("sending loader command: %w", err)
	}

	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("reading response: %w", err)
		}
		return fmt.Errorf("no response from loader")
	}

	resp := scanner.Text()
	if after, ok := strings.CutPrefix(resp, "ERR:"); ok {
		return fmt.Errorf("loader error: %s", after)
	}
	if resp != "OK" {
		return fmt.Errorf("unexpected loader response: %s", resp)
	}

	return nil
}
