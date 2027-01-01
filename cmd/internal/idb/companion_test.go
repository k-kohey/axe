package idb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/faketool"
)

// port is what idb_companion prints when it is ready.
const port = `echo '{"grpc_swift_port":10883,"grpc_port":10882}'; `

// fakeIDBCompanion installs an idb_companion that runs script. The returned function waits
// for it to call "started" and returns its process id.
func fakeIDBCompanion(t *testing.T, script string) (tool faketool.Tool, pid func() int) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pid")
	tool = faketool.Install(t, "idb_companion", "started() { echo $$ > '"+file+".new'; mv '"+file+".new' '"+file+"'; }\n"+script)
	return tool, func() int {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if content, err := os.ReadFile(file); err == nil {
				pid, err := strconv.Atoi(strings.TrimSpace(string(content)))
				if err != nil {
					t.Fatal(err)
				}
				return pid
			}
		}
		t.Error("idb_companion did not start")
		return 0
	}
}

// wantGone also fails for a process that has ended but that nobody waited for.
func wantGone(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("idb_companion still exists: %v", err)
	}
}

func startCompanion(t *testing.T) *Companion {
	t.Helper()
	companion, err := Start(t.Context(), "ABCD-1234", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = companion.Stop() })
	return companion
}

func TestStart(t *testing.T) {
	tool, _ := fakeIDBCompanion(t, "echo 'IDB Companion Built at Aug 12 2022'; echo '{}'; "+port+"exec sleep 60")
	// Without --terminate-offline the companion would outlive the simulator.
	want := []string{"--udid", "ABCD-1234", "--grpc-port", "0", "--terminate-offline", "1"}
	for _, set := range []string{"", "/Hoge/Simulator Devices"} {
		ctx, cancel := context.WithCancel(t.Context())
		companion, err := Start(ctx, "ABCD-1234", set)
		if err != nil {
			t.Fatal(err)
		}
		if got := companion.Address(); got != "localhost:10882" {
			t.Errorf("Address() = %q, want localhost:10882", got)
		}
		if set != "" {
			want = append(want, "--device-set-path", set)
		}
		calls := tool.Calls(t)
		if last := calls[len(calls)-1]; !slices.Equal(last, want) {
			t.Errorf("arguments = %q, want %q", last, want)
		}

		// The context is only for the start.
		cancel()
		select {
		case <-companion.Done():
			t.Error("idb_companion ended together with the context")
		case <-time.After(10 * time.Millisecond):
		}
		if err := companion.Stop(); err != nil {
			t.Error(err)
		}
	}
}

func TestStart_Fails(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if _, err := Start(t.Context(), "ABCD-1234", ""); err == nil {
			t.Error("no error")
		}
	})
	t.Run("ends without a port", func(t *testing.T) {
		_, pid := fakeIDBCompanion(t, "started; echo 'no such device'; exit 1")
		if _, err := Start(t.Context(), "ABCD-1234", ""); err == nil {
			t.Error("no error")
		}
		wantGone(t, pid())
	})
	t.Run("goes on without a port", func(t *testing.T) {
		_, pid := fakeIDBCompanion(t, "started; exec sleep 60 >&-")
		if _, err := Start(t.Context(), "ABCD-1234", ""); err == nil {
			t.Error("no error")
		}
		wantGone(t, pid())
	})
	t.Run("canceled", func(t *testing.T) {
		_, pid := fakeIDBCompanion(t, "started; exec sleep 60")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			pid()
			cancel()
		}()
		if _, err := Start(ctx, "ABCD-1234", ""); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want %v", err, context.Canceled)
		}
		wantGone(t, pid())
	})
}

func TestCompanion_EndsByItself(t *testing.T) {
	for script, want := range map[string]string{"exit 0": "", "exit 3": "exit status 3"} {
		fakeIDBCompanion(t, port+script)
		companion := startCompanion(t)
		got := ""
		if err := companion.Err(); err != nil { // waits
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: Err() = %q, want %q", script, got, want)
		}
		select {
		case <-companion.Done():
		default:
			t.Errorf("%s: Done() is still open", script)
		}
		if err := companion.Stop(); err != nil {
			t.Errorf("%s: Stop() = %v", script, err)
		}
	}
}

func TestCompanion_Stop(t *testing.T) {
	t.Run("lets it clean up", func(t *testing.T) {
		_, pid := fakeIDBCompanion(t, "trap 'exit 7' TERM; started; "+port+"sleep 60 & wait")
		companion := startCompanion(t)
		// In the group of axe, Ctrl-C would end it before axe is done with it.
		if group, err := syscall.Getpgid(pid()); group != pid() || err != nil {
			t.Errorf("process group = %d, %v, want its own, %d", group, err, pid())
		}
		_ = companion.Stop()
		if err := companion.Err(); err == nil || err.Error() != "exit status 7" {
			t.Errorf("Err() = %v, want the exit status of its own handler", err)
		}
		wantGone(t, pid())
	})
	t.Run("does not wait forever", func(t *testing.T) {
		_, pid := fakeIDBCompanion(t, "trap '' TERM; started; "+port+"exec sleep 60")
		companion := startCompanion(t)
		companion.stopTimeout = 10 * time.Millisecond
		_ = companion.Stop()
		wantGone(t, pid())
	})
}

func TestBoot(t *testing.T) {
	const booted = `echo '{"state":"Booted","udid":"ABCD-1234"}'`
	tests := []struct {
		name, set, script, wantErr string
	}{
		{"device set", "/Hoge/Simulator Devices", "echo 'some log line'; " + booted, ""},
		{"Xcode's own set", "", booted, ""},
		{"other state", "", `echo '{"state":"Creating"}'`, "did not report Booted state"},
		{"failure", "", booted + "; exit 3", "exit status 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool, _ := fakeIDBCompanion(t, tt.script)
			err := Boot(t.Context(), "ABCD-1234", tt.set)
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Boot() error = %v, want %q", err, tt.wantErr)
			}
			// --headless would shut the simulator down together with idb_companion.
			want := []string{"--boot", "ABCD-1234"}
			if tt.set != "" {
				want = append(want, "--device-set-path", tt.set)
			}
			if calls := tool.Calls(t); len(calls) != 1 || !slices.Equal(calls[0], want) {
				t.Errorf("calls = %q, want %q", calls, want)
			}
		})
	}
}

func TestBoot_Canceled(t *testing.T) {
	_, pid := fakeIDBCompanion(t, "started; exec sleep 60")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		pid()
		cancel()
	}()
	if err := Boot(ctx, "ABCD-1234", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("Boot() error = %v, want %v", err, context.Canceled)
	}
	wantGone(t, pid())
}

func TestBoot_Hangs(t *testing.T) {
	_, pid := fakeIDBCompanion(t, "started; echo '[ABCD-1234] Boot Status Changed: WaitingOnHoge | Elapsed 1.0' >&2; exec sleep 60")
	// On a busy Mac, a short limit may be over before idb_companion has written anything.
	for stall := 50 * time.Millisecond; ; stall *= 4 {
		err := boot(t.Context(), "ABCD-1234", "", bootLimits{stall: stall, notice: time.Minute, poll: time.Millisecond})
		if err == nil || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("error = %v, want one about the progress", err)
		}
		if strings.Contains(err.Error(), "WaitingOnHoge") {
			break
		}
		if stall > 10*time.Second {
			t.Fatalf("error = %v, want one that names the phase", err)
		}
	}
	wantGone(t, pid())
}
