package platform

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"howett.net/plist"
)

type fakeProcessLister struct {
	output string
	err    error
}

func (f fakeProcessLister) ListProcesses() (string, error) { return f.output, f.err }

func TestDetectXcodeProject(t *testing.T) {
	tests := []struct {
		name                       string
		files                      []string
		wantProject, wantWorkspace string
	}{
		{"nothing", nil, "", ""},
		{"project", []string{"App.xcodeproj"}, "App.xcodeproj", ""},
		{"workspace", []string{"App.xcworkspace"}, "", "App.xcworkspace"},
		{"workspace before project", []string{"App.xcodeproj", "App.xcworkspace"}, "", "App.xcworkspace"},
		{"workspace before projects", []string{"A.xcodeproj", "B.xcodeproj", "App.xcworkspace"}, "", "App.xcworkspace"},
		{"two projects", []string{"A.xcodeproj", "B.xcodeproj"}, "", ""},
		{"two workspaces", []string{"A.xcworkspace", "B.xcworkspace"}, "", ""},
		{"two workspaces and a project", []string{"A.xcworkspace", "B.xcworkspace", "App.xcodeproj"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for _, file := range tt.files {
				if err := os.Mkdir(file, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			if project, workspace := DetectXcodeProject(); project != tt.wantProject || workspace != tt.wantWorkspace {
				t.Errorf("DetectXcodeProject() = %q, %q, want %q, %q", project, workspace, tt.wantProject, tt.wantWorkspace)
			}
		})
	}
}

func TestReadRC(t *testing.T) {
	t.Chdir(t.TempDir())
	if got := ReadRC(); len(got) != 0 {
		t.Errorf("without a file: %q", got)
	}
	content := "# SCHEME=Old\n\n  APP_NAME=HogeApp  \nPROJECT=./My App.xcodeproj\nno assignment\nFLAGS=-DHOGE=1\n"
	if err := os.WriteFile(".axerc", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"APP_NAME": "HogeApp", "PROJECT": "./My App.xcodeproj", "FLAGS": "-DHOGE=1"}
	if got := ReadRC(); !maps.Equal(got, want) {
		t.Errorf("ReadRC() = %q, want %q", got, want)
	}
}

func TestResolveAppName(t *testing.T) {
	tests := []struct{ flag, rc, want string }{
		{"Hoge", "APP_NAME=Fuga", "Hoge"},
		{"", "APP_NAME=Fuga", "Fuga"},
		{"", "SCHEME=Fuga", ""},
		{"", "", ""},
	}
	for _, tt := range tests {
		t.Chdir(t.TempDir())
		if tt.rc != "" {
			if err := os.WriteFile(".axerc", []byte(tt.rc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := ResolveAppName(tt.flag); got != tt.want || (err != nil) != (tt.want == "") {
			t.Errorf("ResolveAppName(%q) with %q = %q, %v, want %q", tt.flag, tt.rc, got, err, tt.want)
		}
	}
}

// The lines are those of ps -eo pid,args.
const (
	psHeader    = "  PID ARGS\n"
	psDaemon    = "  100 /usr/sbin/hoged\n"
	psLaunchd   = "  200 /Library/Developer/CoreSimulator/Profiles/Runtimes/iOS 18.4.simruntime/Contents/Resources/RuntimeRoot/sbin/launchd_sim /Users/hoge/Library/Developer/CoreSimulator/Devices/AAAA-1/data/var/run/launchd_bootstrap.plist\n"
	psLaunchd15 = "  201 /Applications/Xcode.app/Contents/Developer/Runtimes/iOS.simruntime/sbin/launchd_sim /Users/hoge/Library/Developer/CoreSimulator/Devices/AAAA-1/data/var/run/launchd_bootstrap.plist\n"
	psNoApp     = "  300 /Users/hoge/Library/Developer/CoreSimulator/Devices/AAAA-1/data/hoged\n"
)

func psApp(pid, udid, app string) string {
	return psAppIn("CoreSimulator/Devices", pid, udid, app)
}

func psAppIn(deviceSet, pid, udid, app string) string {
	return pid + " /Users/hoge/Library/Developer/" + deviceSet + "/" + udid + "/data/Containers/Bundle/Application/CCCC-3/" + app + ".app/" + app + "\n"
}

// psWidget is an extension, which runs in a process of its own.
func psWidget(pid, udid, app string) string {
	return pid + " /Users/hoge/Library/Developer/CoreSimulator/Devices/" + udid + "/data/Containers/Bundle/Application/CCCC-3/" + app + ".app/PlugIns/Widget.appex/Widget\n"
}

func simctlWithApps(t *testing.T) *fakeSimctl {
	simctl := newFakeSimctl(t)
	simctl.xcodeDevices = []simDevice{{Name: "iPhone 17", UDID: "AAAA-1"}, {Name: "iPhone 16e", UDID: "BBBB-2"}}
	return simctl
}

func TestListSimulatorProcesses(t *testing.T) {
	t.Parallel()
	ps := psHeader + psDaemon + psLaunchd + psLaunchd15 + psNoApp +
		psApp("56662", "AAAA-1", "Hoge") + psApp("  777", "BBBB-2", "Fuga") + psApp("888", "FFFF-9", "Hoge")

	got, err := ListSimulatorProcesses(simctlWithApps(t), fakeProcessLister{output: ps})
	want := []SimProcess{
		{PID: 56662, App: "Hoge", DeviceUDID: "AAAA-1", DeviceName: "iPhone 17"},
		{PID: 777, App: "Fuga", DeviceUDID: "BBBB-2", DeviceName: "iPhone 16e"},
		{PID: 888, App: "Hoge", DeviceUDID: "FFFF-9", DeviceName: "unknown"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ListSimulatorProcesses() = %+v, %v, want %+v", got, err, want)
	}
}

func TestListSimulatorProcesses_BundleID(t *testing.T) {
	t.Parallel()
	// installed returns the path of an app on a standard Xcode simulator.
	installed := func(bundleID string) string {
		app := filepath.Join(t.TempDir(), "CoreSimulator/Devices/AAAA-1/data/Hoge Fuga.app")
		if err := os.MkdirAll(app, 0o750); err != nil {
			t.Fatal(err)
		}
		info, err := plist.Marshal(map[string]string{"CFBundleIdentifier": bundleID}, plist.BinaryFormat)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, "Info.plist"), info, 0o600); err != nil {
			t.Fatal(err)
		}
		return app
	}

	got, err := ListSimulatorProcesses(simctlWithApps(t), fakeProcessLister{output: psHeader +
		"1 " + installed("axe.com.example.hoge") + "/Hoge Fuga\n" +
		"2 " + installed("com.example.hoge") + "/Hoge Fuga --open /a/Other.app/b\n"})
	want := []SimProcess{
		{PID: 2, App: "Hoge Fuga", BundleID: "com.example.hoge", DeviceUDID: "AAAA-1", DeviceName: "iPhone 17"},
		{PID: 1, App: "Hoge Fuga", BundleID: "axe.com.example.hoge", DeviceUDID: "AAAA-1", DeviceName: "iPhone 17"}, // a preview
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ListSimulatorProcesses() = %+v, %v, want %+v", got, err, want)
	}
}

func TestFindProcess(t *testing.T) {
	t.Parallel()
	ps := psHeader + psApp("1", "AAAA-1", "Fuga") + psWidget("9", "AAAA-1", "Hoge") + psApp("2", "AAAA-1", "Hoge") + psApp("3", "BBBB-2", "Hoge")
	tests := []struct {
		app, device string
		want        int // 0 for an error
	}{
		{"Fuga", "", 1},
		{"Hoge", "", 2}, // the first one
		{"Hoge", "booted", 2},
		{"Hoge", "BBBB-2", 3},
		{"Hoge", "iPhone 16e", 3},
		{"Fuga", "BBBB-2", 0},
		{"Hog", "", 0},
	}
	for _, tt := range tests {
		got, err := FindProcess(simctlWithApps(t), fakeProcessLister{output: ps}, tt.app, tt.device)
		if got != tt.want || (err != nil) != (tt.want == 0) {
			t.Errorf("FindProcess(%q, %q) = %d, %v, want %d", tt.app, tt.device, got, err, tt.want)
		}
	}
}

// Previews run on simulators in axe's own device set.
func TestProcesses_OnSimulatorsOfAxe(t *testing.T) {
	simctl := newFakeSimctlInHome(t, named(device("DDDD-4", stateBooted), "axe iPhone 17 (1)"))
	simctl.xcodeDevices = []simDevice{{Name: "iPhone 17", UDID: "AAAA-1"}}
	preview := psAppIn("axe/Simulator Devices", "1", "DDDD-4", "Hoge")
	ps := fakeProcessLister{output: psHeader + preview + psApp("2", "AAAA-1", "Hoge")}

	got, err := ListSimulatorProcesses(simctl, ps)
	want := []SimProcess{
		{PID: 2, App: "Hoge", DeviceUDID: "AAAA-1", DeviceName: "iPhone 17"},
		{PID: 1, App: "Hoge", DeviceUDID: "DDDD-4", DeviceName: "axe iPhone 17 (1)", onAxeSet: true},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ListSimulatorProcesses() = %+v, %v, want %+v", got, err, want)
	}
	for device, want := range map[string]int{"booted": 2, "AAAA-1": 2, "DDDD-4": 1, "axe iPhone 17 (1)": 1} {
		if got, err := FindProcess(simctl, ps, "Hoge", device); err != nil || got != want {
			t.Errorf("FindProcess on %s with both = %d, %v, want %d", device, got, err, want)
		}
	}
	onlyPreview := fakeProcessLister{output: psHeader + preview}
	if got, err := FindProcess(simctl, onlyPreview, "Hoge", "booted"); err != nil || got != 1 {
		t.Errorf("FindProcess with only a preview = %d, %v, want 1", got, err)
	}

	unnamed := []SimProcess{{PID: 1, App: "Hoge", DeviceUDID: "DDDD-4", DeviceName: "unknown", onAxeSet: true}}
	simctl.fail["ListDevices"] = true
	if got, err := ListSimulatorProcesses(simctl, onlyPreview); err != nil || !slices.Equal(got, unnamed) {
		t.Errorf("simulators of axe cannot be listed: %+v, %v, want %+v", got, err, unnamed)
	}
	if got, err := FindProcess(simctl, ps, "Hoge", "AAAA-1"); err != nil || got != 2 {
		t.Errorf("FindProcess does not need the simulators of axe, but = %d, %v", got, err)
	}

	// The preview of another user of this Mac, for example.
	t.Setenv("HOME", t.TempDir())
	if got, err := ListSimulatorProcesses(simctl, onlyPreview); err != nil || !slices.Equal(got, unnamed) {
		t.Errorf("without a device set of axe: %+v, %v, want %+v", got, err, unnamed)
	}
}

func TestProcesses_ToolsFail(t *testing.T) {
	t.Parallel()
	errPS := errors.New("ps failed")
	broken := simctlWithApps(t)
	broken.fail["ListAllDevices"] = true
	for _, tt := range []struct {
		simctl *fakeSimctl
		ps     fakeProcessLister
		want   error
	}{{simctlWithApps(t), fakeProcessLister{err: errPS}, errPS}, {broken, fakeProcessLister{}, errSimctl}} {
		if _, err := ListSimulatorProcesses(tt.simctl, tt.ps); !errors.Is(err, tt.want) {
			t.Errorf("ListSimulatorProcesses: %v, want %v", err, tt.want)
		}
		if _, err := FindProcess(tt.simctl, tt.ps, "Hoge", ""); !errors.Is(err, tt.want) {
			t.Errorf("FindProcess: %v, want %v", err, tt.want)
		}
	}
}

func TestRealProcessLister(t *testing.T) {
	t.Parallel()
	got, err := (&RealProcessLister{}).ListProcesses()
	if err != nil {
		t.Fatal(err)
	}
	// Arguments included, because the path of an app is the first of them.
	if !strings.Contains(got, strings.Join(os.Args, " ")) {
		t.Error("this process is missing")
	}
}
