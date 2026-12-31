package codegen

import (
	"context"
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
	dir := t.TempDir()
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
		_, _ = conn.Write([]byte("ERR:dlopen failed: symbol not found\n"))
	}()

	err = SendReloadCommand(context.Background(), sockPath, "/tmp/thunk_0.dylib")
	if err == nil {
		t.Fatal("expected error for ERR response")
	}
	if got := err.Error(); got != "loader error: dlopen failed: symbol not found" {
		t.Errorf("error = %q", got)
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
