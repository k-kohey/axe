package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/platform"
)

const (
	phoneType = "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro"
	runtimeID = "com.apple.CoreSimulator.SimRuntime.iOS-18-2"
)

// fakeSimctl has the simulators of axe's device set.
type fakeSimctl struct {
	platform.SimctlRunner // panics on what no test expects
	simulators            []platform.SimDevice
	noDeviceTypes         bool
}

// useSimulators replaces the simulators of this Mac, in an empty home directory.
func useSimulators(t *testing.T, udids ...string) *fakeSimctl {
	t.Helper()
	emptyDirectory(t)
	replaceBackend(t)
	deviceSet, err := platform.AxeDeviceSetPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deviceSet, 0o755); err != nil {
		t.Fatal(err)
	}
	simctl := &fakeSimctl{}
	for i, udid := range udids {
		simctl.simulators = append(simctl.simulators, platform.SimDevice{
			UDID: udid, Name: fmt.Sprintf("axe iPhone 16 Pro (%d)", i+1), State: "Shutdown",
			DeviceTypeIdentifier: phoneType, RuntimeID: runtimeID,
		})
	}
	backend.simctl = simctl
	return simctl
}

func (f *fakeSimctl) ListDevices(context.Context, string) ([]platform.SimDevice, error) {
	return slices.Clone(f.simulators), nil
}

func (f *fakeSimctl) Create(_ context.Context, name, deviceType, runtime, _ string) (string, error) {
	if runtime != runtimeID {
		return "", errors.New("invalid runtime")
	}
	udid := fmt.Sprintf("NEW-%d", len(f.simulators)+1)
	f.simulators = append(f.simulators, platform.SimDevice{
		UDID: udid, Name: name, State: "Shutdown", DeviceTypeIdentifier: deviceType, RuntimeID: runtime,
	})
	return udid, nil
}

func (f *fakeSimctl) Delete(_ context.Context, udid, _ string) error {
	f.simulators = slices.DeleteFunc(f.simulators, func(d platform.SimDevice) bool { return d.UDID == udid })
	return nil
}

func (f *fakeSimctl) ListRuntimes(context.Context) ([]byte, error) {
	var runtimes []string
	for _, version := range []string{"18-2", "26-0", "26-1", "27-0"} {
		runtimes = append(runtimes, fmt.Sprintf(
			`{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-%s","name":"iOS %s","supportedDeviceTypes":[{"identifier":%q}]}`,
			version, strings.ReplaceAll(version, "-", "."), phoneType))
	}
	return []byte(`{"runtimes":[` + strings.Join(runtimes, ",") + `]}`), nil
}

func (f *fakeSimctl) ListDeviceTypes(context.Context) ([]byte, error) {
	if f.noDeviceTypes {
		return []byte(`{"devicetypes":[]}`), nil
	}
	return fmt.Appendf(nil, `{"devicetypes":[{"identifier":%q,"name":"iPhone 16 Pro"}]}`, phoneType), nil
}

func (f *fakeSimctl) ListAllDevices(context.Context, bool) ([]byte, error) {
	return []byte(`{"devices":{"runtime":[{"name":"iPhone 16 Pro","udid":"AAAA-1"}]}}`), nil
}

// rows returns the cells of a table. Two spaces or more separate them.
func rows(output string) (rows []string) {
	for line := range strings.Lines(output) {
		cells := slices.DeleteFunc(strings.Split(line, "  "), func(cell string) bool { return strings.TrimSpace(cell) == "" })
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, strings.Join(cells, "|"))
	}
	return rows
}

func decodeJSON[T any](t *testing.T, output string) (value T) {
	t.Helper()
	if err := json.Unmarshal([]byte(output), &value); err != nil {
		t.Errorf("output %q is not the JSON of a %T: %v", output, value, err)
	}
	return value
}

// simulator runs a simulator command that has to succeed.
func simulator(t *testing.T, args ...string) string {
	t.Helper()
	out, err := axe(t, append([]string{"preview", "simulator"}, args...)...)
	if err != nil {
		t.Errorf("%q: %v", args, err)
	}
	return out
}

func TestSimulatorList(t *testing.T) {
	useSimulators(t, "A", "B")
	simulator(t, "default", "B")
	want := []string{
		"UDID|NAME|RUNTIME|STATE",
		"A|axe iPhone 16 Pro (1)|iOS 18.2|Shutdown",
		"*|B|axe iPhone 16 Pro (2)|iOS 18.2|Shutdown",
	}
	if got := rows(simulator(t, "list")); !slices.Equal(got, want) {
		t.Errorf("list = %q, want %q", got, want)
	}
	managed := decodeJSON[[]platform.ManagedSimulator](t, simulator(t, "list", "--json"))
	if len(managed) != 2 || managed[0].UDID != "A" || managed[0].IsDefault || !managed[1].IsDefault {
		t.Errorf("list --json = %+v", managed)
	}

	useSimulators(t)
	if out := simulator(t, "list"); !strings.Contains(out, "simulator add") {
		t.Errorf("empty list = %q, want what to do", out)
	}
	if out := simulator(t, "list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("empty list --json = %q, want []", out)
	}
}

func TestSimulatorList_Available(t *testing.T) {
	simctl := useSimulators(t)
	want := []string{
		"DEVICE TYPE|IDENTIFIER|RUNTIMES",
		"iPhone 16 Pro|" + phoneType + "|iOS 18.2, iOS 26.0, iOS 26.1, ... (+1)",
	}
	if got := rows(simulator(t, "list", "--available")); !slices.Equal(got, want) {
		t.Errorf("list = %q, want %q", got, want)
	}
	types := decodeJSON[[]platform.AvailableDeviceType](t, simulator(t, "list", "--available", "--json"))
	if len(types) != 1 || types[0].Identifier != phoneType || len(types[0].Runtimes) != 4 {
		t.Errorf("list --json = %+v", types)
	}

	simctl.noDeviceTypes = true
	if out := simulator(t, "list", "--available"); !strings.Contains(out, "No available device types") {
		t.Errorf("empty list = %q", out)
	}
	if out := simulator(t, "list", "--available", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("empty list --json = %q, want []", out)
	}
}

func TestSimulatorAddAndRemove(t *testing.T) {
	simctl := useSimulators(t, "A")
	add := []string{"add", "--device-type", phoneType, "--runtime", runtimeID}
	if out := simulator(t, add...); !strings.Contains(out, "axe iPhone 16 Pro (2)") || !strings.Contains(out, "NEW-2") || strings.Contains(out, "default") {
		t.Errorf("add = %q", out)
	}
	if out := simulator(t, "default"); !strings.Contains(out, "No default") {
		t.Errorf("default after add = %q, want none", out)
	}
	if out := simulator(t, append(add, "--set-default")...); !strings.Contains(out, "NEW-3") || !strings.Contains(out, "default") {
		t.Errorf("add --set-default = %q", out)
	}
	if out := simulator(t, "default"); !strings.Contains(out, "NEW-3") {
		t.Errorf("default after add --set-default = %q", out)
	}
	added := decodeJSON[platform.ManagedSimulator](t, simulator(t, append(add, "--json")...))
	if added.UDID != "NEW-4" || added.RuntimeID != runtimeID || added.IsDefault {
		t.Errorf("add --json = %+v", added)
	}

	if out := simulator(t, "remove", "NEW-3"); !strings.Contains(out, "NEW-3") {
		t.Errorf("remove = %q", out)
	}
	if slices.ContainsFunc(simctl.simulators, func(d platform.SimDevice) bool { return d.UDID == "NEW-3" }) || len(simctl.simulators) != 3 {
		t.Errorf("simulators after remove = %+v", simctl.simulators)
	}
	if out := simulator(t, "default"); !strings.Contains(out, "No default") {
		t.Errorf("default after it was removed = %q", out)
	}
}

func TestSimulatorDefault(t *testing.T) {
	simctl := useSimulators(t, "A", "B")
	if out := simulator(t, "default", "B"); !strings.Contains(out, "axe iPhone 16 Pro (2) (B)") {
		t.Errorf("set = %q", out)
	}
	if out := simulator(t, "default"); out != "axe iPhone 16 Pro (2) (B)\n" {
		t.Errorf("get = %q", out)
	}
	if got := decodeJSON[platform.ManagedSimulator](t, simulator(t, "default", "--json")); got.UDID != "B" || !got.IsDefault {
		t.Errorf("get --json = %+v", got)
	}
	if got := decodeJSON[platform.ManagedSimulator](t, simulator(t, "default", "B", "--json")); got.UDID != "B" || !got.IsDefault {
		t.Errorf("set --json = %+v", got)
	}
	if _, err := axe(t, "preview", "simulator", "default", "C"); err == nil {
		t.Error("an unknown simulator can be the default")
	}
	if out := simulator(t, "default"); !strings.Contains(out, "(B)") {
		t.Errorf("get after an error = %q, want B as before", out)
	}
	for _, args := range [][]string{{"--clear", "A"}, {"B", "--clear"}} {
		_, err := axe(t, append([]string{"preview", "simulator", "default"}, args...)...)
		assertError(t, err, "--clear cannot be used with a UDID")
		if out := simulator(t, "default"); !strings.Contains(out, "(B)") {
			t.Errorf("get after %q = %q, want B as before", args, out)
		}
	}

	simctl.simulators = nil // deleted without axe
	if out := simulator(t, "default"); !strings.HasPrefix(out, "B (not found") {
		t.Errorf("get without the simulator = %q", out)
	}
	if got := decodeJSON[map[string]string](t, simulator(t, "default", "--json")); got["udid"] != "B" {
		t.Errorf("get --json without the simulator = %v", got)
	}

	if out := simulator(t, "default", "--clear", "--json"); strings.TrimSpace(out) != "null" {
		t.Errorf("--clear --json = %q, want null", out)
	}
	if out := simulator(t, "default"); !strings.Contains(out, "No default") {
		t.Errorf("get after --clear = %q", out)
	}
	if out := simulator(t, "default", "--json"); strings.TrimSpace(out) != "null" {
		t.Errorf("get --json without a default = %q, want null", out)
	}
}

func TestSimulatorCommandsReportErrors(t *testing.T) {
	for _, tt := range []struct {
		wantErr string
		args    []string
	}{
		{"invalid runtime", []string{"add", "--device-type", phoneType, "--runtime", "iOS 18"}},
		{"C not found", []string{"remove", "C"}},
		{"accepts 1 arg", []string{"remove"}},
		{"unknown command", []string{"list", "A"}},
		{"accepts at most 1 arg", []string{"default", "A", "B"}},
	} {
		useSimulators(t, "A")
		out, err := axe(t, append([]string{"preview", "simulator"}, tt.args...)...)
		assertError(t, err, tt.wantErr)
		if out != "" {
			t.Errorf("%q prints %q", tt.args, out)
		}
	}
}

// A simulator that is taken again in the meantime has no record of its idle time.
func TestSimulatorExpire_LeavesASimulatorInUse(t *testing.T) {
	useSimulators(t, "A") // fails on any other simctl command
	simulator(t, "expire", "A")
}
