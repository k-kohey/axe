package simruntime

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/idb/idbproto"
	"github.com/k-kohey/axe/internal/platform"
	"google.golang.org/grpc"
)

const (
	testUDID       = "DEVICE-1"
	testDeviceType = "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro"
	testRuntime    = "com.apple.CoreSimulator.SimRuntime.iOS-18-0"
	testBundleID   = "axe.com.example.Hoge"
)

// fakeMac replaces xcrun and idb_companion by scripts that act on one simulator, whose
// state they keep in files. Managers that share a fakeMac stand for different axe processes.
type fakeMac struct {
	t       *testing.T
	dir     string
	setPath string
}

type fakeCompanionServer struct {
	pb.UnimplementedCompanionServiceServer
}

func (fakeCompanionServer) Describe(context.Context, *pb.TargetDescriptionRequest) (*pb.TargetDescriptionResponse, error) {
	return &pb.TargetDescriptionResponse{TargetDescription: &pb.TargetDescription{
		ScreenDimensions: &pb.ScreenDimensions{WidthPoints: 390, HeightPoints: 844},
	}}, nil
}

func newFakeMac(t *testing.T) *fakeMac {
	t.Helper()
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterCompanionServiceServer(server, fakeCompanionServer{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	mac := &fakeMac{t: t, dir: t.TempDir(), setPath: t.TempDir()}
	mac.write("state", "Shutdown")
	mac.script("xcrun", fmt.Sprintf(`
shift
[ "$1" = --set ] && shift 2
[ "$1" = spawn ] && set -- "$3-$4"
echo "$1" >> calls
if [ -f "fail-$1" ]; then rm "fail-$1"; echo "$1 failed" >&2; exit 1; fi
if [ -f "hang-$1" ]; then rm "hang-$1"; sleep 60; fi
case "$1" in
list) printf '{"devices":{"%s":[{"udid":"%s","name":"axe iPhone 16 Pro (1)","state":"%%s","deviceTypeIdentifier":"%s"}]}}' "$(cat state)" ;;
shutdown) printf Shutdown > state ;;
launchctl-print) if [ -f cfprefsd ]; then printf 'service = {\n\tpid = %%s\n}\n' "$(cat cfprefsd)"; fi ;;
launchctl-kill) (sleep 0.3; kill "$(cat cfprefsd)") >/dev/null 2>&1 & ;;
install) [ -f cfprefsd ] && kill -0 "$(cat cfprefsd)" 2>/dev/null && echo "too-early" >> calls
	rm -rf installed; cp -R "$3" installed ;;
get_app_container) [ -d installed ] && echo "$PWD/installed" ;;
esac`, testRuntime, testUDID, testDeviceType))
	mac.script("idb_companion", fmt.Sprintf(`
echo "idb$1" >> calls
if [ -f "fail-idb$1" ]; then rm "fail-idb$1"; exit 1; fi
if [ -f "hang-idb$1" ]; then rm "hang-idb$1"; sleep 60; fi
case "$1" in
--boot) printf Booted > state; echo '{"state":"Booted"}' ;;
--udid) echo '{"grpc_port":%d}'; exec sleep 60 ;;
esac`, listener.Addr().(*net.TCPAddr).Port))
	t.Setenv("PATH", mac.dir+":"+os.Getenv("PATH"))
	return mac
}

func (f *fakeMac) script(name, body string) {
	f.t.Helper()
	script := "#!/bin/sh\ncd '" + f.dir + "' || exit 1\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(script), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeMac) write(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// failNext makes the next call of a simctl or idb command fail.
func (f *fakeMac) failNext(command string) { f.write("fail-"+command, "") }

// hangNext makes the next call of a simctl or idb command hang, as if the simulator does.
func (f *fakeMac) hangNext(command string) {
	f.write("hang-"+command, "")
	reused, terminate := reusedTimeout, terminateTimeout
	reusedTimeout, terminateTimeout = 5*time.Second, 2*time.Second
	f.t.Cleanup(func() { reusedTimeout, terminateTimeout = reused, terminate })
}

// startCfprefsd starts a process that stands for the one that holds the UserDefaults. Installing
// an app while it runs is recorded as a call.
func (f *fakeMac) startCfprefsd() {
	f.t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	f.t.Cleanup(func() { _ = cmd.Process.Kill() })
	f.write("cfprefsd", strconv.Itoa(cmd.Process.Pid))
}

func (f *fakeMac) stopCfprefsd() {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.dir, "cfprefsd")); err != nil {
		f.t.Fatal(err)
	}
}

// calls returns the commands since the last time that change something.
func (f *fakeMac) calls() []string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	f.write("calls", "")
	return slices.DeleteFunc(strings.Fields(string(data)), func(call string) bool {
		return call == "list" || call == "get_app_container"
	})
}

func (f *fakeMac) expectCalls(when string, want ...string) {
	f.t.Helper()
	if got := f.calls(); !slices.Equal(got, want) {
		f.t.Errorf("%s: calls = %v, want %v", when, got, want)
	}
}

func (f *fakeMac) manager(reuse bool) *RuntimeManager {
	f.t.Helper()
	opts := []Option{WithDeviceSetPath(f.setPath)}
	if reuse {
		opts = append(opts, WithReuse(&platform.Reuse{StartExpirer: func(string) error { return nil }}))
	}
	m, err := New(f.t.Context(), opts...)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

// app returns the path of an app bundle.
func (f *fakeMac) app(content string) string {
	f.t.Helper()
	app := filepath.Join(f.t.TempDir(), "Hoge.app")
	if err := os.Mkdir(app, 0o755); err != nil {
		f.t.Fatal(err)
	}
	for name, data := range map[string]string{
		"Info.plist": `<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + testBundleID + `</string></dict></plist>`,
		"Hoge":       content,
	} {
		if err := os.WriteFile(filepath.Join(app, name), []byte(data), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	return app
}

// start creates a session that shows the app.
func (f *fakeMac) start(m *RuntimeManager, app string) string {
	f.t.Helper()
	info, err := m.CreateSession(f.t.Context(), CreateSessionRequest{DeviceUDID: testUDID})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := m.InstallApp(f.t.Context(), info.ID, app); err != nil {
		f.t.Fatal(err)
	}
	if _, err := m.LaunchApp(f.t.Context(), info.ID, testBundleID, nil, nil); err != nil {
		f.t.Fatal(err)
	}
	return info.ID
}

func (f *fakeMac) isLocked() bool {
	return platform.NewDeviceLocks(f.setPath).IsHeld(testUDID)
}

func TestSession_WithoutReuse(t *testing.T) {
	mac := newFakeMac(t)
	app := mac.app("v1")
	for range 2 {
		m := mac.manager(false)
		id := mac.start(m, app)
		mac.expectCalls("start", "idb--boot", "idb--udid", "install", "launch")
		if !mac.isLocked() {
			t.Error("the simulator is not locked during the session")
		}
		if err := m.StopSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		mac.expectCalls("stop", "terminate", "shutdown")
		if mac.isLocked() {
			t.Error("the simulator is still locked after the session")
		}
	}
}

func TestSession_WithReuse(t *testing.T) {
	mac := newFakeMac(t)
	app := mac.app("v1")
	run := func(name string, reuse bool, app string, wantStart, wantStop []string) {
		t.Helper()
		m := mac.manager(reuse)
		id := mac.start(m, app)
		mac.expectCalls(name+" start", wantStart...)
		m.Shutdown(t.Context())
		mac.expectCalls(name+" stop", wantStop...)
		if _, err := m.GetSession(id); err == nil {
			t.Errorf("%s: the session still exists", name)
		}
	}

	run("first", true, app,
		[]string{"idb--boot", "idb--udid", "install", "launch"}, []string{"terminate"})
	run("same app", true, app,
		[]string{"idb--udid", "terminate", "launch"}, []string{"terminate"})
	run("app of the same size from another checkout", true, mac.app("v2"),
		[]string{"idb--udid", "terminate", "launchctl-print", "install", "launch"}, []string{"terminate"})
	run("fresh", false, mac.app("v2"),
		[]string{"shutdown", "idb--boot", "idb--udid", "install", "launch"}, []string{"terminate", "shutdown"})
	run("simulator is off, app is the same", true, mac.app("v2"),
		[]string{"idb--boot", "idb--udid", "launch"}, []string{"terminate"})
}

// Installing an app again only keeps the UserDefaults that are on disk.
func TestInstallApp_WritesDefaultsBeforeItReplacesAnApp(t *testing.T) {
	for _, reuse := range []bool{true, false} {
		mac := newFakeMac(t)
		m := mac.manager(reuse)
		defer m.Shutdown(t.Context())
		id := mac.start(m, mac.app("v1"))
		mac.expectCalls("first installation", "idb--boot", "idb--udid", "install", "launch")

		install := func(when, app string, want ...string) {
			t.Helper()
			if err := m.InstallApp(t.Context(), id, app); err != nil {
				t.Fatal(err)
			}
			mac.expectCalls(when, want...)
		}
		mac.startCfprefsd()
		install("rebuild", mac.app("v2"), "launchctl-print", "launchctl-kill", "install")
		mac.stopCfprefsd()
		install("rebuild without cfprefsd", mac.app("v3"), "launchctl-print", "install")
		mac.failNext("launchctl-print")
		install("rebuild after an error", mac.app("v4"), "launchctl-print", "install")
	}
}

func TestInstallApp_RestartsBrokenSimulator(t *testing.T) {
	for name, breakNext := range map[string]func(*fakeMac, string){
		"fails": (*fakeMac).failNext,
		"hangs": (*fakeMac).hangNext,
	} {
		t.Run(name, func(t *testing.T) {
			mac := newFakeMac(t)
			first := mac.manager(true)
			mac.start(first, mac.app("v1"))
			first.Shutdown(t.Context())
			mac.calls()

			breakNext(mac, "install")
			second := mac.manager(true)
			defer second.Shutdown(t.Context())
			mac.start(second, mac.app("v2"))
			mac.expectCalls("start", "idb--udid", "terminate", "launchctl-print", "install",
				"shutdown", "idb--boot", "idb--udid", "install", "launch")
		})
	}
}

func TestInstallApp_ReportsAppThatCannotBeInstalled(t *testing.T) {
	mac := newFakeMac(t)
	m := mac.manager(true)
	defer m.Shutdown(t.Context())
	id := mac.start(m, mac.app("v1"))
	mac.calls()
	mac.failNext("install")
	if err := m.InstallApp(t.Context(), id, mac.app("v2")); err == nil {
		t.Error("InstallApp succeeded")
	}
	mac.expectCalls("installation in a session that works", "launchctl-print", "install")
}

func TestCreateSession_RestartsBrokenSimulator(t *testing.T) {
	tests := []struct {
		name     string
		breaking func(*fakeMac)
		want     []string
	}{
		{"idb cannot connect", func(mac *fakeMac) { mac.failNext("idb--udid") },
			[]string{"idb--udid", "shutdown", "idb--boot", "idb--udid", "launch"}},
		{"idb hangs", func(mac *fakeMac) { mac.hangNext("idb--udid") },
			[]string{"idb--udid", "shutdown", "idb--boot", "idb--udid", "launch"}},
		{"processes in the simulator hang", func(mac *fakeMac) { mac.hangNext("terminate") },
			[]string{"idb--udid", "terminate", "shutdown", "idb--boot", "idb--udid", "launch"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mac := newFakeMac(t)
			first := mac.manager(true)
			mac.start(first, mac.app("v1"))
			first.Shutdown(t.Context())
			mac.calls()

			tt.breaking(mac)
			second := mac.manager(true)
			defer second.Shutdown(t.Context())
			mac.start(second, mac.app("v1"))
			mac.expectCalls("start", tt.want...)
		})
	}
}

// A boot that timed out may go on in the background, which must not pass for a success.
func TestCreateSession_ShutsDownBetweenBootAttempts(t *testing.T) {
	mac := newFakeMac(t)
	mac.failNext("idb--boot")
	m := mac.manager(true)
	defer m.Shutdown(t.Context())
	mac.start(m, mac.app("v1"))
	mac.expectCalls("start", "idb--boot", "shutdown", "idb--boot", "idb--udid", "install", "launch")
}

func TestCreateSession_Canceled(t *testing.T) {
	mac := newFakeMac(t)
	m := mac.manager(true)
	defer m.Shutdown(t.Context())
	mac.hangNext("idb--boot")

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := m.CreateSession(ctx, CreateSessionRequest{DeviceUDID: testUDID}); err == nil {
		t.Error("CreateSession succeeded although it was canceled")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("CreateSession returned after %v", elapsed)
	}
	mac.expectCalls("canceled start", "idb--boot", "shutdown")
	if mac.isLocked() {
		t.Error("the simulator is still locked")
	}
}

func TestStopSession_KeepsOnlySimulatorsThatWork(t *testing.T) {
	t.Run("hangs", func(t *testing.T) {
		mac := newFakeMac(t)
		m := mac.manager(true)
		mac.start(m, mac.app("v1"))
		mac.calls()
		mac.hangNext("terminate")
		m.Shutdown(t.Context())
		mac.expectCalls("stop", "terminate", "shutdown")
	})
	t.Run("never launched an app", func(t *testing.T) {
		mac := newFakeMac(t)
		m := mac.manager(true)
		if _, err := m.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID}); err != nil {
			t.Fatal(err)
		}
		mac.calls()
		m.Shutdown(t.Context())
		mac.expectCalls("stop", "shutdown")
	})
	t.Run("reused, but the app does not build", func(t *testing.T) {
		mac := newFakeMac(t)
		first := mac.manager(true)
		mac.start(first, mac.app("v1"))
		first.Shutdown(t.Context())
		m := mac.manager(true)
		if _, err := m.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID}); err != nil {
			t.Fatal(err)
		}
		mac.calls()
		m.Shutdown(t.Context())
		mac.expectCalls("stop")
	})
}

func TestStartOver(t *testing.T) {
	mac := newFakeMac(t)
	first := mac.manager(true)
	id := mac.start(first, mac.app("v1"))
	mac.calls()
	if again, err := first.StartOver(t.Context(), id); err != nil || again {
		t.Errorf("StartOver() of a fresh session = %v, %v; want false", again, err)
	}
	mac.expectCalls("fresh session")
	first.Shutdown(t.Context())
	mac.calls()

	// The simulator accepts idb, but cannot launch the app.
	second := mac.manager(true)
	info, err := second.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.InstallApp(t.Context(), info.ID, mac.app("v1")); err != nil {
		t.Fatal(err)
	}
	mac.failNext("launch")
	if _, err := second.LaunchApp(t.Context(), info.ID, testBundleID, nil, nil); err == nil {
		t.Fatal("LaunchApp() succeeded, want an error")
	}
	mac.calls()
	if again, err := second.StartOver(t.Context(), info.ID); err != nil || !again {
		t.Errorf("StartOver() = %v, %v; want true", again, err)
	}
	mac.expectCalls("first try", "shutdown", "idb--boot", "idb--udid", "install")
	if again, err := second.StartOver(t.Context(), info.ID); err != nil || again {
		t.Errorf("second StartOver() = %v, %v; want false", again, err)
	}
	second.Shutdown(t.Context())
	mac.calls()

	// The app starts, but its preview does not come up. The simulator is fine then.
	third := mac.manager(true)
	id = mac.start(third, mac.app("v1"))
	mac.calls()
	if again, err := third.StartOver(t.Context(), id); err != nil || !again {
		t.Errorf("StartOver() after a launch = %v, %v; want true", again, err)
	}
	mac.expectCalls("after a launch", "launchctl-print", "install")
}

func TestStopSession_ShutsDownSimulatorThatDoesNotRespond(t *testing.T) {
	mac := newFakeMac(t)
	m := mac.manager(true)
	id := mac.start(m, mac.app("v1"))
	mac.calls()

	s, err := m.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	events := s.subscribe(t.Context())
	companion := s.idbCompanion
	if err := companion.Stop(); err != nil { // as if it crashed
		t.Fatal(err)
	}
	if event := <-events; event.Error == nil {
		t.Errorf("event = %+v, want an error", event)
	}

	if err := m.StopSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	mac.expectCalls("stop", "shutdown")
}

func TestCreateSession_StartFailure_ReleasesDevice(t *testing.T) {
	mac := newFakeMac(t)
	mac.failNext("idb--udid")

	if _, err := mac.manager(true).CreateSession(t.Context(), CreateSessionRequest{
		DeviceUDID: testUDID,
		DeviceType: testDeviceType, // DeviceUDID wins
		Runtime:    testRuntime,
	}); err == nil {
		t.Fatal("CreateSession() succeeded, want an error")
	}
	mac.expectCalls("start", "idb--boot", "idb--udid", "shutdown")
	if mac.isLocked() {
		t.Error("the simulator is still locked after a failed start")
	}
}

func TestSession_XcodeDeviceSet(t *testing.T) {
	mac := newFakeMac(t)
	mac.setPath = ""
	m, err := New(t.Context(), WithDeviceSetPath(""), WithSkipOrphanCleanup(true))
	if err != nil {
		t.Fatal(err)
	}
	id := mac.start(m, mac.app("v1"))
	mac.expectCalls("start", "boot", "idb--udid", "install", "launch")
	if err := m.StopSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	// The simulator may be in use elsewhere, but the app belongs to the session.
	mac.expectCalls("stop", "terminate")

	// It has kept running, so the app of the last session may have stored something.
	mac.start(m, mac.app("v2"))
	mac.expectCalls("next session", "boot", "idb--udid", "launchctl-print", "install", "launch")
}
