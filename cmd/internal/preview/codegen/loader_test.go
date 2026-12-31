package codegen

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withLoaderBackoffs(t *testing.T, waitBackoffs, reloadBackoffs []time.Duration) {
	t.Helper()

	prevWait := waitForReadyBackoffs
	prevReload := sendReloadBackoffs
	waitForReadyBackoffs = waitBackoffs
	sendReloadBackoffs = reloadBackoffs
	t.Cleanup(func() {
		waitForReadyBackoffs = prevWait
		sendReloadBackoffs = prevReload
	})
}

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

// startLoader listens like the loader and gives each connection to handler.
func startLoader(t *testing.T, handler func(net.Conn)) (socketPath string) {
	t.Helper()
	// A Unix socket path must be short, so t.TempDir() is not usable.
	dir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socketPath = filepath.Join(dir, "s.sock")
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

func TestWaitForReady_OK(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	// Accept and immediately close (simulating loader behavior on disconnect).
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}()

	if err := WaitForReady(context.Background(), sockPath); err != nil {
		t.Fatalf("WaitForReady returned error: %v", err)
	}
}

func TestWaitForReady_NoSocket(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "nonexistent.sock")

	err := WaitForReady(context.Background(), sockPath)
	if err == nil {
		t.Fatal("expected error when socket does not exist")
	}
}

func TestWaitForReady_ContextCancelled(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "nonexistent.sock")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	err := WaitForReady(ctx, sockPath)
	if err == nil {
		t.Fatal("expected error when context is cancelled")
	}
	if !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("error = %q, want to contain 'context canceled'", err.Error())
	}
}

func TestWaitForReady_Retry(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	// Start the listener after a short delay so the first dial attempt fails.
	go func() {
		time.Sleep(100 * time.Millisecond)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return
		}
		defer func() { _ = ln.Close() }()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := WaitForReady(ctx, sockPath); err != nil {
		t.Fatalf("WaitForReady returned error: %v", err)
	}
}

func TestLoaderSocketBackoffPolicies_SplitBehavior(t *testing.T) {
	sockPath := filepath.Join("/tmp", "axe-loader-split.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	withLoaderBackoffs(t,
		[]time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond},
		[]time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
	)

	go func() {
		time.Sleep(60 * time.Millisecond)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return
		}
		defer func() { _ = ln.Close() }()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 4096)
				n, _ := c.Read(buf)
				if n == 0 {
					return
				}
				_, _ = c.Write([]byte("OK\n"))
			}(conn)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := SendReloadCommand(ctx, sockPath, "/tmp/thunk_0.dylib"); err == nil {
		t.Fatal("expected SendReloadCommand to fail with shorter reload backoff")
	}

	if err := WaitForReady(ctx, sockPath); err != nil {
		t.Fatalf("WaitForReady should succeed with longer ready backoff: %v", err)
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
