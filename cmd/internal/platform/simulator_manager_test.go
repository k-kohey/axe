package platform

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func newTestStore(t *testing.T, defaultUDID string) *ConfigStore {
	t.Helper()
	store := NewConfigStoreWithPath(filepath.Join(t.TempDir(), "config.json"))
	if defaultUDID != "" {
		if err := store.SetDefault(defaultUDID); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func wantDefault(t *testing.T, store *ConfigStore, want string) {
	t.Helper()
	if got, err := store.GetDefault(); err != nil || got != want {
		t.Errorf("default = %q, %v, want %q", got, err, want)
	}
}

func TestListManaged(t *testing.T) {
	other := device("B", stateBooted)
	other.RuntimeID = "com.apple.CoreSimulator.SimRuntime.tvOS-17-0-1"
	simctl := newFakeSimctlInHome(t, device("A", stateShutdown), other)

	got, err := ListManaged(simctl, newTestStore(t, "A"))
	want := []ManagedSimulator{
		{UDID: "A", Name: "axe iPhone 16 Pro (1)", Runtime: "iOS 18.2", RuntimeID: testRuntime, State: stateShutdown, IsDefault: true},
		{UDID: "B", Name: "axe iPhone 16 Pro (1)", Runtime: "tvOS 17.0.1", RuntimeID: other.RuntimeID, State: stateBooted},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ListManaged() = %+v, %v, want %+v", got, err, want)
	}
}

func TestListManaged_FirstUseOfAxe(t *testing.T) {
	simctl := newFakeSimctlInHome(t)
	if got, err := ListManaged(simctl, newTestStore(t, "")); err != nil || len(got) != 0 {
		t.Errorf("ListManaged() = %+v, %v, want nothing", got, err)
	}
}

// An empty list would say that the simulators are gone.
func TestListManaged_SimctlFails(t *testing.T) {
	simctl := newFakeSimctlInHome(t, device("A", stateShutdown))
	simctl.fail["ListDevices"] = true
	store := newTestStore(t, "")
	if got, err := ListManaged(simctl, store); !errors.Is(err, errSimctl) {
		t.Errorf("ListManaged() = %+v, %v, want the error of simctl", got, err)
	}
	if got, err := Add(simctl, testDeviceType, testRuntime, false, store); !errors.Is(err, errSimctl) {
		t.Errorf("Add() = %+v, %v, want the error of simctl", got, err)
	}
}

func TestListAvailable(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t)
	simctl.runtimes = `{"runtimes": [
		{"identifier": "iOS-18", "name": "iOS 18.2", "supportedDeviceTypes": [{"identifier": "phone"}, {"identifier": "pad"}]},
		{"identifier": "iOS-26", "name": "iOS 26.0", "supportedDeviceTypes": [{"identifier": "phone"}]}
	]}`
	simctl.deviceTypes = `{"devicetypes": [
		{"identifier": "phone", "name": "iPhone 16 Pro"},
		{"identifier": "pad", "name": "iPad Air"},
		{"identifier": "tv", "name": "Apple TV without a runtime"}
	]}`
	ios18, ios26 := AvailableRuntime{"iOS-18", "iOS 18.2"}, AvailableRuntime{"iOS-26", "iOS 26.0"}
	want := []AvailableDeviceType{
		{Identifier: "phone", Name: "iPhone 16 Pro", Runtimes: []AvailableRuntime{ios18, ios26}},
		{Identifier: "pad", Name: "iPad Air", Runtimes: []AvailableRuntime{ios18}},
	}
	if got, err := ListAvailable(simctl); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ListAvailable() = %+v, %v, want %+v", got, err, want)
	}

	for name, breakIt := range map[string]func(*fakeSimctl){
		"runtimes fail":           func(s *fakeSimctl) { s.fail["ListRuntimes"] = true },
		"device types fail":       func(s *fakeSimctl) { s.fail["ListDeviceTypes"] = true },
		"runtimes are broken":     func(s *fakeSimctl) { s.runtimes = "{not json" },
		"device types are broken": func(s *fakeSimctl) { s.deviceTypes = "{not json" },
	} {
		broken := newFakeSimctl(t)
		broken.runtimes, broken.deviceTypes = simctl.runtimes, simctl.deviceTypes
		breakIt(broken)
		if got, err := ListAvailable(broken); err == nil {
			t.Errorf("%s: ListAvailable() = %+v, want an error", name, got)
		}
	}
}

func TestAdd(t *testing.T) {
	const deviceTypes = `{"devicetypes": [
		{"identifier": "other", "name": "iPhone 3GS"},
		{"identifier": "` + testDeviceType + `", "name": "iPhone 16 Pro"},
		{"identifier": "com.apple.CoreSimulator.SimDeviceType.iPad-Pro-11-inch-M4-8GB", "name": "iPad Pro 11-inch (M4)"}
	]}`
	const iPad = "com.apple.CoreSimulator.SimDeviceType.iPad-Pro-11-inch-M4-8GB"
	tests := []struct {
		name       string
		existing   []string
		deviceType string
		fail       string
		want       string
	}{
		{"first use of axe", nil, testDeviceType, "", "axe iPhone 16 Pro (1)"},
		{"second of its type", []string{"axe iPhone 16 Pro (1)"}, testDeviceType, "", "axe iPhone 16 Pro (2)"},
		{"after a deleted one", []string{"axe iPhone 16 Pro (1)", "axe iPhone 16 Pro (10)", "axe iPhone 16 Pro (3)"}, testDeviceType, "", "axe iPhone 16 Pro (11)"},
		{"other types", []string{"axe iPhone 16 (4)", "axe iPhone 16 Pro Max (5)", "iPhone 16 Pro (6)"}, testDeviceType, "", "axe iPhone 16 Pro (1)"},
		{"without a number", []string{"axe iPhone 16 Pro", "axe iPhone 16 Pro (mine)"}, testDeviceType, "", "axe iPhone 16 Pro (1)"},
		{"name from simctl", nil, iPad, "", "axe iPad Pro 11-inch (M4) (1)"},
		{"name unknown", nil, iPad, "ListDeviceTypes", "axe iPad Pro 11 inch M4 8GB (1)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var devices []simDevice
			for _, name := range tt.existing {
				devices = append(devices, named(device("OLD", stateShutdown), name))
			}
			simctl := newFakeSimctlInHome(t, devices...)
			simctl.deviceTypes = deviceTypes
			simctl.fail[tt.fail] = true

			got, err := Add(simctl, tt.deviceType, testRuntime, false, newTestStore(t, ""))
			if err != nil {
				t.Fatal(err)
			}
			created := simctl.devices[len(simctl.devices)-1]
			want := ManagedSimulator{UDID: created.UDID, Name: tt.want, Runtime: "iOS 18.2", RuntimeID: testRuntime, State: stateShutdown}
			if got != want {
				t.Errorf("Add() = %+v, want %+v", got, want)
			}
			if created.Name != tt.want || created.DeviceTypeIdentifier != tt.deviceType || created.RuntimeID != testRuntime {
				t.Errorf("created %+v", created)
			}
		})
	}
}

func TestAdd_Default(t *testing.T) {
	simctl := newFakeSimctlInHome(t)
	store := newTestStore(t, "OLD")
	for _, tt := range []struct {
		setDefault bool
		want       string
	}{{false, "OLD"}, {true, "NEW-1"}} {
		added, err := Add(simctl, testDeviceType, testRuntime, tt.setDefault, store)
		if err != nil {
			t.Fatal(err)
		}
		if added.IsDefault != tt.setDefault {
			t.Errorf("setDefault %v: IsDefault = %v", tt.setDefault, added.IsDefault)
		}
		wantDefault(t, store, tt.want)
	}

	simctl.fail["Create"] = true
	if _, err := Add(simctl, testDeviceType, testRuntime, true, store); !errors.Is(err, errSimctl) {
		t.Errorf("error = %v, want that of simctl", err)
	}
	wantDefault(t, store, "NEW-1")
}

func TestRemove(t *testing.T) {
	tests := []struct {
		name        string
		state       string
		locked      bool
		fail        string
		defaultUDID string
		wantErr     bool
		wantDefault string
	}{
		{name: "shut down", state: stateShutdown, defaultUDID: "OTHER", wantDefault: "OTHER"},
		{name: "default", state: stateShutdown, defaultUDID: "A"},
		{name: "left running", state: stateBooted},
		{name: "in use", state: stateBooted, locked: true, defaultUDID: "A", wantErr: true, wantDefault: "A"},
		{name: "in use, but not booted yet", state: stateShutdown, locked: true, wantErr: true},
		{name: "deleting fails", state: stateShutdown, fail: "Delete", defaultUDID: "A", wantErr: true, wantDefault: "A"},
		{name: "shutdown fails", state: stateBooted, fail: "Shutdown", wantErr: true},
		{name: "list fails", state: stateShutdown, fail: "ListDevices", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			simctl := newFakeSimctlInHome(t, device("OTHER", stateBooted), device("A", tt.state))
			simctl.fail[tt.fail] = true
			if tt.locked {
				lockElsewhere(t, simctl.setPath, "A")
			}
			store := newTestStore(t, tt.defaultUDID)

			if err := Remove(simctl, "A", store); (err != nil) != tt.wantErr {
				t.Errorf("Remove() = %v, want an error: %v", err, tt.wantErr)
			}
			want := map[string]string{"OTHER": stateBooted}
			if tt.wantErr {
				want["A"] = tt.state
			}
			simctl.wantStates(t, want)
			wantDefault(t, store, tt.wantDefault)
			wantLocked(t, simctl.setPath, map[string]bool{"A": tt.locked})
		})
	}
}

func TestRemove_LeavesNoFiles(t *testing.T) {
	simctl := newFakeSimctlInHome(t, device("A", stateBooted))
	grantLease(t, simctl.setPath, "A", idleTime)
	writeLastUsed(t, simctl.setPath, "A", 0)
	if err := Remove(simctl, "A", newTestStore(t, "")); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(simctl.setPath); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

func TestRemove_NotInTheSet(t *testing.T) {
	simctl := newFakeSimctlInHome(t, device("A", stateShutdown))
	if err := Remove(simctl, "MISSING", newTestStore(t, "")); err == nil {
		t.Error("no error for a simulator that does not exist")
	}
	simctl.wantStates(t, map[string]string{"A": stateShutdown})
}
