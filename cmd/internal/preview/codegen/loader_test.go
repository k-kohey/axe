package codegen

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

// shortTempDir is for sockets: the path of one must be short, so t.TempDir() is not usable.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// startLoader listens like the loader in the app. It answers each line with the response of
// that name, and closes the connection without one, as happens when the app crashes.
func startLoader(t *testing.T, responses map[string]string) (socketPath string) {
	t.Helper()
	socketPath = filepath.Join(shortTempDir(t), "s.sock")
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			if response, ok := responses[strings.TrimSuffix(line, "\n")]; ok {
				_, _ = io.WriteString(conn, response+"\n")
			}
			_ = conn.Close()
		}
	}()
	return socketPath
}

const testDylib = "/thunks/thunk_0.dylib"

func TestShowPreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		responses      map[string]string
		wantErr        string // part of it
		isPreviewError bool
	}{
		{name: "shown", responses: map[string]string{testDylib: "OK"}},
		{name: "shown with a warning", responses: map[string]string{testDylib: "OK:no window"}},
		{name: "dylib not loaded", responses: map[string]string{testDylib: "ERR:symbol not found"}, wantErr: "symbol not found"},
		{name: "preview not shown", responses: map[string]string{testDylib: "PREVIEW_ERR:not available"}, wantErr: "not available", isPreviewError: true},
		{name: "another version of the loader", responses: map[string]string{testDylib: "WHAT"}, wantErr: "WHAT"},
		{name: "app crashes", wantErr: "may have crashed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			socketPath := startLoader(t, tt.responses)
			for name, err := range map[string]error{
				"SendReloadCommand": SendReloadCommand(t.Context(), socketPath, testDylib),
				"ShowAtLaunch":      ShowAtLaunch(t.Context(), socketPath, testDylib, os.Getpid()),
			} {
				if tt.wantErr == "" && err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("%s: error = %v, want one with %q", name, err, tt.wantErr)
				}
				var previewErr *PreviewError
				if got := errors.As(err, &previewErr); got != tt.isPreviewError {
					t.Errorf("%s: is a PreviewError = %v, want %v", name, got, tt.isPreviewError)
				}
			}
		})
	}
}

func TestLoaderCommands(t *testing.T) {
	t.Parallel()
	commands := []struct {
		line string
		send func(context.Context, string) error
	}{
		{"PING", Ping},
		{"SHOW_LAUNCH_FRAME", ShowLaunchFrame},
		{"HIDE_LAUNCH_FRAME", HideLaunchFrame},
	}
	for _, c := range commands {
		t.Run(c.line, func(t *testing.T) {
			t.Parallel()
			if err := c.send(t.Context(), startLoader(t, map[string]string{c.line: "OK"})); err != nil {
				t.Error(err)
			}
			if err := c.send(t.Context(), startLoader(t, map[string]string{c.line: "no window"})); err == nil || !strings.Contains(err.Error(), "no window") {
				t.Errorf("error = %v, want the answer of the loader", err)
			}
			if err := c.send(t.Context(), startLoader(t, nil)); err == nil {
				t.Error("an app that crashes passes for a running one")
			}
			if err := c.send(t.Context(), filepath.Join(shortTempDir(t), "s.sock")); err == nil {
				t.Error("a missing socket passes for a running app")
			}
		})
	}
}

func TestSendReloadCommand_NoApp(t *testing.T) {
	t.Parallel()
	if err := SendReloadCommand(t.Context(), filepath.Join(shortTempDir(t), "s.sock"), testDylib); err == nil {
		t.Error("expected an error without an app that listens")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	socketPath := startLoader(t, map[string]string{testDylib: "OK"})
	if err := SendReloadCommand(canceled, socketPath, testDylib); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

// A preview that blocks the main thread never answers.
func TestShowPreview_WithoutAnswer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		cancelAfter time.Duration
		want        time.Duration // until it gives up
		wantErr     string        // part of it
	}{
		{"timeout", time.Hour, reloadTimeout, "the app is running"},
		{"canceled", time.Second, time.Second, context.Canceled.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				conn, app := net.Pipe()
				received := make(chan string, 1)
				go func() {
					data, _ := io.ReadAll(app) // returns when axe closes the connection
					received <- string(data)
				}()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				time.AfterFunc(tt.cancelAfter, cancel)

				start := time.Now()
				err := showPreview(ctx, conn, testDylib, reloadTimeout)
				if waited := time.Since(start); waited != tt.want {
					t.Errorf("gave up after %v, want %v", waited, tt.want)
				}
				var previewErr *PreviewError
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || errors.As(err, &previewErr) {
					t.Errorf("error = %v, want %q and no PreviewError", err, tt.wantErr)
				}
				if got := <-received; got != testDylib+"\n" {
					t.Errorf("the app got %q, want the path of the dylib", got)
				}
			})
		})
	}
}

func TestDialLaunchedApp(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		running bool
		timeout time.Duration
		wantErr string
	}{
		{"crash at launch", t.Context(), false, time.Minute, "the app exited while it was launching"},
		{"app without the loader", t.Context(), true, time.Millisecond, "did not load the preview"},
		{"canceled", canceled, true, time.Minute, "context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			_, err := dialLaunchedApp(tt.ctx, filepath.Join(shortTempDir(t), "s.sock"), func() bool { return tt.running }, tt.timeout)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Errorf("returned after %v, want as soon as the outcome is known", elapsed)
			}
		})
	}
}

func TestShowAtLaunch_WaitsForTheApp(t *testing.T) {
	t.Parallel()
	for name, pid := range map[string]int{
		"own process":           os.Getpid(),
		"process of other user": 1,
		"unknown process":       0,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			running := startLoader(t, map[string]string{testDylib: "OK"})
			socketPath := filepath.Join(filepath.Dir(running), "late")
			timer := time.AfterFunc(launchPollInterval/2, func() {
				if err := os.Symlink(running, socketPath); err != nil {
					t.Error(err)
				}
			})
			defer timer.Stop()
			if err := ShowAtLaunch(t.Context(), socketPath, testDylib, pid); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestShowAtLaunch_NoticesThatTheProcessExited(t *testing.T) {
	t.Parallel()

	exited := exec.CommandContext(t.Context(), "true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	err := ShowAtLaunch(t.Context(), filepath.Join(shortTempDir(t), "s.sock"), testDylib, exited.Process.Pid)
	if err == nil || !strings.Contains(err.Error(), "exited while it was launching") {
		t.Errorf("error = %v, want that the app exited", err)
	}
}

func TestCompileLoader(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "loader")
	got, err := CompileLoader(t.Context(), dir, "17.0", &fakeToolchain{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "axe-preview-loader.dylib"); got != want {
		t.Errorf("dylib path = %q, want %q", got, want)
	}
}

func TestInsertText(t *testing.T) {
	t.Parallel()
	const text = "Café\n日本😀"
	line := "TYPE " + base64.StdEncoding.EncodeToString([]byte(text))
	if err := InsertText(t.Context(), startLoader(t, map[string]string{line: "OK"}), text); err != nil {
		t.Error(err)
	}
	if err := InsertText(t.Context(), startLoader(t, map[string]string{line: "NO_FOCUS"}), text); !errors.Is(err, ErrNoFocus) {
		t.Errorf("error = %v, want ErrNoFocus", err)
	}
	if err := InsertText(t.Context(), startLoader(t, map[string]string{line: "ERR:hoge"}), text); err == nil || !strings.Contains(err.Error(), "hoge") {
		t.Errorf("error = %v, want the answer of the loader", err)
	}
	if err := InsertText(t.Context(), filepath.Join(shortTempDir(t), "s.sock"), text); err == nil || errors.Is(err, ErrNoFocus) {
		t.Errorf("error = %v, want that the app is gone", err)
	}
}

// The loader reads a command into a buffer of a fixed size.
func TestInsertText_Long(t *testing.T) {
	t.Parallel()
	text := "a" + strings.Repeat("語", 2500)
	var got strings.Builder
	socketPath := filepath.Join(shortTempDir(t), "s.sock")
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			if len(line) >= 4096 {
				t.Errorf("a command has %d bytes", len(line))
			}
			part, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(line, "TYPE "), "\n"))
			if err != nil || !utf8.Valid(part) {
				t.Errorf("part is not valid: %v", err)
			}
			got.Write(part)
			_, _ = io.WriteString(conn, "OK\n")
			_ = conn.Close()
		}
	}()
	err = InsertText(t.Context(), socketPath, text)
	_ = ln.Close()
	<-done
	if err != nil || got.String() != text {
		t.Errorf("%d of %d bytes arrived: %v", got.Len(), len(text), err)
	}
}
