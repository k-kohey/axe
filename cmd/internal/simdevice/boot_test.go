package simdevice

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/faketool"
)

// Scripts for the commands of simctl, in place of xcrun.
func fakeSimctl(t *testing.T, boot, bootstatus, list string) faketool.Tool {
	t.Helper()
	return faketool.Install(t, "xcrun", `shift; [ "$1" = --set ] && shift 2
case "$1" in
boot) `+boot+` ;;
bootstatus) `+bootstatus+` ;;
list) `+list+` ;;
esac`)
}

func TestBoot(t *testing.T) {
	inState := func(state string) string {
		return "echo 'Unable to boot device in current state: " + state + "' >&2; exit 149"
	}
	tests := []struct {
		name, set, boot, bootstatus, wantErr string
	}{
		{"device set", "/Hoge/Simulator Devices", ":", "echo Finished", ""},
		{"Xcode's own set", "", ":", "echo Finished", ""},
		{"booted already", "", inState("Booted"), "echo 'Device already booted, nothing to do.'", ""},
		{"about to boot", "", inState("Booting"), "echo Finished", ""},
		{"other state", "", inState("Creating"), "", "current state: Creating"},
		{"failure", "", ":", "echo 'no such device' >&2; exit 3", "no such device"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := fakeSimctl(t, tt.boot, tt.bootstatus, "")
			err := Boot(t.Context(), "ABCD-1234", tt.set)
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Boot() error = %v, want %q", err, tt.wantErr)
			}
			simctl := []string{"simctl"}
			if tt.set != "" {
				simctl = append(simctl, "--set", tt.set)
			}
			want := [][]string{append(slices.Clip(simctl), "boot", "ABCD-1234")}
			if tt.bootstatus != "" {
				want = append(want, append(slices.Clip(simctl), "bootstatus", "ABCD-1234"))
			}
			if calls := tool.Calls(t); !reflect.DeepEqual(calls, want) {
				t.Errorf("calls = %q, want %q", calls, want)
			}
		})
	}
}

func TestBoot_Canceled(t *testing.T) {
	for name, scripts := range map[string][2]string{"boot": {"exec sleep 60", ""}, "bootstatus": {":", "exec sleep 60"}} {
		tool := fakeSimctl(t, scripts[0], scripts[1], "")
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			for calls := tool.Calls(t); len(calls) == 0 || calls[len(calls)-1][1] != name; calls = tool.Calls(t) {
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()
		if err := Boot(ctx, "ABCD-1234", ""); !errors.Is(err, context.Canceled) {
			t.Errorf("during %s: error = %v, want %v", name, err, context.Canceled)
		}
		cancel()
	}
}

func TestBoot_Hangs(t *testing.T) {
	const hang = `printf '[...] Status=2, isTerminal=NO, Elapsed=00:01.\n\tWaiting on Hoge\n'; exec sleep 60`
	for _, list := range []string{"echo 'iPhone (ABCD-1234) (Booting)'", "exec sleep 60"} {
		fakeSimctl(t, ":", hang, list)
		// On a busy Mac, a short limit may be over before bootstatus has written anything.
		for stall := 50 * time.Millisecond; ; stall *= 4 {
			err := boot(t.Context(), "ABCD-1234", "", bootLimits{
				stall: stall, notice: time.Minute, check: time.Millisecond, answer: 100 * time.Millisecond, poll: time.Millisecond})
			if err == nil || !strings.Contains(err.Error(), "no progress") {
				t.Fatalf("error = %v, want one about the progress", err)
			}
			if strings.Contains(err.Error(), "Waiting on Hoge") {
				break
			}
			if stall > 10*time.Second {
				t.Fatalf("error = %v, want one that names the phase", err)
			}
		}
	}
}

// bootstatus would wait for the next boot.
func TestBoot_ShutDownInTheMeantime(t *testing.T) {
	// It is also shut down until simctl boot has done its work, however long that takes.
	tool := fakeSimctl(t, "sleep 0.2", "exec sleep 60", "echo '    iPhone (ABCD-1234) (Shutdown)'")
	err := boot(t.Context(), "ABCD-1234", "", bootLimits{
		stall: time.Minute, notice: time.Minute, check: time.Millisecond, answer: time.Minute, poll: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "was shut down") {
		t.Errorf("error = %v, want one about the shutdown", err)
	}
	if calls := tool.Calls(t); len(calls) < 2 || calls[1][1] == "list" && calls[0][1] != "boot" {
		t.Errorf("calls = %q", calls)
	}
}
