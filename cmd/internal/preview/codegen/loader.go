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
//     axe_preview_refresh via dlsym to replace rootViewController with preview content,
//     and answers "ERR:<why the dylib did not load>" or what axe_preview_refresh returned:
//     "OK", "OK:<warning>" or "PREVIEW_ERR:<why the preview cannot be shown>".
//     Instead of a path it also takes "PING" and the commands of ShowLaunchFrame and
//     HideLaunchFrame
//  4. Shows the preview injected at launch once the app has set up its UI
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

// PreviewError reports that the thunk was loaded into the app but its #Preview cannot
// be shown. Unlike a failed load, relaunching the app would not help.
type PreviewError struct {
	Message string
}

func (e *PreviewError) Error() string {
	return "cannot show the preview: " + e.Message
}

// reloadTimeout covers an app that keeps its main thread busy while it launches.
const reloadTimeout = 15 * time.Second

// SendReloadCommand connects to the loader's Unix domain socket and sends
// a dylib path for hot-reload. It retries with exponential backoff if the
// socket is not yet ready. It returns a *PreviewError if the dylib was loaded
// but its #Preview cannot be shown.
func SendReloadCommand(ctx context.Context, socketPath, dylibPath string) error {
	conn, err := dialWithRetry(ctx, socketPath, sendReloadBackoffs)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := request(ctx, conn, dylibPath, reloadTimeout)
	if err != nil {
		return err
	}
	if after, ok := strings.CutPrefix(resp, "PREVIEW_ERR:"); ok {
		return &PreviewError{Message: after}
	}
	if after, ok := strings.CutPrefix(resp, "ERR:"); ok {
		return fmt.Errorf("loader error: %s", after)
	}
	if after, ok := strings.CutPrefix(resp, "OK:"); ok {
		slog.Warn(after)
		return nil
	}
	if resp != "OK" {
		return fmt.Errorf("unexpected loader response: %s", resp)
	}

	return nil
}

// pingTimeout is generous: the loader answers from its own thread, even while the main
// thread of the app is busy.
const pingTimeout = 5 * time.Second

// Ping returns an error if the app is gone. A preview may crash after it was shown, for
// example in onAppear or in a task.
func Ping(ctx context.Context, socketPath string) error {
	return command(ctx, socketPath, "PING", pingTimeout)
}

// ShowLaunchFrame draws a frame along the edges of the window with the preview, above its
// content. Calling it again moves the frame back to the top.
func ShowLaunchFrame(ctx context.Context, socketPath string) error {
	return command(ctx, socketPath, "SHOW_LAUNCH_FRAME", reloadTimeout)
}

// HideLaunchFrame removes the frame drawn by ShowLaunchFrame.
func HideLaunchFrame(ctx context.Context, socketPath string) error {
	return command(ctx, socketPath, "HIDE_LAUNCH_FRAME", reloadTimeout)
}

// command sends a command other than a reload to the loader of a running app.
func command(ctx context.Context, socketPath, name string, timeout time.Duration) error {
	conn, err := net.DialTimeout("unix", socketPath, time.Second)
	if err != nil {
		return fmt.Errorf("connecting to loader socket: %w", err)
	}
	defer func() { _ = conn.Close() }()
	resp, err := request(ctx, conn, name, timeout)
	if err != nil {
		return err
	}
	if resp != "OK" {
		return fmt.Errorf("unexpected loader response to %s: %s", name, resp)
	}
	return nil
}

// request sends a line to the loader and returns the line it answers.
func request(ctx context.Context, conn net.Conn, line string, timeout time.Duration) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	_, err := fmt.Fprintf(conn, "%s\n", line)
	if err == nil {
		scanner := bufio.NewScanner(conn)
		if scanner.Scan() {
			return scanner.Text(), nil
		}
		err = scanner.Err()
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("talking to loader: %w", err)
	}
	return "", fmt.Errorf("no response from loader: the app may have crashed while showing the preview")
}
