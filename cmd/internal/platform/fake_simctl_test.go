package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
)

const (
	testDeviceType  = "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro"
	testRuntime     = "com.apple.CoreSimulator.SimRuntime.iOS-18-2"
	otherDeviceType = "com.apple.CoreSimulator.SimDeviceType.iPad-Air-M2"
	otherRuntime    = "com.apple.CoreSimulator.SimRuntime.iOS-17-0"
)

var errSimctl = errors.New("simctl failed")

// fakeSimctl keeps the simulators of one device set and of Xcode's own set in memory. Like
// simctl, it rejects a device set that does not exist and simulators that are not in the set.
type fakeSimctl struct {
	setPath string

	mu                    sync.Mutex
	devices               []simDevice
	xcodeDevices          []simDevice
	runtimes, deviceTypes string          // JSON
	fail                  map[string]bool // "Method" or "Method UDID"

	// after is what other processes do when a method has returned.
	after map[string]func(udid string)
}

// newFakeSimctl returns a fake for a device set that exists and has the given simulators.
func newFakeSimctl(t *testing.T, devices ...simDevice) *fakeSimctl {
	t.Helper()
	return &fakeSimctl{setPath: t.TempDir(), devices: devices, fail: map[string]bool{}}
}

// newFakeSimctlInHome is for functions that use the device set of axe in the home directory,
// which is an empty one for the rest of the test. The device set does not exist yet.
func newFakeSimctlInHome(t *testing.T, devices ...simDevice) *fakeSimctl {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	setPath, err := AxeDeviceSetPath()
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) > 0 {
		if err := os.MkdirAll(setPath, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &fakeSimctl{setPath: setPath, devices: devices, fail: map[string]bool{}}
}

// device returns a simulator like those that DevicePool creates.
func device(udid, state string) simDevice {
	return simDevice{
		Name: "axe iPhone 16 Pro (1)", UDID: udid, State: state,
		DeviceTypeIdentifier: testDeviceType, RuntimeID: testRuntime,
	}
}

func named(d simDevice, name string) simDevice {
	d.Name = name
	return d
}

func (f *fakeSimctl) check(method, setPath, udid string) error {
	if f.fail[method] || f.fail[method+" "+udid] {
		return errSimctl
	}
	if setPath != f.setPath {
		return fmt.Errorf("device set %q, want %q", setPath, f.setPath)
	}
	if _, err := os.Stat(setPath); err != nil {
		return err
	}
	if udid != "" && f.index(udid) < 0 {
		return fmt.Errorf("invalid device: %s", udid)
	}
	return nil
}

func (f *fakeSimctl) others(method, udid string) {
	if act := f.after[method]; act != nil {
		act(udid)
	}
}

func (f *fakeSimctl) index(udid string) int {
	return slices.IndexFunc(f.devices, func(d simDevice) bool { return d.UDID == udid })
}

func (f *fakeSimctl) add(prefix, name, deviceType, runtime string) string {
	udid := fmt.Sprintf("%s-%d", prefix, len(f.devices))
	f.devices = append(f.devices, simDevice{
		Name: name, UDID: udid, State: stateShutdown, DeviceTypeIdentifier: deviceType, RuntimeID: runtime,
	})
	return udid
}

func (f *fakeSimctl) ListDevices(_ context.Context, setPath string) ([]simDevice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("ListDevices", setPath, ""); err != nil {
		return nil, err
	}
	defer f.others("ListDevices", "")
	return slices.Clone(f.devices), nil
}

func (f *fakeSimctl) Clone(_ context.Context, sourceUDID, name, setPath string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("Clone", setPath, sourceUDID); err != nil {
		return "", err
	}
	source := f.devices[f.index(sourceUDID)]
	udid := f.add("CLONE", name, source.DeviceTypeIdentifier, source.RuntimeID)
	f.others("Clone", udid)
	return udid, nil
}

func (f *fakeSimctl) Create(_ context.Context, name, deviceType, runtime, setPath string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("Create", setPath, ""); err != nil {
		return "", err
	}
	udid := f.add("NEW", name, deviceType, runtime)
	f.others("Create", udid)
	return udid, nil
}

func (f *fakeSimctl) Shutdown(_ context.Context, udid, setPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("Shutdown", setPath, udid); err != nil {
		return err
	}
	f.devices[f.index(udid)].State = stateShutdown
	return nil
}

func (f *fakeSimctl) Delete(_ context.Context, udid, setPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("Delete", setPath, udid); err != nil {
		return err
	}
	f.devices = slices.Delete(f.devices, f.index(udid), f.index(udid)+1)
	f.others("Delete", udid)
	return nil
}

func (f *fakeSimctl) Boot(context.Context, string) error { return nil }

func (f *fakeSimctl) ListAllDevices(context.Context, bool) ([]byte, error) {
	if f.fail["ListAllDevices"] {
		return nil, errSimctl
	}
	byRuntime := map[string][]simDevice{}
	for _, d := range f.xcodeDevices {
		byRuntime[d.RuntimeID] = append(byRuntime[d.RuntimeID], d)
	}
	return json.Marshal(map[string]any{"devices": byRuntime})
}

func (f *fakeSimctl) ListRuntimes(context.Context) ([]byte, error) {
	if f.fail["ListRuntimes"] {
		return nil, errSimctl
	}
	return []byte(f.runtimes), nil
}

func (f *fakeSimctl) ListDeviceTypes(context.Context) ([]byte, error) {
	if f.fail["ListDeviceTypes"] {
		return nil, errSimctl
	}
	return []byte(f.deviceTypes), nil
}

func (f *fakeSimctl) setState(udid, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices[f.index(udid)].State = state
}

// wantStates compares the states of all simulators in the set.
func (f *fakeSimctl) wantStates(t *testing.T, want map[string]string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	got := map[string]string{}
	for _, d := range f.devices {
		got[d.UDID] = d.State
	}
	if !maps.Equal(got, want) {
		t.Errorf("simulators = %v, want %v", got, want)
	}
}

// lockElsewhere holds the lock of a simulator as another axe process does.
func lockElsewhere(t *testing.T, setPath, udid string) (unlock func()) {
	t.Helper()
	other := NewDeviceLocks(setPath)
	if err := other.Lock(udid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Unlock(udid) })
	return func() { other.Unlock(udid) }
}

// wantLocked checks what other axe processes see.
func wantLocked(t *testing.T, setPath string, want map[string]bool) {
	t.Helper()
	for udid, locked := range want {
		if got := NewDeviceLocks(setPath).IsHeld(udid); got != locked {
			t.Errorf("%s is locked: %v, want %v", udid, got, locked)
		}
	}
}
