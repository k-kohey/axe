package procgroup_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// start runs cmd until it prints "ready". The returned function waits until every process
// that cmd started has ended and returns what they printed in the meantime: they all hold
// the write end of the pipe.
func start(t *testing.T, cmd *exec.Cmd) (waitForAll func() string) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = pw
	err = cmd.Start()
	_ = pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		_ = pr.Close()
	})
	if err := pr.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	out := bufio.NewReader(pr)
	if line, err := out.ReadString('\n'); line != "ready\n" {
		t.Fatalf("the command printed %q, %v", line, err)
	}
	return func() string {
		t.Helper()
		rest, err := io.ReadAll(out)
		if err != nil {
			t.Errorf("a process is still running: %v", err)
		}
		return string(rest)
	}
}

func TestEndsTheWholeGroup(t *testing.T) {
	t.Parallel()
	// The child says "ready", so that it has dropped the trap of its parent by then.
	const withChild = "(echo ready; exec sleep 300) & wait"

	tests := []struct {
		name, script string
		end          func(cmd *exec.Cmd, cancel context.CancelFunc) error
		want         string
	}{
		{"kill", "trap 'echo ignored' TERM; " + withChild, func(cmd *exec.Cmd, _ context.CancelFunc) error {
			return procgroup.KillProcess(cmd.Process)
		}, ""},
		{"signal", "trap 'echo terminated; exit' TERM; " + withChild, func(cmd *exec.Cmd, _ context.CancelFunc) error {
			return procgroup.SignalProcess(cmd.Process, syscall.SIGTERM)
		}, "terminated\n"},
		{"cancel", withChild, func(_ *exec.Cmd, cancel context.CancelFunc) error {
			cancel()
			return nil
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := procgroup.Command(ctx, "sh", "-c", tt.script)
			waitForAll := start(t, cmd)

			if err := tt.end(cmd, cancel); err != nil {
				t.Fatal(err)
			}
			if got := waitForAll(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKillProcess_LeaderHasEnded(t *testing.T) {
	t.Parallel()
	cmd := procgroup.Command(t.Context(), "sh", "-c", "(echo ready; exec sleep 300) &")
	waitForAll := start(t, cmd)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	if err := procgroup.KillProcess(cmd.Process); err != nil {
		t.Fatal(err)
	}
	waitForAll()
}

func TestSignalProcess_ReportsThatItHasEnded(t *testing.T) {
	t.Parallel()
	cmd := procgroup.Command(t.Context(), "true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := procgroup.SignalProcess(cmd.Process, syscall.SIGTERM); err == nil {
		t.Error("no error for a process that has ended")
	}
}

func TestCommand_DoesNotWaitForeverForOutput(t *testing.T) {
	t.Parallel()
	// A process that left the group keeps the pipe of the output open. Seeing Wait give up
	// would take as long as the limit.
	if got := procgroup.Command(t.Context(), "true").WaitDelay; got <= 0 {
		t.Errorf("WaitDelay = %v, want a limit", got)
	}
}

func TestNotifyContext_Hangup(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the tests run under nohup")
	}
	for _, ignored := range []bool{false, true} { // in this order, because Ignore cannot be undone
		if ignored {
			signal.Ignore(syscall.SIGHUP) // as nohup does
		}
		ctx, stop := procgroup.NotifyContext(t.Context())
		defer stop()
		// Go hands on the signals by number, so SIGHUP ends the context unless it is ignored.
		want := syscall.SIGHUP
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		if ignored {
			want = syscall.SIGTERM
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Fatalf("SIGHUP ignored: %v, the context did not end", ignored)
		}
		if cause := context.Cause(ctx).Error(); !strings.Contains(cause, want.String()) {
			t.Errorf("SIGHUP ignored: %v, the context ended by %q, want %q", ignored, cause, want)
		}
	}
}
