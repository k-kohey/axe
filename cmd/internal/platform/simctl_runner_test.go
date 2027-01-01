package platform

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/faketool"
	"howett.net/plist"
)

// simctl writes warnings like this one to stderr, also when it succeeds.
const simctlWarning = "objc[1]: Class Hoge is implemented in both A and B"

func TestRealSimctlRunner(t *testing.T) {
	const set = "/Hoge/Simulator Devices"
	runner := &RealSimctlRunner{}
	devices := []simDevice{{Name: "axe Hoge (1)", UDID: "A", State: stateBooted, RuntimeID: testRuntime}}

	tests := []struct {
		name     string
		output   string
		call     func(ctx context.Context) (any, error)
		wantArgs []string
		want     any
	}{
		{"ListDevices", `{"devices":{"` + testRuntime + `":[{"name":"axe Hoge (1)","udid":"A","state":"Booted"}]}}`,
			func(ctx context.Context) (any, error) { return runner.ListDevices(ctx, set) },
			[]string{"--set", set, "list", "devices", "--json"}, devices},
		{"Clone", "NEW-1",
			func(ctx context.Context) (any, error) { return runner.Clone(ctx, "A", "axe Hoge (2)", set) },
			[]string{"--set", set, "clone", "A", "axe Hoge (2)"}, "NEW-1"},
		{"Create", "NEW-1",
			func(ctx context.Context) (any, error) {
				return runner.Create(ctx, "axe Hoge (1)", "type", "runtime", set)
			},
			[]string{"--set", set, "create", "axe Hoge (1)", "type", "runtime"}, "NEW-1"},
		{"Shutdown", "",
			func(ctx context.Context) (any, error) { return nil, runner.Shutdown(ctx, "A", set) },
			[]string{"--set", set, "shutdown", "A"}, nil},
		{"Delete", "",
			func(ctx context.Context) (any, error) { return nil, runner.Delete(ctx, "A", set) },
			[]string{"--set", set, "delete", "A"}, nil},
		{"Boot", "",
			func(ctx context.Context) (any, error) { return nil, runner.Boot(ctx, "A") },
			[]string{"boot", "A"}, nil},
		{"ListAllDevices", "{}",
			func(ctx context.Context) (any, error) { return runner.ListAllDevices(ctx, false) },
			[]string{"list", "devices", "--json"}, []byte("{}\n")},
		{"ListAllDevices available", "{}",
			func(ctx context.Context) (any, error) { return runner.ListAllDevices(ctx, true) },
			[]string{"list", "devices", "available", "--json"}, []byte("{}\n")},
		{"ListRuntimes", "{}",
			func(ctx context.Context) (any, error) { return runner.ListRuntimes(ctx) },
			[]string{"list", "runtimes", "available", "--json"}, []byte("{}\n")},
		{"ListDeviceTypes", "{}",
			func(ctx context.Context) (any, error) { return runner.ListDeviceTypes(ctx) },
			[]string{"list", "devicetypes", "--json"}, []byte("{}\n")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xcrun := faketool.Install(t, "xcrun", "echo '"+simctlWarning+"' >&2; echo '"+tt.output+"'")
			got, err := tt.call(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("result = %q, want %q", got, tt.want)
			}
			if calls := xcrun.Calls(t); len(calls) != 1 || !slices.Equal(calls[0], append([]string{"simctl"}, tt.wantArgs...)) {
				t.Errorf("calls = %q, want simctl %q", calls, tt.wantArgs)
			}

			faketool.Install(t, "xcrun", "echo 'Invalid device set' >&2; exit 1")
			if _, err := tt.call(t.Context()); err == nil || !strings.Contains(err.Error(), "Invalid device set") {
				t.Errorf("error = %v, want the reason that simctl gives", err)
			}
		})
	}
}

func TestRealSimctlRunner_AlreadyInThatState(t *testing.T) {
	runner := &RealSimctlRunner{}
	for state, change := range map[string]func() error{
		stateShutdown: func() error { return runner.Shutdown(t.Context(), "A", "/set") },
		stateBooted:   func() error { return runner.Boot(t.Context(), "A") },
	} {
		for current, wantErr := range map[string]bool{state: false, "Creating": true} {
			faketool.Install(t, "xcrun", "echo 'Unable to change device in current state: "+current+"' >&2; exit 149")
			if err := change(); (err != nil) != wantErr {
				t.Errorf("to %s from %s: error = %v, want one: %v", state, current, err, wantErr)
			}
		}
	}
}

func TestCreate_SkipsTheIntelligenceNotice(t *testing.T) {
	set := t.TempDir()
	preferences := filepath.Join(set, "HOGE-1234", "data", "Library", "Preferences")
	if err := os.MkdirAll(preferences, 0o755); err != nil {
		t.Fatal(err)
	}
	faketool.Install(t, "xcrun", "echo HOGE-1234")

	if _, err := (&RealSimctlRunner{}).Create(t.Context(), "axe Hoge", "type", "runtime", set); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(filepath.Join(preferences, "com.apple.generativeexperiences.corefollowup.plist"))
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Date time.Time `plist:"DateOfLastAppleIntelligenceReadinessCFU"`
	}
	if _, err := plist.Unmarshal(content, &stored); err != nil || time.Since(stored.Date).Abs() > time.Minute {
		t.Errorf("stored date = %v, %v, want now", stored.Date, err)
	}
}

func TestScreenshot(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, set := range []string{"", "/Hoge/Simulator Devices"} {
		xcrun := faketool.Install(t, "xcrun", `for file; do :; done; printf picture > "$file"`)

		got, err := Screenshot(t.Context(), "A", set)
		if err != nil || string(got) != "picture" {
			t.Errorf("Screenshot() = %q, %v", got, err)
		}
		want := []string{"simctl", "io", "A", "screenshot", "--type=png"}
		if set != "" {
			want = []string{"simctl", "--set", set, "io", "A", "screenshot", "--type=png"}
		}
		if calls := xcrun.Calls(t); len(calls) != 1 || !slices.Equal(calls[0][:len(calls[0])-1], want) {
			t.Errorf("calls = %q, want %q and a file", calls, want)
		}
	}

	faketool.Install(t, "xcrun", "echo 'Invalid device' >&2; exit 1")
	if _, err := Screenshot(t.Context(), "A", ""); err == nil || !strings.Contains(err.Error(), "Invalid device") {
		t.Errorf("error = %v, want the reason that simctl gives", err)
	}
	faketool.Install(t, "xcrun", "exit 0")
	if _, err := Screenshot(t.Context(), "A", ""); err == nil {
		t.Error("no error although simctl wrote no picture")
	}

	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}
