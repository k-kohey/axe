// Package procgroup provides helpers for launching external processes in their
// own process group. This ensures that when a process is killed, all of its
// children are killed too — preventing zombie process accumulation.
//
// Go's exec.CommandContext sends SIGKILL only to the top-level process,
// leaving grandchildren alive. By setting Setpgid and killing the negative
// PGID, we terminate the entire process tree.
package procgroup

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

// Command creates an *exec.Cmd bound to the given context with process-group
// isolation. When the context is cancelled the entire process group (not just
// the leader) receives SIGKILL.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	Setup(cmd)
	cmd.Cancel = func() error {
		return KillProcess(cmd.Process)
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// NotifyContext returns a context that is canceled by the signals that ask axe to end: Ctrl-C, kill,
// and closing the terminal. Processes in groups of their own do not get these signals, so axe has to
// end them, and it has files to remove.
func NotifyContext(parent context.Context) (context.Context, context.CancelFunc) {
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // as it is with nohup
		signals = append(signals, syscall.SIGHUP)
	}
	return signal.NotifyContext(parent, signals...)
}

// Setup configures an existing *exec.Cmd to start in its own process group.
// Use this for commands that are not context-based (no Cancel override).
// The caller is responsible for calling KillProcess when done.
func Setup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillProcess sends SIGKILL to the entire process group led by p.
func KillProcess(p *os.Process) error {
	return SignalProcess(p, syscall.SIGKILL)
}

// SignalProcess sends the given signal to the entire process group led by p, also if p
// itself has ended already.
func SignalProcess(p *os.Process, sig syscall.Signal) error {
	if p == nil {
		return nil
	}
	if err := syscall.Kill(-p.Pid, sig); err != nil {
		// There is no such group, or nothing but a process that waits for its parent.
		return p.Signal(sig)
	}
	return nil
}
