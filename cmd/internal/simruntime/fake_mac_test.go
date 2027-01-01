package simruntime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/k-kohey/axe/internal/idb"
	"github.com/k-kohey/axe/internal/platform"
)

const (
	testUDID       = "DEVICE-1"
	otherUDID      = "DEVICE-2"
	cloneUDID      = "DEVICE-3" // once it is made
	testDeviceType = "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro"
	testRuntime    = "com.apple.CoreSimulator.SimRuntime.iOS-18-0"
	testBundleID   = "axe.com.example.Hoge"
	testPID        = 4711
)

// Commands that a fakeMac records, and that failNext and hangNext take.
const (
	boot       = "boot"
	simctlBoot = "simctl boot" // returns before the simulator is usable, but accepts a booted one
	shutdown   = "shutdown"
	connect    = "connect"
	screenSize = "screen size"
	install    = "install"
	launch     = "launch"
	terminate  = "terminate"
	export     = "defaults export"
)

// fakeMac has two simulators in memory. Managers that share a fakeMac stand for different axe
// processes. Like the real programs, it refuses what the state of a simulator does not allow.
type fakeMac struct {
	platform.SimctlRunner // panics on what no test expects

	t       *testing.T
	setPath string

	mu         sync.Mutex
	simulators map[string]*fakeSimulator
	recorded   []string
	next       map[string][]func(context.Context) error
	companions []*fakeCompanion
	windows    []context.Context // each ends when its window closes
	launches   []fakeLaunch
	deleted    []string
}

type fakeSimulator struct {
	booted   bool
	app      string            // bundle that is installed
	data     string            // data container of the app
	defaults map[string]string // UserDefaults in memory, by domain; iOS writes them later
	running  string            // bundle ID
}

type fakeLaunch struct {
	env  map[string]string
	args []string
}

// withFakeMac runs a test on a fakeMac and a clock of its own, where waiting takes no time.
func withFakeMac(t *testing.T, test func(t *testing.T, mac *fakeMac)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		mac := &fakeMac{t: t, setPath: t.TempDir(), next: map[string][]func(context.Context) error{}}
		mac.simulators = map[string]*fakeSimulator{}
		for _, udid := range []string{testUDID, otherUDID} {
			mac.simulators[udid] = &fakeSimulator{data: t.TempDir(), defaults: map[string]string{}}
		}
		test(t, mac)
	})
}

// failNext makes the next calls of a command fail, one for each error.
func (f *fakeMac) failNext(command string, times int) {
	for range times {
		f.onNext(command, func(context.Context) error { return errors.New("it failed") })
	}
}

// hangNext makes the next call of a command take until its context ends.
func (f *fakeMac) hangNext(command string) {
	f.onNext(command, func(ctx context.Context) error {
		<-ctx.Done()
		return errors.New("signal: killed")
	})
}

func (f *fakeMac) onNext(command string, act func(context.Context) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next[command] = append(f.next[command], act)
}

// call records a command and does what the test wants from it.
func (f *fakeMac) call(ctx context.Context, command string) error {
	f.mu.Lock()
	f.recorded = append(f.recorded, command)
	var act func(context.Context) error
	if acts := f.next[command]; len(acts) > 0 {
		act, f.next[command] = acts[0], acts[1:]
	}
	f.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if act != nil {
		return act(ctx)
	}
	return nil
}

// calls returns the commands since the last time.
func (f *fakeMac) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	recorded := f.recorded
	f.recorded = nil
	return recorded
}

func (f *fakeMac) expectCalls(when string, want ...string) {
	f.t.Helper()
	if got := f.calls(); !slices.Equal(got, want) {
		f.t.Errorf("%s: commands = %q, want %q", when, got, want)
	}
}

// simulator checks that a command is for a simulator of the right device set.
func (f *fakeMac) simulator(setPath, udid string) (*fakeSimulator, error) {
	if setPath != f.setPath {
		return nil, fmt.Errorf("unknown device set %q", setPath)
	}
	if s, ok := f.simulators[udid]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("invalid device: %s", udid)
}

func (f *fakeMac) tools() tools {
	return tools{simctl: f.simctl, boot: f.boot, connect: f.connect, showWindow: f.showWindow}
}

func (f *fakeMac) boot(ctx context.Context, udid, setPath string) error {
	if err := f.call(ctx, boot); err != nil {
		return err
	}
	return f.setBooted(setPath, udid, true)
}

func (f *fakeMac) setBooted(setPath, udid string, booted bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.simulator(setPath, udid)
	if err != nil {
		return err
	}
	s.booted = booted
	if !booted {
		s.running = ""
		for _, c := range f.companions {
			if c.udid == udid {
				c.end(nil) // because of --terminate-offline
			}
		}
	}
	return nil
}

func (f *fakeMac) connect(ctx context.Context, udid, setPath string) (companion, idb.IDBClient, error) {
	if err := f.call(ctx, connect); err != nil {
		return nil, nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, err := f.simulator(setPath, udid); err != nil {
		return nil, nil, err
	} else if !s.booted {
		return nil, nil, errors.New("the simulator is not booted")
	}
	c := &fakeCompanion{udid: udid, done: make(chan struct{})}
	c.client = &fakeIDBClient{companion: c, screenSize: func(ctx context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if acts := f.next[screenSize]; len(acts) > 0 {
			f.next[screenSize] = acts[1:]
			return acts[0](ctx)
		}
		return nil
	}}
	f.companions = append(f.companions, c)
	return c, c.client, nil
}

// client returns the last connection to a simulator.
func (f *fakeMac) client() *fakeIDBClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.companions[len(f.companions)-1].client
}

func (f *fakeMac) showWindow(ctx context.Context, udid, setPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, err := f.simulator(setPath, udid); err != nil {
		return err
	} else if !s.booted {
		return errors.New("the simulator is not booted")
	}
	f.windows = append(f.windows, ctx)
	return nil
}

func (f *fakeMac) simctl(ctx context.Context, env map[string]string, args ...string) ([]byte, error) {
	setPath := ""
	if args[0] == "--set" {
		if setPath, args = args[1], args[2:]; setPath == "" {
			return nil, errors.New("invalid device set")
		}
	}
	command, args := args[0], args[1:]
	recorded := command
	switch command {
	case "get_app_container": // changes nothing
	case "spawn":
		recorded = strings.Join(args[1:3], " ")
		fallthrough
	default:
		if err := f.call(ctx, recorded); err != nil {
			return nil, err
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if command == "launch" {
		if args[0] != "--terminate-running-process" {
			return nil, errors.New("the old process would stay")
		}
		args = args[1:]
	}
	s, err := f.simulator(setPath, args[0])
	if err != nil {
		return nil, err
	}
	if !s.booted {
		return nil, errors.New("current state: Shutdown")
	}
	args = args[1:]
	switch recorded {
	case install:
		s.app = f.t.TempDir()
		return nil, os.CopyFS(s.app, os.DirFS(args[0]))
	case "get_app_container":
		if s.app == "" || args[0] != testBundleID {
			return nil, errors.New("no such file or directory")
		}
		return []byte(map[string]string{"app": s.app, "data": s.data}[args[1]] + "\n"), nil
	case launch:
		if s.app == "" || args[0] != testBundleID {
			return nil, errors.New("the app is not installed")
		}
		s.running = args[0]
		f.launches = append(f.launches, fakeLaunch{env, args[1:]})
		return fmt.Appendf(nil, "%s: %d\n", args[0], testPID), nil
	case terminate:
		if s.running != args[0] {
			return nil, errors.New("found nothing to terminate")
		}
		s.running = ""
		return nil, nil
	case export:
		// The command succeeds even if it does not write the file.
		if values, ok := s.defaults[args[2]]; ok && env["SIMCTL_CHILD_CFFIXED_USER_HOME"] == s.data {
			return nil, os.WriteFile(args[3], []byte(values), 0o644)
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected command %s", recorded)
}

func (f *fakeMac) ListDevices(_ context.Context, setPath string) ([]platform.SimDevice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if setPath != f.setPath {
		return nil, fmt.Errorf("unknown device set %q", setPath)
	}
	if _, err := os.Stat(setPath); err != nil {
		return nil, err
	}
	var devices []platform.SimDevice
	for _, udid := range slices.Sorted(maps.Keys(f.simulators)) {
		state := "Shutdown"
		if f.simulators[udid].booted {
			state = "Booted"
		}
		devices = append(devices, platform.SimDevice{
			UDID: udid, Name: udid, State: state, DeviceTypeIdentifier: testDeviceType, RuntimeID: testRuntime,
		})
	}
	return devices, nil
}

func (f *fakeMac) Shutdown(ctx context.Context, udid, setPath string) error {
	if err := f.call(ctx, shutdown); err != nil {
		return err
	}
	return f.setBooted(setPath, udid, false)
}

func (f *fakeMac) ListRuntimes(context.Context) ([]byte, error) {
	return fmt.Appendf(nil, `{"runtimes":[{"identifier":%q,"name":"iOS 18.0","supportedDeviceTypes":[{"identifier":%q}]}]}`,
		testRuntime, testDeviceType), nil
}

func (f *fakeMac) ListDeviceTypes(context.Context) ([]byte, error) {
	return fmt.Appendf(nil, `{"devicetypes":[{"identifier":%q,"name":"iPhone 16 Pro"}]}`, testDeviceType), nil
}

func (f *fakeMac) Clone(context.Context, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.simulators[cloneUDID] = &fakeSimulator{data: f.t.TempDir(), defaults: map[string]string{}}
	return cloneUDID, nil
}

func (f *fakeMac) Delete(_ context.Context, udid, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.simulators, udid)
	f.deleted = append(f.deleted, udid)
	return nil
}

func (f *fakeMac) Boot(ctx context.Context, udid string) error {
	if err := f.call(ctx, simctlBoot); err != nil {
		return err
	}
	return f.setBooted("", udid, true)
}

func (f *fakeMac) manager(reuse bool) *RuntimeManager {
	f.t.Helper()
	opts := []Option{WithDeviceSetPath(f.setPath), func(m *RuntimeManager) { m.simctl, m.tools = f, f.tools() }}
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
	return newApp(f.t, content)
}

func newApp(t *testing.T, content string) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "Hoge.app")
	if err := os.Mkdir(app, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "Info.plist"),
		`<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>`+testBundleID+`</string></dict></plist>`)
	writeFile(t, filepath.Join(app, "Hoge"), content)
	return app
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// create creates a session without an app on the first simulator.
func (f *fakeMac) create(m *RuntimeManager) string {
	f.t.Helper()
	info, err := m.CreateSession(f.t.Context(), CreateSessionRequest{DeviceUDID: testUDID})
	if err != nil {
		f.t.Fatal(err)
	}
	return info.ID
}

// start creates a session that shows the app on the first simulator.
func (f *fakeMac) start(m *RuntimeManager, app string) string {
	f.t.Helper()
	id := f.create(m)
	if err := m.InstallApp(f.t.Context(), id, app); err != nil {
		f.t.Fatal(err)
	}
	if _, err := m.LaunchApp(f.t.Context(), id, testBundleID, nil, nil); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// leaveRunning makes an earlier session leave the first simulator to the next one.
func (f *fakeMac) leaveRunning(app string) {
	f.t.Helper()
	m := f.manager(true)
	f.start(m, app)
	m.Shutdown(f.t.Context())
	if !f.simulators[testUDID].booted {
		f.t.Fatal("the simulator does not run anymore")
	}
	f.calls()
}

func (f *fakeMac) isLocked(udid string) bool {
	return platform.NewDeviceLocks(f.setPath).IsHeld(udid)
}

// expectReleased checks that nothing of a session is left, except for what may stay booted.
func (f *fakeMac) expectReleased(when string, wantBooted bool) {
	f.t.Helper()
	synctest.Wait()
	if f.isLocked(testUDID) {
		f.t.Errorf("%s: the simulator is still locked", when)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.simulators[testUDID]
	if s.booted != wantBooted {
		f.t.Errorf("%s: the simulator is booted: %v, want %v", when, s.booted, wantBooted)
	}
	if s.running != "" {
		f.t.Errorf("%s: %s still runs", when, s.running)
	}
	for _, c := range f.companions {
		if c.isRunning() {
			f.t.Errorf("%s: an idb_companion still runs", when)
		}
		if !c.client.isClosed() {
			f.t.Errorf("%s: a connection to idb_companion is still open", when)
		}
	}
	for _, window := range f.windows {
		if window.Err() == nil {
			f.t.Errorf("%s: the window is still open", when)
		}
	}
}

type fakeCompanion struct {
	udid   string
	client *fakeIDBClient
	once   sync.Once
	done   chan struct{}
	err    error
}

func (c *fakeCompanion) Done() <-chan struct{} { return c.done }
func (c *fakeCompanion) Err() error            { <-c.done; return c.err }
func (c *fakeCompanion) Stop() error           { c.end(nil); return nil }

func (c *fakeCompanion) end(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.done)
	})
}

func (c *fakeCompanion) isRunning() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}
