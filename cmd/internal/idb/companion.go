package idb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// portTimeout only has to catch an idb_companion that hangs, because one that exits is noticed at
// once. Right after the first boot of a simulator an overloaded Mac needs more than a minute.
const portTimeout = 3 * time.Minute

// stopTimeout is how long Stop lets idb_companion clean up.
const stopTimeout = 5 * time.Second

// Companion manages an idb_companion process.
type Companion struct {
	process     *os.Process
	port        string
	stopTimeout time.Duration
	done        chan struct{} // closed when the process exits
	exitErr     error         // set before done is closed; read only after <-done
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

// Start launches idb_companion for the given device UDID and returns a Companion.
// It reads the assigned gRPC port from companion stdout.
// If deviceSetPath is non-empty, --device-set-path is added.
// ctx only limits the start. The companion keeps running after it ends.
func Start(ctx context.Context, udid, deviceSetPath string) (*Companion, error) {
	// Without --terminate-offline the companion would outlive the simulator.
	args := []string{"--udid", udid, "--grpc-port", "0", "--terminate-offline", "1"}
	if deviceSetPath != "" {
		args = append(args, "--device-set-path", deviceSetPath)
	}
	cmd := exec.Command("idb_companion", args...)
	procgroup.Setup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting idb_companion: %w", err)
	}

	port, err := waitForPort(ctx, stdout)
	if err != nil {
		_ = procgroup.KillProcess(cmd.Process)
		_ = cmd.Wait()
		return nil, err
	}
	c := &Companion{
		process:     cmd.Process,
		port:        port,
		stopTimeout: stopTimeout,
		done:        make(chan struct{}),
	}
	go func() {
		c.exitErr = cmd.Wait()
		close(c.done)
	}()
	return c, nil
}

// waitForPort reads the output of idb_companion up to the line with the port.
func waitForPort(ctx context.Context, stdout io.Reader) (string, error) {
	ports := make(chan string, 1)
	go func() {
		defer close(ports)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if port := parseCompanionPort(scanner.Text()); port != "" {
				ports <- port
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeoutCause(ctx, portTimeout, fmt.Errorf("no answer within %v", portTimeout))
	defer cancel()
	select {
	case port, ok := <-ports:
		if !ok {
			return "", errors.New("idb_companion did not output a port")
		}
		return port, nil
	case <-ctx.Done():
		return "", fmt.Errorf("waiting for the port of idb_companion: %w", context.Cause(ctx))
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

// Address returns the gRPC address (localhost:port) for connecting.
func (c *Companion) Address() string {
	return "localhost:" + c.port
}

// Stop gracefully stops the idb_companion process.
// Sends SIGTERM first, then SIGKILL after timeout.
func (c *Companion) Stop() error {
	select {
	case <-c.done:
		return nil // crashed or stopped before
	default:
	}

	if err := procgroup.SignalProcess(c.process, syscall.SIGTERM); err != nil {
		slog.Debug("SIGTERM failed", "err", err)
	}
	select {
	case <-c.done:
		return nil
	case <-time.After(c.stopTimeout):
	}
	slog.Debug("idb_companion did not exit after SIGTERM, sending SIGKILL")
	_ = procgroup.KillProcess(c.process)
	<-c.done
	return nil
}

// Boot boots a simulator without a window and returns once it is usable. The simulator
// keeps running until it is shut down, also if this process ends.
func Boot(ctx context.Context, udid, deviceSetPath string) error {
	return boot(ctx, udid, deviceSetPath, defaultBootLimits)
}

func boot(ctx context.Context, udid, deviceSetPath string, limits bootLimits) error {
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
	watching.Go(func() { progress.watch(ctx, udid, limits, stop) })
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
