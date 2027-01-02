package platform

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestResolveSimulator(t *testing.T) {
	t.Parallel()
	for flag, want := range map[string]string{"ABCD-1234": "ABCD-1234", "": "booted"} {
		if got := ResolveSimulator(flag); got != want {
			t.Errorf("ResolveSimulator(%q) = %q, want %q", flag, got, want)
		}
	}
}

func TestAxeDeviceSetPath(t *testing.T) {
	t.Setenv("HOME", "/Users/hoge")
	// Another path would lose the simulators of everyone who updates axe.
	const want = "/Users/hoge/Library/Developer/axe/Simulator Devices"
	if got, err := AxeDeviceSetPath(); err != nil || got != want {
		t.Errorf("AxeDeviceSetPath() = %q, %v, want %q", got, err, want)
	}
}

func iPhone(name, udid, version string) simDevice {
	return simDevice{
		Name: name, UDID: udid, State: stateShutdown,
		DeviceTypeIdentifier: "type of " + name,
		RuntimeID:            "com.apple.CoreSimulator.SimRuntime." + version,
	}
}

func TestResolveAxeSimulator(t *testing.T) {
	shutdown := []simDevice{device("A", stateShutdown), device("B", stateShutdown)}
	xcode := []simDevice{iPhone("iPhone 16 Pro", "XCODE-1", "iOS-18-2")}
	tests := []struct {
		name         string
		devices      []simDevice
		locked       []string
		defaultUDID  string
		preferred    string
		want         string
		wantExternal bool
		fail         string
		wantErr      bool
	}{
		{name: "--device", devices: shutdown, preferred: "B", defaultUDID: "A", want: "B"},
		{name: "--device is in use", devices: shutdown, preferred: "B", locked: []string{"B"}, want: "B"}, // the session waits or fails
		{name: "--device of Xcode", devices: shutdown, preferred: "XCODE-1", want: "XCODE-1", wantExternal: true},
		{name: "--device does not exist", devices: shutdown, preferred: "MISSING", wantErr: true},
		{name: "first one", devices: shutdown, want: "A"},
		{name: "first one that is not in use", devices: shutdown, locked: []string{"A"}, want: "B"},
		{name: "one that a crashed axe left running", devices: []simDevice{device("A", stateBooted), device("B", stateShutdown)}, want: "A"},
		{
			name:    "one that another process is shutting down",
			devices: []simDevice{device("A", stateShuttingDown), device("B", stateShutdown)}, locked: []string{"A"}, want: "A",
		},
		{name: "default", devices: shutdown, defaultUDID: "B", want: "B"},
		{name: "default is in use", devices: shutdown, defaultUDID: "B", locked: []string{"B"}, want: "A"},
		{name: "default was deleted", devices: shutdown, defaultUDID: "MISSING", want: "A"},
		{name: "first use of axe", want: "NEW-0"},
		{name: "all in use", devices: shutdown, locked: []string{"A", "B"}, want: "NEW-2"},
		{name: "all in use, and creating fails", devices: shutdown, locked: []string{"A", "B"}, fail: "Create", wantErr: true},
		{name: "all in use, and no iPhone is known", devices: shutdown, locked: []string{"A", "B"}, fail: "ListAllDevices", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			simctl := newFakeSimctlInHome(t, tt.devices...)
			simctl.xcodeDevices = xcode
			simctl.fail[tt.fail] = true
			for _, udid := range tt.locked {
				lockElsewhere(t, simctl.setPath, udid)
			}
			if tt.defaultUDID != "" {
				store, err := NewConfigStore()
				if err != nil {
					t.Fatal(err)
				}
				if err := store.SetDefault(tt.defaultUDID); err != nil {
					t.Fatal(err)
				}
			}

			udid, setPath, isExternal, err := ResolveAxeSimulator(t.Context(), simctl, tt.preferred)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ResolveAxeSimulator() = %q, want an error", udid)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantSet := simctl.setPath
			if tt.wantExternal {
				wantSet = ""
			}
			if udid != tt.want || setPath != wantSet || isExternal != tt.wantExternal {
				t.Errorf("ResolveAxeSimulator() = %q, %q, %v, want %q, %q, %v", udid, setPath, isExternal, tt.want, wantSet, tt.wantExternal)
			}
		})
	}
}

func TestResolveAxeSimulator_ListFails(t *testing.T) {
	simctl := newFakeSimctlInHome(t, device("A", stateShutdown))
	simctl.xcodeDevices = []simDevice{iPhone("iPhone 16 Pro", "XCODE-1", "iOS-18-2")}
	simctl.fail["ListDevices"] = true
	for _, preferred := range []string{"", "A"} {
		if udid, _, _, err := ResolveAxeSimulator(t.Context(), simctl, preferred); !errors.Is(err, errSimctl) {
			t.Errorf("with %q: %q, %v, want the error of simctl", preferred, udid, err)
		}
	}
	if len(simctl.devices) != 1 {
		t.Errorf("created another simulator: %+v", simctl.devices)
	}
	if udid, _, _, err := ResolveAxeSimulator(t.Context(), simctl, "XCODE-1"); err != nil || udid != "XCODE-1" {
		t.Errorf("for a simulator of Xcode: %q, %v", udid, err)
	}

	simctl.fail = map[string]bool{"ListAllDevices": true}
	if udid, _, _, err := ResolveAxeSimulator(t.Context(), simctl, "XCODE-1"); !errors.Is(err, errSimctl) {
		t.Errorf("if the set of Xcode cannot be listed: %q, %v, want the error of simctl", udid, err)
	}
}

func TestResolveAxeSimulator_CreatesTheLatestIPhone(t *testing.T) {
	simctl := newFakeSimctlInHome(t)
	simctl.xcodeDevices = []simDevice{iPhone("iPhone 16 Pro", "XCODE-1", "iOS-18-2")}
	for i, name := range []string{"axe iPhone 16 Pro (1)", "axe iPhone 16 Pro (2)"} {
		udid, _, _, err := ResolveAxeSimulator(t.Context(), simctl, "")
		if err != nil {
			t.Fatal(err)
		}
		want := iPhone(name, udid, "iOS-18-2")
		want.DeviceTypeIdentifier = "type of iPhone 16 Pro"
		if got := simctl.devices[i]; got != want {
			t.Errorf("created %+v, want %+v", got, want)
		}
		lockElsewhere(t, simctl.setPath, udid) // so that the next one needs another
	}
}

// Otherwise the device type of the preview would depend on what ran before.
func TestResolveAxeSimulator_IgnoresTheIdleTime(t *testing.T) {
	simctl := newFakeSimctlInHome(t, device("A", stateBooted), device("B", stateShutdown))
	for _, remaining := range []time.Duration{time.Minute, -time.Minute} {
		grantLease(t, simctl.setPath, "A", remaining)
		if udid, _, _, err := ResolveAxeSimulator(t.Context(), simctl, ""); err != nil || udid != "A" {
			t.Errorf("with %v left: %q, %v, want A", remaining, udid, err)
		}
	}
}

func TestChooseDevice(t *testing.T) {
	phone, old := iPhone("iPhone 17 Pro", "PHONE", "iOS-26-2"), iPhone("iPhone 15", "OLD", "iOS-17-0")
	inAxe := device("AXE", stateShutdown)
	inAxe.RuntimeID = testRuntime
	for name, tt := range map[string]struct {
		preferred, byDefault string
		inUse                string
		fail                 string
		want                 simDevice
		wantAny              bool // simulator like want
		wantErr              string
	}{
		"the latest iPhone":            {want: phone, wantAny: true},
		"the default simulator":        {byDefault: "AXE", want: inAxe},
		"a default that is in use":     {byDefault: "AXE", inUse: "AXE", want: inAxe, wantAny: true},
		"a default that is gone":       {byDefault: "GONE", want: phone, wantAny: true},
		"a named one of Xcode":         {preferred: "OLD", byDefault: "AXE", want: old},
		"a named one of axe":           {preferred: "AXE", want: inAxe},
		"a named one that is gone":     {preferred: "GONE", wantErr: "GONE not found"},
		"a set that cannot be listed":  {preferred: "AXE", fail: "ListDevices", wantErr: errSimctl.Error()},
		"Xcode's one despite that":     {preferred: "OLD", fail: "ListDevices", want: old},
		"no simctl for the latest one": {fail: "ListAllDevices", wantErr: errSimctl.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			simctl := newFakeSimctlInHome(t, inAxe)
			simctl.xcodeDevices = []simDevice{old, phone}
			simctl.fail[tt.fail] = true
			if tt.byDefault != "" {
				store, err := NewConfigStore()
				if err != nil {
					t.Fatal(err)
				}
				if err := store.SetDefault(tt.byDefault); err != nil {
					t.Fatal(err)
				}
			}
			if tt.inUse != "" {
				lockElsewhere(t, simctl.setPath, tt.inUse)
			}
			got, err := ChooseDevice(t.Context(), simctl, tt.preferred)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want %s", err, tt.wantErr)
				}
				return
			}
			want := DeviceChoice{DeviceType: tt.want.DeviceTypeIdentifier, Runtime: tt.want.RuntimeID}
			if !tt.wantAny {
				want.UDID, want.IsDefault = tt.want.UDID, tt.preferred == ""
			}
			if err != nil || got != want {
				t.Errorf("ChooseDevice() = %+v, %v, want %+v", got, err, want)
			}
			if len(simctl.devices) != 1 {
				t.Errorf("created another simulator: %+v", simctl.devices)
			}
		})
	}
}

func TestFindDefaultDeviceSpec(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		devices []simDevice
		want    string // UDID
	}{
		{"latest major version", []simDevice{iPhone("iPhone 9", "OLD", "iOS-9-3"), iPhone("iPhone 17", "NEW", "iOS-26-0")}, "NEW"},
		{"latest minor version", []simDevice{iPhone("iPhone 17", "OLD", "iOS-26-2"), iPhone("iPhone 16", "NEW", "iOS-26-10")}, "NEW"},
		{"latest patch version", []simDevice{iPhone("iPhone 17", "OLD", "iOS-26-2"), iPhone("iPhone 16", "NEW", "iOS-26-2-1")}, "NEW"},
		{"major before minor", []simDevice{iPhone("iPhone 17", "OLD", "iOS-18-6"), iPhone("iPhone 16", "NEW", "iOS-26-0")}, "NEW"},
		{"the better of two", []simDevice{iPhone("iPhone 16", "PLAIN", "iOS-18-2"), iPhone("iPhone 16 Pro", "PRO", "iOS-18-2")}, "PRO"},
		{"in any order", []simDevice{iPhone("iPhone 16 Pro", "PRO", "iOS-18-2"), iPhone("iPhone 16", "PLAIN", "iOS-18-2")}, "PRO"},
		{"only an iPhone with iOS", []simDevice{
			iPhone("iPad Air", "IPAD", "iOS-26-0"), iPhone("Apple TV", "TV", "tvOS-26-0"),
			iPhone("iPhone of a Vision", "VISION", "xrOS-26-0"), iPhone("iPhone 15", "PHONE", "iOS-17-0"),
		}, "PHONE"},
		{"no iPhone", []simDevice{iPhone("iPad Air", "IPAD", "iOS-26-0")}, ""},
		{"no device", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t)
			simctl.xcodeDevices = tt.devices
			var want simDevice
			for _, d := range tt.devices {
				if d.UDID == tt.want {
					want = d
				}
			}
			for range 10 { // the order of the runtimes is random
				deviceType, runtime, err := FindDefaultDeviceSpec(t.Context(), simctl)
				if (err != nil) != (tt.want == "") {
					t.Fatalf("error = %v", err)
				}
				if deviceType != want.DeviceTypeIdentifier || runtime != want.RuntimeID {
					t.Fatalf("FindDefaultDeviceSpec() = %q, %q, want %q, %q", deviceType, runtime, want.DeviceTypeIdentifier, want.RuntimeID)
				}
			}
		})
	}

	simctl := newFakeSimctl(t)
	simctl.fail["ListAllDevices"] = true
	if _, _, err := FindDefaultDeviceSpec(t.Context(), simctl); !errors.Is(err, errSimctl) {
		t.Errorf("error = %v, want that of simctl", err)
	}
}

// Among the iPhones with the latest iOS, the last name in the alphabet wins. That is fine for
// "iPhone 16" and "iPhone 16 Pro", but "iPhone SE" and "iPhone Air" beat all numbers, and "iPhone 9"
// beats "iPhone 16". On a Mac with an iPhone SE, previews without --device are small, and adding
// one in Xcode changes them. Right would be an order by generation, for example the one in which
// simctl lists the device types, but that changes the pictures of everyone who relies on the
// default. Turn this test around when it is fixed.
func TestKnownBug_LatestIPhoneIsTheLastInTheAlphabet(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t)
	simctl.xcodeDevices = []simDevice{
		iPhone("iPhone 16 Pro", "PRO", "iOS-18-2"), iPhone("iPhone SE (3rd generation)", "SE", "iOS-18-2"),
	}
	if got, _, err := FindDefaultDeviceSpec(t.Context(), simctl); err != nil || got != "type of iPhone SE (3rd generation)" {
		t.Errorf("FindDefaultDeviceSpec() = %q, %v", got, err)
	}
}

func TestParseDevicesJSON(t *testing.T) {
	t.Parallel()
	got, err := parseDevicesJSON([]byte(`{"devices": {
		"runtime-2": [
			{"name": "axe Hoge (2)", "udid": "B", "state": "Booted", "deviceTypeIdentifier": "type"},
			{"name": "axe Hoge (1)", "udid": "A", "state": "Shutdown", "deviceTypeIdentifier": "type"}
		],
		"runtime-1": [{"name": "axe Hoge (3)", "udid": "C", "state": "Shutdown", "deviceTypeIdentifier": "type"}]
	}}`))
	want := []simDevice{
		{Name: "axe Hoge (1)", UDID: "A", State: "Shutdown", DeviceTypeIdentifier: "type", RuntimeID: "runtime-2"},
		{Name: "axe Hoge (2)", UDID: "B", State: "Booted", DeviceTypeIdentifier: "type", RuntimeID: "runtime-2"},
		{Name: "axe Hoge (3)", UDID: "C", State: "Shutdown", DeviceTypeIdentifier: "type", RuntimeID: "runtime-1"},
	}
	if err != nil || len(got) != len(want) {
		t.Fatalf("parseDevicesJSON() = %+v, %v", got, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("device %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// The first simulator of the list is the default of axe preview, so that it must not change.
	for range 20 {
		got, err := parseDevicesJSON([]byte(`{"devices": {
			"runtime-2": [{"name": "axe Hoge (1)", "udid": "C"}],
			"runtime-1": [{"name": "axe Hoge (1)", "udid": "B"}, {"name": "axe Hoge (1)", "udid": "A"}]
		}}`))
		if err != nil || len(got) != 3 || got[0].UDID != "A" || got[1].UDID != "B" || got[2].UDID != "C" {
			t.Fatalf("with equal names: %+v, %v, want A, B, C", got, err)
		}
	}

	if _, err := parseDevicesJSON([]byte("{not json")); err == nil {
		t.Error("no error for output that is not JSON")
	}
}
