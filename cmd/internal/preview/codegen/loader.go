package codegen

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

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
//     Instead of a path it also takes "PING" and the commands of ShowLaunchFrame,
//     HideLaunchFrame and InsertText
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

// PreviewError reports that the thunk was loaded into the app but its #Preview cannot
// be shown. Unlike a failed load, relaunching the app would not help.
type PreviewError struct {
	Message string
}

func (e *PreviewError) Error() string {
	return "cannot show the preview: " + e.Message
}

const (
	// launchTimeout ends the wait for an app that keeps running without showing the preview,
	// for example because it never creates a window. It is no estimate of how long a launch
	// takes: a slow app must not reach it, and one that exits is noticed at once.
	launchTimeout = 60 * time.Second

	// launchPollInterval is how soon axe notices that the launched app is ready or gone.
	launchPollInterval = 50 * time.Millisecond

	// reloadTimeout is shorter, because the app is up already. A preview that blocks the main
	// thread keeps watch and serve from handling the edit that fixes it for this long.
	reloadTimeout = 15 * time.Second
)

// ShowAtLaunch has the app that was just launched as process pid show the preview of the
// dylib, as soon as its loader listens. The explicit request makes the first mount
// deterministic, and its answer is the only way to learn that the preview cannot be shown.
// It returns an error at once if the app exits. A pid of 0 stands for an unknown process,
// whose exit goes unnoticed. The errors are those of SendReloadCommand.
func ShowAtLaunch(ctx context.Context, socketPath, dylibPath string, pid int) error {
	running := func() bool { return pid == 0 || processExists(pid) }
	conn, err := dialLaunchedApp(ctx, socketPath, running, launchTimeout)
	if err != nil {
		return err
	}
	return showPreview(ctx, conn, dylibPath, launchTimeout)
}

// dialLaunchedApp connects to the loader of an app that may still be starting.
func dialLaunchedApp(ctx context.Context, socketPath string, running func() bool, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for {
		// Asked before dialing: a loader that answers after that still counts.
		wasRunning := running()
		conn, err := net.DialTimeout("unix", socketPath, time.Second)
		if err == nil {
			return conn, nil
		}
		if !wasRunning {
			return nil, errors.New("the app exited while it was launching")
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the app is running but did not load the preview within %v: %w", timeout, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the app to launch: %w", ctx.Err())
		case <-time.After(launchPollInterval):
		}
	}
}

func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// SendReloadCommand has the running app show the preview of the dylib. It returns a
// *PreviewError if the dylib was loaded but its #Preview cannot be shown.
func SendReloadCommand(ctx context.Context, socketPath, dylibPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// No retry: the loader listens for as long as the app runs.
	conn, err := net.DialTimeout("unix", socketPath, time.Second)
	if err != nil {
		return fmt.Errorf("connecting to loader socket: %w", err)
	}
	return showPreview(ctx, conn, dylibPath, reloadTimeout)
}

// showPreview sends the path of the dylib to the loader, reads its answer and closes conn.
func showPreview(ctx context.Context, conn net.Conn, dylibPath string, timeout time.Duration) error {
	defer func() { _ = conn.Close() }()

	resp, err := request(ctx, conn, dylibPath, timeout)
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

// pingTimeout only ends the wait for a process that hangs as a whole: the loader answers from
// its own thread, even while the main thread of the app is busy.
const pingTimeout = 30 * time.Second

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

// ErrNoFocus is what InsertText returns if no view takes text at the moment.
var ErrNoFocus = errors.New("no text field has the focus")

const (
	// insertTimeout is short, because the touches that follow the text have to wait for it.
	insertTimeout = 5 * time.Second
	// maxInsertBytes keeps the command, in Base64, below the size of the buffer in the loader.
	maxInsertBytes = 3000
)

// InsertText types text into the view that has the keyboard focus.
func InsertText(ctx context.Context, socketPath, text string) error {
	for text != "" {
		end := len(text)
		if end > maxInsertBytes {
			end = maxInsertBytes
			for !utf8.RuneStart(text[end]) {
				end--
			}
		}
		resp, err := ask(ctx, socketPath, "TYPE "+base64.StdEncoding.EncodeToString([]byte(text[:end])), insertTimeout)
		switch {
		case err != nil:
			return err
		case resp == "NO_FOCUS":
			return ErrNoFocus
		case resp != "OK":
			return fmt.Errorf("unexpected loader response to text: %s", resp)
		}
		text = text[end:]
	}
	return nil
}

// command sends a command other than a reload to the loader of a running app.
func command(ctx context.Context, socketPath, name string, timeout time.Duration) error {
	resp, err := ask(ctx, socketPath, name, timeout)
	if err != nil {
		return err
	}
	if resp != "OK" {
		return fmt.Errorf("unexpected loader response to %s: %s", name, resp)
	}
	return nil
}

// ask sends a line to the loader of a running app and returns what it answers.
func ask(ctx context.Context, socketPath, line string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("unix", socketPath, time.Second)
	if err != nil {
		return "", fmt.Errorf("connecting to loader socket: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return request(ctx, conn, line, timeout)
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
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return "", fmt.Errorf("the app is running but did not answer within %v", timeout)
	}
	if err != nil {
		return "", fmt.Errorf("talking to loader: %w", err)
	}
	return "", fmt.Errorf("no response from loader: the app may have crashed while showing the preview")
}
