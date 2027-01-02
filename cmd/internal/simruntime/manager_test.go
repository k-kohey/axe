package simruntime

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// On a Mac where axe has never run, there is no device set, and simctl does not create one.
func TestManager_FirstUse(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		mac.setPath = filepath.Join(t.TempDir(), "axe", "Simulator Devices")
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		mac.create(m)
	})
}

func TestSession_WithoutReuse(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		app := mac.app("v1")
		for range 2 {
			m := mac.manager(false)
			id := mac.start(m, app)
			mac.expectCalls("start", boot, connect, install, launch)
			if !mac.isLocked(testUDID) {
				t.Error("the simulator is not locked during the session")
			}
			if err := m.StopSession(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			mac.expectCalls("stop", terminate, shutdown)
			mac.expectReleased("stop", false)
		}
	})
}

func TestSession_WithReuse(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		app := mac.app("v1")
		writeFile(t, mac.defaultsFile(testBundleID), defaultsFile("old"))
		run := func(name string, reuse bool, app string, wantStart, wantStop []string) {
			t.Helper()
			mac.simulators[testUDID].defaults[testBundleID] = defaultsFile("new")
			m := mac.manager(reuse)
			id := mac.start(m, app)
			mac.expectCalls(name+" start", wantStart...)
			m.Shutdown(t.Context())
			mac.expectCalls(name+" stop", wantStop...)
			mac.expectReleased(name, reuse)
			if _, err := m.GetSession(id); err == nil {
				t.Errorf("%s: the session still exists", name)
			}
		}

		run("first", true, app, []string{boot, connect, install, launch}, []string{terminate})
		run("same app", true, app, []string{connect, terminate, launch}, []string{terminate})
		run("app of the same size from another checkout", true, mac.app("v2"),
			[]string{connect, terminate, export, install, launch}, []string{terminate})
		run("fresh", false, mac.app("v2"),
			[]string{shutdown, boot, connect, install, launch}, []string{terminate, shutdown})
		run("simulator is off, app is the same", true, mac.app("v2"),
			[]string{boot, connect, launch}, []string{terminate})
	})
}

func TestCreateSession_WithAnApp(t *testing.T) {
	t.Parallel()
	app := newApp(t, "v1")
	tests := map[string]struct {
		target LaunchTarget
		want   []string
	}{
		"bundle":                     {LaunchTarget{AppBundle: &AppBundle{Path: app}}, []string{boot, connect, install, launch}},
		"bundle with its identifier": {LaunchTarget{AppBundle: &AppBundle{Path: app, BundleID: testBundleID}}, []string{boot, connect, install, launch}},
		"installed app":              {LaunchTarget{InstalledApp: &InstalledApp{BundleID: testBundleID}}, []string{boot, connect, launch}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				if tt.target.InstalledApp != nil {
					mac.simulators[testUDID].app = app
				}
				m := mac.manager(false)
				defer m.Shutdown(t.Context())
				info, err := m.CreateSession(t.Context(), CreateSessionRequest{
					DeviceType: testDeviceType, Runtime: testRuntime, Target: tt.target,
				})
				if err != nil {
					t.Fatal(err)
				}
				mac.expectCalls("start", tt.want...)
				want := SessionInfo{
					ID: info.ID, DeviceUDID: testUDID, DeviceType: testDeviceType, Runtime: testRuntime,
					State: SessionRunning, BundleID: testBundleID, ScreenWidth: 390, ScreenHeight: 844,
				}
				if *info != want {
					t.Errorf("session = %+v, want %+v", *info, want)
				}
				if again, err := m.GetSession(info.ID); err != nil || *again != want {
					t.Errorf("GetSession() = %+v, %v, want %+v", again, err, want)
				}
			})
		})
	}
}

// Whatever goes wrong, and whenever the user gives up: no process and no simulator stays behind.
func TestCreateSession_LeavesNothingBehindWithoutASession(t *testing.T) {
	t.Parallel()
	app := newApp(t, "v1")
	tests := map[string]struct {
		breaking func(*fakeMac)
		request  func(*CreateSessionRequest)
	}{
		"boot fails":               {func(mac *fakeMac) { mac.failNext(boot, 4) }, nil},
		"boot is canceled":         {func(mac *fakeMac) { mac.hangNext(boot) }, nil},
		"connection fails":         {func(mac *fakeMac) { mac.failNext(connect, 1) }, nil},
		"connection is canceled":   {func(mac *fakeMac) { mac.hangNext(connect) }, nil},
		"installation fails":       {func(mac *fakeMac) { mac.failNext(install, 1) }, nil},
		"installation is canceled": {func(mac *fakeMac) { mac.hangNext(install) }, nil},
		"launch fails":             {func(mac *fakeMac) { mac.failNext(launch, 1) }, nil},
		"launch is canceled":       {func(mac *fakeMac) { mac.hangNext(launch) }, nil},
		"no such simulator":        {nil, func(r *CreateSessionRequest) { r.DeviceUDID = "DEVICE-3" }},
	}
	for name, tt := range tests {
		for _, reuse := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				withFakeMac(t, func(t *testing.T, mac *fakeMac) {
					m := mac.manager(reuse)
					defer m.Shutdown(t.Context())
					request := CreateSessionRequest{
						DeviceUDID: testUDID, NoHeadless: true, Target: LaunchTarget{AppBundle: &AppBundle{Path: app}},
					}
					if tt.request != nil {
						tt.request(&request)
					}
					if tt.breaking != nil {
						tt.breaking(mac)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
					defer cancel()
					if info, err := m.CreateSession(ctx, request); err == nil {
						t.Errorf("session = %+v, want an error", info)
					}
					mac.expectReleased("after the error", false)
					if len(m.sessions) > 0 {
						t.Error("the manager still has the session")
					}
				})
			})
		}
	}
}

func TestCreateSession_CanceledBetweenTwoSteps(t *testing.T) {
	t.Parallel()
	for name, breaking := range map[string]func(mac *fakeMac, cancel func()){
		"before another attempt to boot": func(mac *fakeMac, cancel func()) {
			mac.failNext(boot, 1)
			mac.onNext(shutdown, func(context.Context) error { cancel(); return nil })
		},
		"when the session is ready": func(mac *fakeMac, cancel func()) {
			mac.onNext(connect, func(context.Context) error { cancel(); return nil })
		},
	} {
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			m := mac.manager(false)
			ctx, cancel := context.WithCancel(t.Context())
			breaking(mac, cancel)
			if info, err := m.CreateSession(ctx, CreateSessionRequest{DeviceUDID: testUDID}); !errors.Is(err, context.Canceled) {
				t.Errorf("%s: CreateSession() = %+v, %v, want that it is canceled", name, info, err)
			}
			mac.expectReleased(name, false)
		})
	}
}

// The start of a session is over with its context. The session is not.
func TestSession_OutlivesTheContextOfItsCreation(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		ctx, cancel := context.WithCancel(t.Context())
		info, err := m.CreateSession(ctx, CreateSessionRequest{DeviceUDID: testUDID, NoHeadless: true})
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		if len(mac.windows) != 1 || mac.windows[0].Err() != nil {
			t.Error("the session has no window")
		}
		if data, err := m.Screenshot(t.Context(), info.ID); err != nil || string(data) != "png" {
			t.Errorf("Screenshot() = %q, %v", data, err)
		}

		// The caller of StopSession may be gone as well, as when a program ends.
		if err := m.StopSession(ctx, info.ID); err != nil {
			t.Fatal(err)
		}
		mac.expectReleased("stop", false)
	})
}

func TestShutdown_EndsASessionThatIsStarting(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		ready := make(chan struct{})
		mac.onNext(connect, func(context.Context) error { <-ready; return nil })
		failed := make(chan error)
		go func() {
			_, err := m.CreateSession(context.Background(), CreateSessionRequest{DeviceUDID: testUDID})
			failed <- err
		}()
		synctest.Wait()
		mac.simulators[testUDID].booted = true
		m.Shutdown(t.Context())
		mac.simulators[testUDID].booted = true // the connection was faster than the shutdown
		close(ready)
		if err := <-failed; err == nil {
			t.Error("CreateSession() has returned a session that the manager does not know")
		}
		synctest.Wait()
		for _, d := range mac.devices {
			if d.isRunning() {
				t.Error("a connection is still open")
			}
		}
	})
}

func TestCreateSession_RejectsIncompleteRequests(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		for want, request := range map[string]CreateSessionRequest{
			"device type":     {Runtime: testRuntime},
			"runtime":         {DeviceType: testDeviceType},
			"app bundle path": {DeviceUDID: testUDID, Target: LaunchTarget{AppBundle: &AppBundle{BundleID: testBundleID}}},
			"bundle id":       {DeviceUDID: testUDID, Target: LaunchTarget{InstalledApp: &InstalledApp{}}},
			"Info.plist":      {DeviceUDID: testUDID, Target: LaunchTarget{AppBundle: &AppBundle{Path: t.TempDir()}}},
		} {
			if _, err := m.CreateSession(t.Context(), request); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), want) {
				t.Errorf("without a %s: %v", want, err)
			}
		}
		mac.expectCalls("incomplete requests")
	})
}

// Methods for a session fail if there is none, or an argument is missing.
func TestManager_RejectsUnusableCalls(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		ctx := t.Context()
		calls := map[string]func(id, argument string) error{
			"InstallApp":      func(id, path string) error { return m.InstallApp(ctx, id, path) },
			"LaunchApp":       func(id, app string) error { _, err := m.LaunchApp(ctx, id, app, nil, nil); return err },
			"TerminateApp":    func(id, app string) error { return m.TerminateApp(ctx, id, app) },
			"GetSession":      func(id, _ string) error { _, err := m.GetSession(id); return err },
			"StartOver":       func(id, _ string) error { _, err := m.StartOver(ctx, id); return err },
			"SendInput":       func(id, _ string) error { return m.SendInput(ctx, id, InputEvent{Text: "a"}) },
			"Screenshot":      func(id, _ string) error { _, err := m.Screenshot(ctx, id); return err },
			"SubscribeEvents": func(id, _ string) error { _, err := m.SubscribeEvents(ctx, id); return err },
			"WatchVideo":      func(id, _ string) error { _, err := m.WatchVideo(ctx, id, 30); return err },
			"StopSession":     func(id, _ string) error { return m.StopSession(ctx, id) },
		}
		for name, call := range calls {
			if err := call("unknown", testBundleID); !errors.Is(err, ErrSessionNotFound) || !strings.Contains(err.Error(), "unknown") {
				t.Errorf("%s of an unknown session: %v", name, err)
			}
		}

		id := mac.start(m, mac.app("v1"))
		mac.calls()
		for _, name := range []string{"InstallApp", "LaunchApp", "TerminateApp"} {
			if err := calls[name](id, ""); !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("%s without an app: %v", name, err)
			}
		}
		mac.expectCalls("calls without an app")

		// The restart failed, so that the session has lost its connection.
		s, err := m.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.disconnect(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"SendInput", "Screenshot", "WatchVideo"} {
			if err := calls[name](id, ""); err == nil {
				t.Errorf("%s works without a connection", name)
			}
		}
		m.Shutdown(ctx)
	})
}

func TestLaunchApp(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.start(m, mac.app("v1"))
		env := map[string]string{"SIMCTL_CHILD_HOGE": "1"}
		pid, err := m.LaunchApp(t.Context(), id, testBundleID, env, []string{"-a", "b"})
		if err != nil || pid != testPID {
			t.Errorf("LaunchApp() = %d, %v, want %d", pid, err, testPID)
		}
		got := mac.launches[len(mac.launches)-1]
		if !maps.Equal(got.env, env) || !slices.Equal(got.args, []string{"-a", "b"}) {
			t.Errorf("launched with %v", got)
		}

		mac.failNext(launch, 1)
		if _, err := m.LaunchApp(t.Context(), id, testBundleID, nil, nil); err == nil {
			t.Error("a launch that failed is not reported")
		}
		if err := m.TerminateApp(t.Context(), id, testBundleID); err != nil {
			t.Error(err)
		}
		if mac.simulators[testUDID].running != "" {
			t.Error("the app still runs")
		}
		if err := m.TerminateApp(t.Context(), id, testBundleID); err == nil {
			t.Error("the app did not run, but this is not reported")
		}
	})
}

// A hanging simulator must not block the caller, who mostly does not know whether the app runs.
func TestTerminateApp_GivesUp(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.start(m, mac.app("v1"))
		mac.hangNext(terminate)
		start := time.Now()
		if err := m.TerminateApp(t.Context(), id, testBundleID); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("TerminateApp() = %v, want a timeout", err)
		}
		if waited := time.Since(start); waited > time.Minute {
			t.Errorf("waited for %v", waited)
		}
	})
}

// Without a limit, axe would wait forever for a simulator that hangs. But on an overloaded Mac,
// one that works can take minutes for every step too.
func TestManager_WaitsLongButNotForever(t *testing.T) {
	t.Parallel()
	start := func(mac *fakeMac) error {
		m := mac.manager(false)
		defer m.Shutdown(mac.t.Context())
		_, err := m.CreateSession(mac.t.Context(), CreateSessionRequest{
			DeviceUDID: testUDID, Target: LaunchTarget{AppBundle: &AppBundle{Path: mac.app("v1")}},
		})
		return err
	}
	for command, want := range map[string]string{
		install: "simctl install", launch: "simctl launch",
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				mac.onNext(command, func(ctx context.Context) error {
					select {
					case <-time.After(5 * time.Minute):
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				if err := start(mac); err != nil {
					t.Errorf("a slow simulator: %v", err)
				}
				mac.hangNext(command)
				if err := start(mac); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrNoAnswer) ||
					!strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "no answer within") {
					t.Errorf("a simulator that hangs: %v, want that %q has timed out", err, want)
				}
			})
		})
	}
	t.Run("screenshot", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			m := mac.manager(false)
			defer m.Shutdown(t.Context())
			id := mac.create(m)
			mac.device().hangs = true
			if _, err := m.Screenshot(t.Context(), id); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrNoAnswer) ||
				!strings.Contains(err.Error(), "screenshot: no answer within") {
				t.Errorf("a simulator that hangs: %v, want a timeout", err)
			}
			impatient, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if _, err := m.Screenshot(impatient, id); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoAnswer) {
				t.Errorf("a caller that gives up early: %v, want a timeout that does not blame the simulator", err)
			}
		})
	})
}

func TestManager_LeavesOtherSimulatorsAlone(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		first := mac.manager(false)
		id := mac.start(first, mac.app("v1"))

		second := mac.manager(false)
		if _, err := second.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID}); err == nil {
			t.Error("two sessions share a simulator")
		}
		info, err := second.CreateSession(t.Context(), CreateSessionRequest{DeviceType: testDeviceType, Runtime: testRuntime})
		if err != nil {
			t.Fatal(err)
		}
		if info.DeviceUDID != otherUDID {
			t.Errorf("the second session uses %s, want the unused %s", info.DeviceUDID, otherUDID)
		}
		second.Shutdown(t.Context())
		if mac.simulators[otherUDID].booted {
			t.Error("the simulator of the second session still runs")
		}
		if s := mac.simulators[testUDID]; !s.booted || s.running == "" {
			t.Error("the first session has lost its simulator or its app")
		}
		if info, err := first.GetSession(id); err != nil || info.State != SessionRunning {
			t.Errorf("first session = %+v, %v", info, err)
		}
		first.Shutdown(t.Context())
		mac.expectReleased("stop", false)
	})
}

func TestListDevices(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		got, err := mac.manager(false).ListDevices(t.Context())
		want := []DeviceType{{
			Identifier: testDeviceType, Name: "iPhone 16 Pro",
			Runtimes: []Runtime{{Identifier: testRuntime, Name: "iOS 18.0"}},
		}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ListDevices() = %+v, %v, want %+v", got, err, want)
		}
	})
}

func TestStopSession_StopsOnlyOne(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		id := mac.create(m)
		other, err := m.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: otherUDID})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.StopSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Screenshot(t.Context(), other.ID); err != nil || !mac.simulators[otherUDID].booted {
			t.Errorf("the other session has ended too: %v", err)
		}
		m.Shutdown(t.Context())
		if mac.simulators[otherUDID].booted {
			t.Error("Shutdown has not ended the other session")
		}
	})
}

// A process that was killed leaves its simulator booted. The next manager cleans up, unless it is
// told not to.
func TestNew_StopsOrphans(t *testing.T) {
	t.Parallel()
	for _, skip := range []bool{false, true} {
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.simulators[testUDID].booted = true
			_, err := New(t.Context(), WithDeviceSetPath(mac.setPath), WithSkipOrphanCleanup(skip),
				func(m *RuntimeManager) { m.simctl, m.tools = mac, mac.tools() })
			if err != nil {
				t.Fatal(err)
			}
			if booted := mac.simulators[testUDID].booted; booted != skip {
				t.Errorf("skip %v: the orphan is booted: %v", skip, booted)
			}
		})
	}
}

// Shutdown also deletes simulators that axe has made and that were not used for weeks, as they take a
// lot of space. Those that were there before belong to the user.
func TestShutdown_DeletesSimulatorsThatNobodyUses(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		for range 3 { // one more than there are simulators
			if _, err := m.CreateSession(t.Context(), CreateSessionRequest{DeviceType: testDeviceType, Runtime: testRuntime}); err != nil {
				t.Fatal(err)
			}
		}
		m.Shutdown(t.Context())
		if len(mac.deleted) > 0 {
			t.Errorf("deleted %v right after the use", mac.deleted)
		}
		time.Sleep(60 * 24 * time.Hour)
		mac.manager(false).Shutdown(t.Context())
		if !slices.Equal(mac.deleted, []string{cloneUDID}) {
			t.Errorf("deleted %v, want only the one that axe has made", mac.deleted)
		}
	})
}

// The next session would start with a finger on the screen, or with a simulator that hangs.
func TestStopSession_DoesNotLeaveABrokenSimulator(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(true)
		id := mac.start(m, mac.app("v1"))
		mac.device().stopErr = errors.New("the input hangs")
		if err := m.StopSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		mac.expectReleased("stop", false)
	})
}

// A simulator that another session left running may be broken. One restart has to help.
func TestReusedSimulator_IsRestartedOnceIfBroken(t *testing.T) {
	t.Parallel()
	restart := []string{shutdown, boot, connect}
	tests := map[string]struct {
		breaking func(*fakeMac)
		app      string // v1 is installed
		want     []string
	}{
		"works":            {func(*fakeMac) {}, "v1", []string{connect, terminate, launch}},
		"cannot connect":   {func(mac *fakeMac) { mac.failNext(connect, 1) }, "v1", slices.Concat([]string{connect}, restart, []string{launch})},
		"connecting hangs": {func(mac *fakeMac) { mac.hangNext(connect) }, "v1", slices.Concat([]string{connect}, restart, []string{launch})},
		"processes in the simulator hang": {func(mac *fakeMac) { mac.hangNext(terminate) }, "v1",
			slices.Concat([]string{connect, terminate}, restart, []string{launch})},
		"installation fails": {func(mac *fakeMac) { mac.failNext(install, 1) }, "v2",
			slices.Concat([]string{connect, terminate, install}, restart, []string{install, launch})},
		"installation hangs": {func(mac *fakeMac) { mac.hangNext(install) }, "v2",
			slices.Concat([]string{connect, terminate, install}, restart, []string{install, launch})},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				mac.leaveRunning(mac.app("v1"))
				tt.breaking(mac)
				m := mac.manager(true)
				id := mac.start(m, mac.app(tt.app))
				mac.expectCalls("start", tt.want...)
				running := 0
				for _, d := range mac.devices {
					if d.isRunning() {
						running++
					}
				}
				if running != 1 {
					t.Errorf("%d connections are open, want only the one of the session", running)
				}
				if err := m.StopSession(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				mac.expectReleased("stop", true)
			})
		})
	}
}

func TestReusedSimulator_IsNotRestartedForever(t *testing.T) {
	t.Parallel()
	t.Run("connection", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.leaveRunning(mac.app("v1"))
			mac.failNext(connect, 9)
			if _, err := mac.manager(true).CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID}); err == nil {
				t.Error("CreateSession() succeeded without a connection")
			}
			mac.expectCalls("start", connect, shutdown, boot, connect, shutdown)
			mac.expectReleased("after the error", false)
		})
	})
	t.Run("installation", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.leaveRunning(mac.app("v1"))
			mac.failNext(install, 9)
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			id := mac.create(m)
			mac.calls()
			if err := m.InstallApp(t.Context(), id, mac.app("v2")); err == nil {
				t.Error("InstallApp() succeeded although simctl failed")
			}
			mac.expectCalls("installation", install, shutdown, boot, connect, install)
		})
	})
	t.Run("the restart fails", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.leaveRunning(mac.app("v1"))
			mac.failNext(connect, 1)
			mac.failNext(shutdown, 1)
			if _, err := mac.manager(true).CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID}); err == nil {
				t.Error("CreateSession() uses a simulator that could not be restarted")
			}
			mac.expectReleased("after the error", false)
		})
	})
}

// The user does not want to wait for a restart after giving up.
func TestReusedSimulator_IsNotRestartedAfterACancellation(t *testing.T) {
	t.Parallel()
	for _, step := range []string{connect, terminate, install} {
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.leaveRunning(mac.app("v1"))
			mac.hangNext(step)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			m := mac.manager(true)
			if _, err := m.CreateSession(ctx, CreateSessionRequest{
				DeviceUDID: testUDID, Target: LaunchTarget{AppBundle: &AppBundle{Path: mac.app("v2")}},
			}); err == nil {
				t.Errorf("%s: CreateSession() succeeded although it was canceled", step)
			}
			if slices.Contains(mac.calls(), boot) {
				t.Errorf("%s: the simulator was restarted", step)
			}
		})
	}
}

func TestBoot(t *testing.T) {
	t.Parallel()
	// A boot that failed may go on in the background, which must not pass for a success.
	t.Run("shuts down before it tries again", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.failNext(boot, 3)
			mac.failNext(shutdown, 1) // mostly because nothing was booted
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			mac.create(m)
			mac.expectCalls("start", boot, shutdown, boot, shutdown, boot, shutdown, boot, connect)
		})
	})
	t.Run("gives up", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			mac.failNext(boot, 99)
			_, err := mac.manager(true).CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID})
			if err == nil || !strings.Contains(err.Error(), "it failed") {
				t.Errorf("err = %v, want the reason", err)
			}
			mac.expectCalls("start", boot, shutdown, boot, shutdown, boot, shutdown, boot, shutdown)
		})
	})
}

func TestStopSession_KeepsOnlySimulatorsThatWork(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		use        func(mac *fakeMac, m *RuntimeManager)
		want       []string
		wantBooted bool
	}{
		"launched an app": {func(mac *fakeMac, m *RuntimeManager) { mac.start(m, mac.app("v1")) },
			[]string{terminate}, true},
		"the app has ended": {func(mac *fakeMac, m *RuntimeManager) {
			mac.start(m, mac.app("v1"))
			mac.simulators[testUDID].running = ""
		}, []string{terminate}, true},
		"hangs": {func(mac *fakeMac, m *RuntimeManager) {
			mac.start(m, mac.app("v1"))
			mac.hangNext(terminate)
		}, []string{terminate, shutdown}, false},
		"never launched an app": {func(mac *fakeMac, m *RuntimeManager) { mac.create(m) },
			[]string{shutdown}, false},
		"reused, but the app does not build": {func(mac *fakeMac, m *RuntimeManager) {
			mac.leaveRunning(mac.app("v1"))
			mac.create(m)
		}, nil, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				m := mac.manager(true)
				tt.use(mac, m)
				mac.calls()
				m.Shutdown(t.Context())
				mac.expectCalls("stop", tt.want...)
				mac.expectReleased("stop", tt.wantBooted)
			})
		})
	}
}

func TestStartOver(t *testing.T) {
	t.Parallel()
	expect := func(t *testing.T, mac *fakeMac, m *RuntimeManager, id string, want bool, wantCalls ...string) {
		t.Helper()
		mac.calls()
		if again, err := m.StartOver(t.Context(), id); err != nil || again != want {
			t.Errorf("StartOver() = %v, %v; want %v", again, err, want)
		}
		mac.expectCalls("start over", wantCalls...)
	}

	t.Run("nothing was reused", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			expect(t, mac, m, mac.start(m, mac.app("v1")), false)
		})
	})
	t.Run("the simulator cannot launch the app", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			app := mac.app("v1")
			mac.leaveRunning(app)
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			id := mac.create(m)
			if err := m.InstallApp(t.Context(), id, app); err != nil {
				t.Fatal(err)
			}
			mac.hangNext(launch)
			if _, err := m.LaunchApp(t.Context(), id, testBundleID, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("LaunchApp() = %v, want a timeout", err)
			}
			expect(t, mac, m, id, true, shutdown, boot, connect, install)
			expect(t, mac, m, id, false)
		})
	})
	t.Run("another app was installed", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			app := mac.app("v1")
			mac.leaveRunning(app)
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			id := mac.create(m)
			for _, app := range []string{app, mac.app("v2")} { // the first one is reused, but outdated
				if err := m.InstallApp(t.Context(), id, app); err != nil {
					t.Fatal(err)
				}
			}
			expect(t, mac, m, id, true, shutdown, boot, connect)
		})
	})
	t.Run("the preview does not come up", func(t *testing.T) {
		t.Parallel()
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			app := mac.app("v1")
			mac.leaveRunning(app)
			writeFile(t, mac.defaultsFile(testBundleID), defaultsFile("old"))
			mac.simulators[testUDID].defaults[testBundleID] = defaultsFile("new")
			m := mac.manager(true)
			defer m.Shutdown(t.Context())
			id := mac.start(m, app)
			// The launch has shown that the simulator works.
			expect(t, mac, m, id, true, export, install)
			expect(t, mac, m, id, false)
		})
	})
	t.Run("fails", func(t *testing.T) {
		t.Parallel()
		for _, command := range []string{shutdown, boot, connect, install} {
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				app := mac.app("v1")
				mac.leaveRunning(app)
				m := mac.manager(true)
				id := mac.create(m)
				if err := m.InstallApp(t.Context(), id, app); err != nil {
					t.Fatal(err)
				}
				mac.failNext(command, 4)
				if _, err := m.StartOver(t.Context(), id); err == nil {
					t.Errorf("%s failed, but StartOver() did not", command)
				}
				clear(mac.next)
				m.Shutdown(t.Context())
				mac.expectReleased("stop after a failed "+command, false)
			})
		}
	})
}

// Simulators of Xcode's own set belong to the user, who may use them at the same time.
func TestSession_XcodeDeviceSet(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		mac.setPath = ""
		mac.simulators[testUDID].booted = true
		m := mac.manager(true)
		id := mac.start(m, mac.app("v1"))
		mac.expectCalls("start", boot, connect, install, launch)
		if err := m.StopSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		mac.expectCalls("stop", terminate) // the app belongs to the session

		// The simulator has kept running, so the app of the last session may have stored something.
		writeFile(t, mac.defaultsFile(testBundleID), defaultsFile("old"))
		mac.simulators[testUDID].defaults[testBundleID] = defaultsFile("new")
		mac.start(m, mac.app("v2"))
		mac.expectCalls("next session", boot, connect, export, install, launch)
		m.Shutdown(t.Context())

		mac.calls()
		mac.failNext(connect, 1)
		if _, err := m.CreateSession(t.Context(), CreateSessionRequest{DeviceUDID: testUDID, NoHeadless: true}); err == nil {
			t.Error("CreateSession() succeeded without a connection")
		}
		mac.expectCalls("failed start", boot, connect)
		if !mac.simulators[testUDID].booted {
			t.Error("the simulator was shut down")
		}
	})
}

// The UserDefaults of the app, one file per domain.
func defaultsFile(value string) string {
	return `<plist version="1.0"><dict><key>hoge</key><string>` + value + `</string></dict></plist>`
}

func (f *fakeMac) defaultsFile(domain string) string {
	return filepath.Join(f.simulators[testUDID].data, "Library", "Preferences", domain+".plist")
}

// Installing an app again only keeps the UserDefaults that are on disk.
func TestInstallApp_WritesDefaultsBeforeItReplacesAnApp(t *testing.T) {
	t.Parallel()
	const (
		suite = "hoge.suite"
		empty = `<plist version="1.0"><dict/></plist>`
		array = `<plist version="1.0"><array/></plist>`
		none  = "" // no file, or nothing in memory
	)
	type files map[string]string // by domain
	tests := map[string]struct {
		onDisk, inMemory, want files
		fails                  bool
		wantExports            int
	}{
		"new values": {onDisk: files{testBundleID: defaultsFile("old"), suite: defaultsFile("old")},
			inMemory: files{testBundleID: defaultsFile("new"), suite: defaultsFile("new")},
			want:     files{testBundleID: defaultsFile("new"), suite: defaultsFile("new")}, wantExports: 2},
		"first value, which iOS has not written yet": {want: files{testBundleID: none}},
		"files without UserDefaults of the app": {onDisk: files{"other": array, ".GlobalPreferences": defaultsFile("old")},
			inMemory: files{"other": defaultsFile("new"), ".GlobalPreferences": defaultsFile("new")},
			want:     files{"other": array, ".GlobalPreferences": defaultsFile("old")}},
		"the export fails": {onDisk: files{testBundleID: defaultsFile("old")}, fails: true,
			want: files{testBundleID: defaultsFile("old")}, wantExports: 1},
		"the export writes nothing": {onDisk: files{testBundleID: defaultsFile("old")},
			want: files{testBundleID: defaultsFile("old")}, wantExports: 1},
		"the domain is not found": {onDisk: files{testBundleID: defaultsFile("old")}, inMemory: files{testBundleID: empty},
			want: files{testBundleID: defaultsFile("old")}, wantExports: 1},
		// The command makes iOS write the values too, so that the file is empty then.
		"the last value was deleted": {onDisk: files{testBundleID: empty}, inMemory: files{testBundleID: empty},
			want: files{testBundleID: empty}, wantExports: 1},
	}
	for name, tt := range tests {
		for _, reuse := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				withFakeMac(t, func(t *testing.T, mac *fakeMac) {
					m := mac.manager(reuse)
					defer m.Shutdown(t.Context())
					id := mac.start(m, mac.app("v1"))
					mac.calls()
					for domain, content := range tt.onDisk {
						writeFile(t, mac.defaultsFile(domain), content)
					}
					mac.simulators[testUDID].defaults = tt.inMemory
					if tt.fails {
						mac.failNext(export, 1)
					}

					if err := m.InstallApp(t.Context(), id, mac.app("v2")); err != nil {
						t.Fatal(err)
					}
					mac.expectCalls("rebuild", append(slices.Repeat([]string{export}, tt.wantExports), install)...)
					for domain, want := range tt.want {
						if got, _ := os.ReadFile(mac.defaultsFile(domain)); string(got) != want {
							t.Errorf("%s has %s, want %s", domain, got, want)
						}
					}
					if left, _ := filepath.Glob(mac.defaultsFile("*") + "?*"); len(left) > 0 {
						t.Errorf("left behind: %v", left)
					}
				})
			})
		}
	}
}

func TestInstallApp_ReportsAppThatCannotBeInstalled(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(true)
		defer m.Shutdown(t.Context())
		id := mac.start(m, mac.app("v1"))
		mac.calls()
		mac.failNext(install, 1)
		if err := m.InstallApp(t.Context(), id, mac.app("v2")); err == nil || errors.Is(err, ErrInvalidArgument) {
			t.Errorf("InstallApp() = %v, want an error that does not blame the request", err)
		}
		mac.expectCalls("installation in a session that works", install)
		if err := m.InstallApp(t.Context(), id, t.TempDir()); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("InstallApp of a directory without an app: %v", err)
		}
	})
}
