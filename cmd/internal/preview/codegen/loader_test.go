package codegen

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSendReloadCommand_OK(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	// Start a mock loader server
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var received string
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 4096)
		n, _ := conn.Read(buf)
		received = string(buf[:n])
		_, _ = conn.Write([]byte("OK\n"))
	}()

	err = SendReloadCommand(context.Background(), sockPath, "/tmp/thunk_0.dylib")
	if err != nil {
		t.Fatalf("SendReloadCommand returned error: %v", err)
	}

	<-done
	if received != "/tmp/thunk_0.dylib\n" {
		t.Errorf("received = %q, want %q", received, "/tmp/thunk_0.dylib\n")
	}
}

func TestSendReloadCommand_Error(t *testing.T) {
	tests := []struct {
		name, response, want string
		isPreviewError       bool
	}{
		{"dylib not loaded", "ERR:dlopen failed: symbol not found\n", "loader error: dlopen failed: symbol not found", false},
		{"preview not shown", "PREVIEW_ERR:not available\n", "cannot show the preview: not available", true},
		{"app crashed", "", "no response from loader: the app may have crashed while showing the preview", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A Unix socket path must be short, so t.TempDir() is not usable.
			dir, err := os.MkdirTemp("", "axe")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(dir) }()
			sockPath := filepath.Join(dir, "test.sock")
			ln, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				buf := make([]byte, 4096)
				_, _ = conn.Read(buf)
				_, _ = conn.Write([]byte(tt.response))
			}()

			err = SendReloadCommand(context.Background(), sockPath, "/tmp/thunk_0.dylib")
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := err.Error(); got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
			var previewErr *PreviewError
			if got := errors.As(err, &previewErr); got != tt.isPreviewError {
				t.Errorf("is a PreviewError = %v, want %v", got, tt.isPreviewError)
			}
		})
	}
}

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

// startLoader listens like the loader and gives each connection to handler.
func startLoader(t *testing.T, handler func(net.Conn)) (socketPath string) {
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
			handler(conn)
			_ = conn.Close()
		}
	}()
	return socketPath
}

func TestSendReloadCommand_StopsWhenCanceled(t *testing.T) {
	received, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	socketPath := startLoader(t, func(conn net.Conn) {
		_, _ = conn.Read(make([]byte, 64))
		close(received)
		<-release // a preview that blocks the main thread never answers
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-received
		cancel()
	}()
	start := time.Now()
	err := SendReloadCommand(ctx, socketPath, "/tmp/thunk_0.dylib")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > reloadTimeout/2 {
		t.Errorf("returned after %v, want at once", elapsed)
	}
}

func TestPing(t *testing.T) {
	alive := startLoader(t, func(conn net.Conn) {
		buf := make([]byte, 64)
		if n, _ := conn.Read(buf); string(buf[:n]) == "PING\n" {
			_, _ = conn.Write([]byte("OK\n"))
		}
	})
	if err := Ping(t.Context(), alive); err != nil {
		t.Errorf("running app: %v", err)
	}

	crashing := startLoader(t, func(conn net.Conn) { _, _ = conn.Read(make([]byte, 64)) })
	if err := Ping(t.Context(), crashing); err == nil {
		t.Error("an app that does not answer passes for a running one")
	}
	if err := Ping(t.Context(), alive+".gone"); err == nil {
		t.Error("a missing socket passes for a running app")
	}
}

func TestSendReloadCommand_NoSocket(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "nonexistent.sock")

	// Remove socket file to make sure it doesn't exist
	_ = os.Remove(sockPath)

	err := SendReloadCommand(context.Background(), sockPath, "/tmp/thunk_0.dylib")
	if err == nil {
		t.Fatal("expected error when socket does not exist")
	}
}

func TestDialLaunchedApp(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name         string
		ctx          context.Context
		running      bool
		listensAfter time.Duration // 0: never
		timeout      time.Duration
		wantErr      string
	}{
		{"slow launch", context.Background(), true, 300 * time.Millisecond, time.Minute, ""},
		{"crash at launch", context.Background(), false, 0, time.Minute, "the app exited while it was launching"},
		{"app without the loader", context.Background(), true, 0, 100 * time.Millisecond, "the app is running but did not load the preview within 100ms"},
		{"canceled", canceled, true, 0, time.Minute, "context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			socketPath := filepath.Join(shortTempDir(t), "s.sock")
			if tt.listensAfter > 0 {
				timer := time.AfterFunc(tt.listensAfter, func() {
					ln, err := net.Listen("unix", socketPath)
					if err != nil {
						t.Error(err)
						return
					}
					t.Cleanup(func() { _ = ln.Close() })
				})
				t.Cleanup(func() { timer.Stop() })
			}

			start := time.Now()
			conn, err := dialLaunchedApp(tt.ctx, socketPath, func() bool { return tt.running }, tt.timeout)
			if conn != nil {
				_ = conn.Close()
			}
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Errorf("returned after %v, want as soon as the outcome is known", elapsed)
			}
		})
	}
}

func TestShowAtLaunch_NoticesThatTheProcessExited(t *testing.T) {
	t.Parallel()

	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(shortTempDir(t), "s.sock")
	err := ShowAtLaunch(t.Context(), socketPath, "/tmp/thunk_0.dylib", exited.Process.Pid)
	if err == nil || !strings.Contains(err.Error(), "exited while it was launching") {
		t.Errorf("error = %v, want that the app exited", err)
	}
}

func TestShowAtLaunch_ReturnsTheAnswerOfTheLoader(t *testing.T) {
	t.Parallel()

	socketPath := startLoader(t, func(conn net.Conn) {
		_, _ = conn.Read(make([]byte, 64))
		_, _ = conn.Write([]byte("PREVIEW_ERR:not available\n"))
	})
	err := ShowAtLaunch(t.Context(), socketPath, "/tmp/thunk_0.dylib", os.Getpid())
	var previewErr *PreviewError
	if !errors.As(err, &previewErr) || previewErr.Message != "not available" {
		t.Errorf("error = %v, want the PreviewError of the loader", err)
	}
}

func TestCompileLoader_WritesTheLoaderDylib(t *testing.T) {
	t.Parallel()

	loaderDir := filepath.Join(t.TempDir(), "loader")
	tc := &fakeToolchainRunner{sdkPathResult: "/sdk/iphonesimulator"}

	got, err := CompileLoader(context.Background(), loaderDir, "17.0", tc)
	if err != nil {
		t.Fatalf("CompileLoader: %v", err)
	}
	if want := filepath.Join(loaderDir, "axe-preview-loader.dylib"); got != want {
		t.Errorf("dylib path = %q, want %q", got, want)
	}
}
