package idb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// portTimeout only has to catch an idb_companion that hangs, because one that exits is noticed at
// once. Right after the first boot of a simulator an overloaded Mac needs more than a minute.
const portTimeout = 3 * time.Minute

// Commander abstracts exec.Command for testing.
type Commander interface {
	Command(name string, args ...string) CmdRunner
}

// CmdRunner abstracts *exec.Cmd methods used by Companion.
type CmdRunner interface {
	StdoutPipe() (*os.File, error)
	Start() error
	Process() *os.Process
	Wait() error
}

// Companion manages an idb_companion process.
type Companion struct {
	cmd     CmdRunner
	port    string
	process *os.Process
	done    chan struct{} // closed when the process exits
	exitErr error         // set before done is closed; read only after <-done
}

// startMonitor launches a goroutine that waits for the process to exit
// and signals via the done channel. Must be called exactly once after
// the process is started.
func (c *Companion) startMonitor() {
	go func() {
		c.exitErr = c.cmd.Wait()
		close(c.done)
	}()
}

// Done returns a channel that is closed when the companion process exits
// (either normally or due to a crash).
func (c *Companion) Done() <-chan struct{} {
	return c.done
}

// Err blocks until the process exits and returns its exit error.
// If the process exited normally, returns nil.
func (c *Companion) Err() error {
	<-c.done
	return c.exitErr
}

var (
	devNullOnce sync.Once
	devNull     *os.File
)

func getDevNull() *os.File {
	devNullOnce.Do(func() {
		var err error
		devNull, err = os.Open(os.DevNull)
		if err != nil {
			devNull = nil
		}
	})
	return devNull
}

type defaultCommander struct{}

func (defaultCommander) Command(name string, args ...string) CmdRunner {
	cmd := exec.Command(name, args...)
	procgroup.Setup(cmd)
	// Suppress idb_companion's stderr noise (objc warnings, startup logs).
	if f := getDevNull(); f != nil {
		cmd.Stderr = f
	}
	return &execCmdRunner{cmd: cmd}
}

type execCmdRunner struct {
	cmd    *exec.Cmd
	stdout *os.File
}

func (r *execCmdRunner) StdoutPipe() (*os.File, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	r.cmd.Stdout = pw
	r.stdout = pr
	return pr, nil
}

func (r *execCmdRunner) Start() error {
	err := r.cmd.Start()
	// Close the write end of the pipe after starting so reads see EOF when process exits.
	if r.stdout != nil {
		if pw, ok := r.cmd.Stdout.(*os.File); ok {
			_ = pw.Close()
		}
	}
	return err
}

func (r *execCmdRunner) Process() *os.Process { return r.cmd.Process }
func (r *execCmdRunner) Wait() error          { return r.cmd.Wait() }

// DefaultCommander returns the standard Commander using exec.Command.
func DefaultCommander() Commander {
	return defaultCommander{}
}

// Start launches idb_companion for the given device UDID and returns a Companion.
// It reads the assigned gRPC port from companion stdout.
// If deviceSetPath is non-empty, --device-set-path is added.
// ctx only limits the start. The companion keeps running after it ends.
func Start(ctx context.Context, udid, deviceSetPath string) (*Companion, error) {
	return StartWith(ctx, DefaultCommander(), udid, deviceSetPath)
}

// StartWith launches idb_companion using the given Commander.
func StartWith(ctx context.Context, cmdr Commander, udid, deviceSetPath string) (*Companion, error) {
	// Without --terminate-offline the companion would outlive the simulator.
	args := []string{"--udid", udid, "--grpc-port", "0", "--terminate-offline", "1"}
	if deviceSetPath != "" {
		args = append(args, "--device-set-path", deviceSetPath)
	}
	cmd := cmdr.Command("idb_companion", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting idb_companion: %w", err)
	}

	// Read first line of stdout to get the assigned port.
	// idb_companion outputs JSON: {"grpc_swift_port":N,"grpc_port":N}
	scanner := bufio.NewScanner(stdout)
	portCh := make(chan string, 1)
	go func() {
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if port := parseCompanionPort(line); port != "" {
				portCh <- port
				return
			}
		}
		close(portCh)
	}()

	ctx, cancel := context.WithTimeoutCause(ctx, portTimeout, fmt.Errorf("no answer within %v", portTimeout))
	defer cancel()
	select {
	case port, ok := <-portCh:
		if !ok || port == "" {
			if proc := cmd.Process(); proc != nil {
				_ = procgroup.KillProcess(proc)
			}
			return nil, fmt.Errorf("idb_companion did not output a port")
		}
		c := &Companion{
			cmd:     cmd,
			port:    port,
			process: cmd.Process(),
			done:    make(chan struct{}),
		}
		c.startMonitor()
		return c, nil
	case <-ctx.Done():
		if proc := cmd.Process(); proc != nil {
			_ = procgroup.KillProcess(proc)
		}
		return nil, fmt.Errorf("waiting for the port of idb_companion: %w", context.Cause(ctx))
	}
}

// parseCompanionPort extracts the gRPC port from an idb_companion stdout line.
// The line is typically JSON like {"grpc_swift_port":N,"grpc_port":N}.
func parseCompanionPort(line string) string {
	var info struct {
		GRPCPort int `json:"grpc_port"`
	}
	if err := json.Unmarshal([]byte(line), &info); err == nil && info.GRPCPort > 0 {
		return strconv.Itoa(info.GRPCPort)
	}
	return ""
}

// Port returns the gRPC port string reported by idb_companion.
func (c *Companion) Port() string {
	return c.port
}

// Address returns the gRPC address (localhost:port) for connecting.
func (c *Companion) Address() string {
	return "localhost:" + c.port
}

// Stop gracefully stops the idb_companion process.
// Sends SIGTERM first, then SIGKILL after timeout.
func (c *Companion) Stop() error {
	if c.process == nil {
		return nil
	}

	// Already exited (crash or previous stop).
	select {
	case <-c.done:
		return nil
	default:
	}

	// Send SIGTERM to the entire process group.
	if err := procgroup.SignalProcess(c.process, syscall.SIGTERM); err != nil {
		slog.Debug("SIGTERM failed, trying SIGKILL", "err", err)
		_ = procgroup.KillProcess(c.process)
		<-c.done // wait for the monitor goroutine to finish
		return nil
	}

	// Wait up to 5 seconds for graceful exit.
	select {
	case <-c.done:
		return nil
	case <-time.After(5 * time.Second):
		slog.Debug("idb_companion did not exit after SIGTERM, sending SIGKILL")
		_ = procgroup.KillProcess(c.process)
		<-c.done // wait for the monitor goroutine to finish
		return nil
	}
}

// Boot boots a simulator without a window and returns once it is usable. The simulator
// keeps running until it is shut down, also if this process ends.
func Boot(ctx context.Context, udid, deviceSetPath string) error {
	// --headless would tie the simulator to the life of idb_companion. The window that the
	// name alludes to belongs to the Simulator app, which idb_companion does not start.
	args := []string{"--boot", udid}
	if deviceSetPath != "" {
		args = append(args, "--device-set-path", deviceSetPath)
	}
	var watching sync.WaitGroup
	defer watching.Wait()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	cmd := procgroup.Command(ctx, "idb_companion", args...)
	progress := newBootProgress()
	cmd.Stderr = progress
	watching.Go(func() { progress.watch(ctx, udid, stop) })
	stdout, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("booting simulator: %w", context.Cause(ctx))
	}
	if err != nil {
		// Its stderr is a long log that also lists every simulator.
		slog.Debug("idb_companion --boot failed", "udid", udid, "stderr", progress.output())
		return fmt.Errorf("idb_companion --boot: %w", err)
	}
	if !reportsBooted(stdout) {
		return fmt.Errorf("idb_companion boot did not report Booted state")
	}
	return nil
}

// reportsBooted looks for the JSON line that confirms the boot (e.g. {"state":"Booted",...}).
func reportsBooted(stdout []byte) bool {
	for line := range bytes.Lines(stdout) {
		var info struct {
			State string `json:"state"`
		}
		if json.Unmarshal(line, &info) == nil && info.State == "Booted" {
			return true
		}
	}
	return false
}
