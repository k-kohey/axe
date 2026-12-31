package idb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCmd implements CmdRunner for testing.
type fakeCmd struct {
	started     bool
	waited      bool
	stdoutPR    *os.File
	stdoutPW    *os.File
	onPipeReady func()
	waitCh      chan error // if set, Wait blocks until a value is sent
}

func (f *fakeCmd) StdoutPipe() (*os.File, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	f.stdoutPR = pr
	f.stdoutPW = pw
	if f.onPipeReady != nil {
		f.onPipeReady()
	}
	return pr, nil
}

func (f *fakeCmd) Start() error {
	f.started = true
	return nil
}

func (f *fakeCmd) Process() *os.Process {
	// Return nil; tests that need a real process handle this differently.
	return nil
}

func (f *fakeCmd) Wait() error {
	f.waited = true
	if f.waitCh != nil {
		return <-f.waitCh
	}
	return nil
}

// fakeCommander produces fakeCmd instances.
type fakeCommander struct {
	mu        sync.Mutex
	lastCmd   *fakeCmd
	lastArgs  []string
	pipeReady chan struct{}
	commandFn func(name string, args ...string) CmdRunner // override for custom behavior
}

func newFakeCommander() *fakeCommander {
	return &fakeCommander{pipeReady: make(chan struct{})}
}

func (fc *fakeCommander) Command(name string, args ...string) CmdRunner {
	if fc.commandFn != nil {
		return fc.commandFn(name, args...)
	}
	cmd := &fakeCmd{
		onPipeReady: func() {
			close(fc.pipeReady)
		},
	}
	fc.mu.Lock()
	fc.lastCmd = cmd
	fc.lastArgs = append([]string{name}, args...)
	fc.mu.Unlock()
	return cmd
}

// writeToPipe waits for the fake command's stdout pipe to be ready,
// writes all lines, and closes the pipe.
func writeToPipe(cmdr *fakeCommander, lines ...string) {
	<-cmdr.pipeReady
	for _, line := range lines {
		_, _ = cmdr.lastCmd.stdoutPW.WriteString(line)
	}
	_ = cmdr.lastCmd.stdoutPW.Close()
}

func TestStartWith_Success(t *testing.T) {
	cmdr := newFakeCommander()

	go writeToPipe(cmdr, `{"grpc_swift_port":10882,"grpc_port":10882}`+"\n")

	companion, err := StartWith(t.Context(), cmdr, "UDID-123", "")
	if err != nil {
		t.Fatal(err)
	}

	if companion.Port() != "10882" {
		t.Errorf("expected port 10882, got %s", companion.Port())
	}
	if companion.Address() != "localhost:10882" {
		t.Errorf("expected address localhost:10882, got %s", companion.Address())
	}

	if !cmdr.lastCmd.started {
		t.Error("expected command to be started")
	}

	// Verify args.
	args := strings.Join(cmdr.lastArgs, " ")
	if !strings.Contains(args, "--udid UDID-123") {
		t.Errorf("expected --udid UDID-123 in args: %s", args)
	}
	if !strings.Contains(args, "--grpc-port 0") {
		t.Errorf("expected --grpc-port 0 in args: %s", args)
	}
	if !strings.Contains(args, "--terminate-offline 1") {
		t.Errorf("expected --terminate-offline 1 in args: %s", args)
	}
}

func TestStartWith_EmptyPort(t *testing.T) {
	cmdr := newFakeCommander()

	go writeToPipe(cmdr, "\n")

	_, err := StartWith(t.Context(), cmdr, "UDID-123", "")
	if err == nil {
		t.Fatal("expected error for empty port")
	}
	if !strings.Contains(err.Error(), "did not output a port") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseCompanionPort(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{"valid JSON", `{"grpc_swift_port":10882,"grpc_port":10882}`, "10882"},
		{"only grpc_port", `{"grpc_port":9999}`, "9999"},
		{"port zero", `{"grpc_port":0}`, ""},
		{"empty JSON", `{}`, ""},
		{"not JSON", `IDB Companion Built at Aug 12 2022`, ""},
		{"empty string", ``, ""},
		{"log line", `Providing targets across Simulator and Device sets.`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseCompanionPort(tc.line)
			if got != tc.want {
				t.Errorf("parseCompanionPort(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

func TestStartWith_LogLinesBeforePort(t *testing.T) {
	cmdr := newFakeCommander()

	// Simulate real idb_companion output: log lines before JSON port line.
	go writeToPipe(cmdr,
		"IDB Companion Built at Aug 12 2022 08:41:50\n",
		"Providing targets across Simulator and Device sets.\n",
		`{"grpc_swift_port":12345,"grpc_port":12345}`+"\n",
	)

	companion, err := StartWith(t.Context(), cmdr, "UDID-456", "")
	if err != nil {
		t.Fatal(err)
	}
	if companion.Port() != "12345" {
		t.Errorf("expected port 12345, got %s", companion.Port())
	}
}

func TestStartWith_NoPortJSON(t *testing.T) {
	cmdr := newFakeCommander()

	// Only log lines, no JSON port — then EOF.
	go writeToPipe(cmdr, "some log line\n", "another log line\n")

	_, err := StartWith(t.Context(), cmdr, "UDID-789", "")
	if err == nil {
		t.Fatal("expected error when no port JSON is output")
	}
	if !strings.Contains(err.Error(), "did not output a port") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestStart_Canceled(t *testing.T) {
	fakeIDBCompanion(t, "sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err := Start(ctx, "UDID-123", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Start() error = %v, want the one of the context", err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("Start() returned %v after the context had ended", elapsed)
	}
}

func TestCompanion_Stop_NilProcess(t *testing.T) {
	c := &Companion{process: nil}
	if err := c.Stop(); err != nil {
		t.Errorf("Stop with nil process should not error: %v", err)
	}
}

func TestStartWith_DeviceSetPath(t *testing.T) {
	cmdr := newFakeCommander()

	go writeToPipe(cmdr, `{"grpc_swift_port":10882,"grpc_port":10882}`+"\n")

	_, err := StartWith(t.Context(), cmdr, "UDID-123", "/tmp/axe-devices")
	if err != nil {
		t.Fatal(err)
	}

	args := strings.Join(cmdr.lastArgs, " ")
	if !strings.Contains(args, "--device-set-path /tmp/axe-devices") {
		t.Errorf("expected --device-set-path in args: %s", args)
	}
}

// fakeIDBCompanion puts a script named idb_companion into the PATH. It writes its
// arguments to the returned file and then runs body.
func fakeIDBCompanion(t *testing.T, body string) (argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$*\" > '" + argsFile + "'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "idb_companion"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return argsFile
}

func TestBoot(t *testing.T) {
	tests := []struct {
		name          string
		deviceSetPath string
		body          string
		wantArgs      string
		wantErr       string
	}{
		{
			name:          "device set",
			deviceSetPath: "/tmp/axe-devices",
			body:          `echo "some log line"; echo '{"state":"Booted","udid":"ABCD-1234"}'`,
			wantArgs:      "--boot ABCD-1234 --device-set-path /tmp/axe-devices",
		},
		{
			name:     "Xcode's own set",
			body:     `echo '{"state":"Booted","udid":"ABCD-1234"}'`,
			wantArgs: "--boot ABCD-1234",
		},
		{
			name:     "other state",
			body:     `echo '{"state":"Creating"}'`,
			wantArgs: "--boot ABCD-1234",
			wantErr:  "did not report Booted state",
		},
		{
			name:     "failure",
			body:     "echo noise >&2; exit 3",
			wantArgs: "--boot ABCD-1234",
			wantErr:  "exit status 3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argsFile := fakeIDBCompanion(t, tt.body)

			err := Boot(t.Context(), "ABCD-1234", tt.deviceSetPath)
			if tt.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("Boot() error = %v, want %q", err, tt.wantErr)
			}
			// --headless would shut the simulator down together with idb_companion.
			args, _ := os.ReadFile(argsFile)
			if got := strings.TrimSpace(string(args)); got != tt.wantArgs {
				t.Errorf("args = %q, want %q", got, tt.wantArgs)
			}
		})
	}
}

func TestBoot_Canceled(t *testing.T) {
	fakeIDBCompanion(t, "sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	if err := Boot(ctx, "ABCD-1234", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Boot() error = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestBoot_Progress(t *testing.T) {
	stall, notice, poll := bootStallTimeout, bootNoticeInterval, bootPollInterval
	bootStallTimeout, bootNoticeInterval, bootPollInterval = 3*time.Second, 500*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { bootStallTimeout, bootNoticeInterval, bootPollInterval = stall, notice, poll })

	// status logs a line as idb_companion does.
	const status = `status() { echo "[ABCD-1234] Boot Status Changed: WaitingOnDataMigration | Elapsed $1.000000 | Migration Phase 'Running plugin $2' | Migration Elapsed $1.7" >&2; }; `

	t.Run("a slow boot that goes on is not stopped", func(t *testing.T) {
		var log bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		defer slog.SetDefault(previous)
		fakeIDBCompanion(t, status+`for i in 1 2 3 4 5; do status $i "hoge.$i"; sleep 1; done; echo '{"state":"Booted"}'`)

		if err := Boot(t.Context(), "ABCD-1234", ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log.String(), "still booting") || !strings.Contains(log.String(), "hoge.") {
			t.Errorf("the slow boot was not reported with its phase: %s", log.String())
		}
	})

	t.Run("a boot that hangs in a phase is stopped", func(t *testing.T) {
		// The elapsed time goes on while the phase hangs.
		fakeIDBCompanion(t, status+`i=0; while [ $i -lt 300 ]; do i=$((i+1)); status $i fuga; sleep 0.1; done`)

		err := Boot(t.Context(), "ABCD-1234", "")
		if err == nil || !strings.Contains(err.Error(), "no progress") || !strings.Contains(err.Error(), "fuga") {
			t.Errorf("Boot() error = %v, want one that names the phase", err)
		}
	})
}

// newBlockingFakeCommander creates a fakeCommander whose Wait blocks
// until the caller sends a value on the returned channel.
func newBlockingFakeCommander() (*fakeCommander, chan error) {
	waitCh := make(chan error, 1)
	cmdr := &fakeCommander{pipeReady: make(chan struct{})}
	cmdr.commandFn = func(name string, args ...string) CmdRunner {
		cmd := &fakeCmd{
			waitCh: waitCh,
			onPipeReady: func() {
				close(cmdr.pipeReady)
			},
		}
		cmdr.mu.Lock()
		cmdr.lastCmd = cmd
		cmdr.lastArgs = append([]string{name}, args...)
		cmdr.mu.Unlock()
		return cmd
	}
	return cmdr, waitCh
}

func TestCompanionDone_ClosesOnExit(t *testing.T) {
	cmdr, waitCh := newBlockingFakeCommander()

	go writeToPipe(cmdr, `{"grpc_swift_port":10882,"grpc_port":10882}`+"\n")

	companion, err := StartWith(t.Context(), cmdr, "UDID-123", "")
	if err != nil {
		t.Fatal(err)
	}

	// Done should not be closed yet (process still "running").
	select {
	case <-companion.Done():
		t.Fatal("Done() should not be closed while process is running")
	default:
	}

	// Simulate process exit.
	waitCh <- nil

	// Done should now close.
	select {
	case <-companion.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done() did not close after process exited")
	}

	if companion.Err() != nil {
		t.Errorf("expected nil error, got %v", companion.Err())
	}
}

func TestCompanionDone_ReportsExitError(t *testing.T) {
	cmdr, waitCh := newBlockingFakeCommander()

	go writeToPipe(cmdr, `{"grpc_swift_port":10882,"grpc_port":10882}`+"\n")

	companion, err := StartWith(t.Context(), cmdr, "UDID-123", "")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate crash.
	crashErr := fmt.Errorf("signal: killed")
	waitCh <- crashErr

	<-companion.Done()
	if companion.Err() == nil || companion.Err().Error() != "signal: killed" {
		t.Errorf("expected crash error, got %v", companion.Err())
	}
}
