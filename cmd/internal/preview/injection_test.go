package preview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/storehook"
)

const injectionTestSource = `import SwiftUI
struct HogeView: View {
    var body: some View { Text("Hello") }
}
#Preview { HogeView() }
`

// writeTestRules writes and loads a rules file with one rule for url.
func writeTestRules(t *testing.T, url string) (string, *nethook.Rules) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.json")
	rewriteTestRules(t, path, url)
	rules, err := nethook.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, rules
}

func rewriteTestRules(t *testing.T, path, url string) {
	t.Helper()
	if err := os.WriteFile(path, fmt.Appendf(nil, `{"rules": [{"url": %q, "fail": "timedOut"}]}`, url), 0o600); err != nil {
		t.Fatal(err)
	}
}

// thunkIn returns the thunk that an app launched with env loads.
func thunkIn(t *testing.T, env map[string]string) string {
	t.Helper()
	libraries := strings.Split(env["SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"], ":")
	return libraries[len(libraries)-1]
}

// planIn returns what nethook reads in an app launched with env.
func planIn(t *testing.T, env map[string]string) string {
	t.Helper()
	plan, err := os.ReadFile(env["SIMCTL_CHILD_NETHOOK_PLAN"])
	if err != nil {
		t.Fatal(err)
	}
	return string(plan)
}

// injectionCases runs test once without and once with network rules. check
// asserts what one launch of the app has to receive in that case. live tells
// whether the preview keeps running, so that other commands can change it.
func injectionCases(t *testing.T, live bool, test func(t *testing.T, rules *nethook.Rules, check func(t *testing.T, env map[string]string))) {
	const (
		libraries = "SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"
		plan      = "SIMCTL_CHILD_NETHOOK_PLAN"
	)
	standard := []string{"SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH", libraries, "SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG"}

	check := func(t *testing.T, env map[string]string, wantKeys, wantLibraries []string) {
		t.Helper()
		if live {
			wantKeys = append(slices.Clone(wantKeys), "SIMCTL_CHILD_STOREHOOK_SOCKET")
			wantLibraries = append(wantLibraries, "storehook.dylib")
		}
		if got := slices.Sorted(maps.Keys(env)); !slices.Equal(got, slices.Sorted(slices.Values(wantKeys))) {
			t.Errorf("launch variables = %v, want %v", got, wantKeys)
		}
		got := strings.Split(env[libraries], ":")
		if len(got) != len(wantLibraries)+1 {
			t.Fatalf("injected libraries = %v, want %v and the thunk", got, wantLibraries)
		}
		for i, want := range wantLibraries {
			if filepath.Base(got[i]) != want {
				t.Errorf("injected library %d = %q, want %q", i, got[i], want)
			}
		}
		if thunk := filepath.Base(got[len(got)-1]); !strings.HasPrefix(thunk, "thunk_") {
			t.Errorf("last injected library = %q, want the thunk", thunk)
		}
	}

	t.Run("without rules", func(t *testing.T) {
		test(t, nil, func(t *testing.T, env map[string]string) {
			t.Helper()
			check(t, env, standard, []string{"axe-preview-loader.dylib"})
		})
	})
	t.Run("with rules", func(t *testing.T) {
		_, rules := writeTestRules(t, "*")
		test(t, rules, func(t *testing.T, env map[string]string) {
			t.Helper()
			check(t, env, append(slices.Clone(standard), plan), []string{"axe-preview-loader.dylib", "nethook.dylib"})
			if _, err := os.Stat(env[plan]); err != nil {
				t.Errorf("the plan that the app has to read: %v", err)
			}
		})
	})
}

func TestSessionLaunchInjectsNetworkRules(t *testing.T) {
	t.Parallel()
	injectionCases(t, false, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
		dir := t.TempDir()
		pc, bs, copier := setupSimRuntimeStreamTestProject(t, dir)
		removeProjectCache(t, pc)
		runtime := newFakeSimRuntimeManager()
		sess, err := NewPreviewSession(t.Context(), SessionConfig{
			PC:             pc,
			DeviceUDID:     "FAKE-SESSION-DEVICE",
			Preparer:       sessionPreparer(t, pc, filepath.Join(dir, "build"), bs),
			NetworkRules:   rules,
			Toolchain:      &sessionToolchainRunner{sdkPathResult: "/fake/sdk"},
			AppRunner:      &fakeAppRunner{},
			Copier:         copier,
			RuntimeManager: runtime,
		})
		if err != nil {
			t.Fatalf("NewPreviewSession: %v", err)
		}
		t.Cleanup(sess.Close)
		startFakeSocket(t, sess)

		err = sess.CapturePreview(t.Context(), CaptureRequest{
			SourceFile:      writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource),
			PreviewSelector: "0",
		})
		if err != nil {
			t.Fatalf("CapturePreview: %v", err)
		}

		launches := takeLaunches(runtime)
		if len(launches) != 1 {
			t.Fatalf("launched %d times, want 1", len(launches))
		}
		check(t, launches[0].env)
	})
}

func TestServeLaunchInjectsNetworkRules(t *testing.T) {
	t.Parallel()
	injectionCases(t, true, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
		check(t, serveOneStream(t, hooks{rules: rules})[0].env)
	})
}

func TestServeStartsAStreamWithTheRulesOfThatMoment(t *testing.T) {
	t.Parallel()
	path, rules := writeTestRules(t, "https://hoge.invalid/at-start")
	rewriteTestRules(t, path, "https://hoge.invalid/later")

	if plan := planIn(t, serveOneStream(t, hooks{rules: rules})[0].env); !strings.Contains(plan, "invalid/later") {
		t.Errorf("plan = %s, want the rules that the file has now", plan)
	}
}

func TestServeKeepsTheThunkWhenTheRulesChange(t *testing.T) {
	t.Parallel()
	path, rules := writeTestRules(t, "https://hoge.invalid/one")
	launches := serveOneStream(t, hooks{rules: rules}, func() { rewriteTestRules(t, path, "https://hoge.invalid/two") })

	if before, after := thunkIn(t, launches[0].env), thunkIn(t, launches[1].env); before != after {
		t.Errorf("relaunched with %q, want %q", after, before)
	}
}

// serveOneStream runs serve with one stream and returns its launches. Every edit has
// to cause one more launch.
func serveOneStream(t *testing.T, h hooks, edits ...func()) []runtimeLaunchCall {
	t.Helper()
	dir := t.TempDir()
	pc, _, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	source := writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
	projectDirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(projectDirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}

	dirs, err := newPreviewDirs(pc.PrimaryPath(), "SIMRUNTIME-UDID")
	if err != nil {
		t.Fatal(err)
	}
	startFakeWatchSocket(t, dirs.Socket)

	runtime, stop := serveFile(t, pc, source, h, &fakeBuildRunner{fetchOutput: []byte(testModuleSettings)}, copier)
	waitForLaunches(t, runtime, 1)
	for i, edit := range edits {
		edit()
		waitForLaunches(t, runtime, i+2)
	}
	stop()
	return takeLaunches(runtime)
}

// testModuleSettings is what xcodebuild prints for the project of setupSimRuntimeStreamTestProject.
const testModuleSettings = "TARGET_NAME = TestModule\nPRODUCT_MODULE_NAME = TestModule\nFULL_PRODUCT_NAME = TestModule.app\n" +
	"PRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule\nIPHONEOS_DEPLOYMENT_TARGET = 17.0\n"

// serveFile starts serve with a stream for the file at source. stop waits until serve has ended.
func serveFile(t *testing.T, pc ProjectConfig, source string, h hooks, br BuildRunner, copier FileCopier) (runtime *fakeSimRuntimeManager, stop func()) {
	t.Helper()
	runtime = newFakeSimRuntimeManager()
	in, commands := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- runServeWithDeps(t.Context(), pc, h.rules, h.values, false, 32, 0, serviceDeps{
			in:  in,
			out: &syncBuffer{},
			runners: func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
				return br, &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}, &fakeAppRunner{}, copier, &errSourceLister{}
			},
			newRuntime: func(context.Context, string) (simruntime.Manager, error) { return runtime, nil },
			newWatcher: defaultServiceDeps(nil).newWatcher,
		})
	}()
	command := fmt.Sprintf(`{"streamId":"a","addStream":{"file":%q,"deviceType":"iPhone-16-Pro","runtime":"iOS-18-2"}}`, source)
	if _, err := fmt.Fprintln(commands, command); err != nil {
		t.Fatal(err)
	}
	return runtime, func() {
		t.Helper()
		_ = commands.Close()
		if err := <-served; err != nil {
			t.Fatalf("runServeWithDeps: %v", err)
		}
	}
}

// writeTestValues writes a values file with one value.
func writeTestValues(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, fmt.Appendf(nil, `{"defaults": [{"key": "session", "value": %q}]}`, value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func loadTestValues(t *testing.T, value string) (string, *storehook.Values) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "values.json")
	writeTestValues(t, path, value)
	values, err := storehook.LoadValues(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, values
}

func TestSessionStoresValuesAtEveryLaunch(t *testing.T) {
	t.Parallel()
	_, values := loadTestValues(t, "signed in")
	dir := t.TempDir()
	pc, bs, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	runtime := newFakeSimRuntimeManager()
	sess, err := NewPreviewSession(t.Context(), SessionConfig{
		PC:             pc,
		DeviceUDID:     "FAKE-VALUES-DEVICE",
		Preparer:       sessionPreparer(t, pc, filepath.Join(dir, "build"), bs),
		StoredValues:   values,
		Toolchain:      &sessionToolchainRunner{sdkPathResult: "/fake/sdk"},
		AppRunner:      &fakeAppRunner{},
		Copier:         copier,
		RuntimeManager: runtime,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	startFakeSocket(t, sess)

	source := writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
	for range 2 {
		sess.appLaunched = false // as after a crash
		if err := sess.CapturePreview(t.Context(), CaptureRequest{SourceFile: source, PreviewSelector: "0"}); err != nil {
			t.Fatal(err)
		}
	}
	launches := takeLaunches(runtime)
	if len(launches) != 2 {
		t.Fatalf("launched %d times, want 2", len(launches))
	}
	for i, launch := range launches {
		if !strings.Contains(launch.values, "signed in") {
			t.Errorf("launch %d got the values %q", i, launch.values)
		}
		if libraries := launch.env["SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"]; !strings.Contains(libraries, "storehook.dylib") {
			t.Errorf("launch %d injects %s", i, libraries)
		}
	}

	sess.Close()
	assertNoCopyOfValues(t, launches[0])
}

func TestCheckValues(t *testing.T) {
	t.Parallel()
	answer := func(content string) func(net.Conn) {
		return func(conn net.Conn) {
			_, _ = io.Copy(io.Discard, conn)
			_, _ = io.WriteString(conn, content)
		}
	}
	const response = `<plist version="1.0"><dict>%s</dict></plist>`
	tests := []struct {
		name string
		app  func(net.Conn) // nil if there is none
		want string         // in the error, or "" for none
	}{
		{"everything is stored", answer(fmt.Sprintf(response, "")), ""},
		{"something is not", answer(fmt.Sprintf(response, "<key>error</key><string>keychain[0]: denied</string>")), "keychain[0]: denied"},
		// A crash is reported as such elsewhere, not as a problem with the values.
		{"the app has crashed", nil, ""},
		{"the app crashes meanwhile", func(net.Conn) {}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "axe") // t.TempDir is too long for a socket
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			socket := filepath.Join(dir, "s")
			if tt.app != nil {
				listener, err := net.Listen("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				go func() {
					if conn, err := listener.Accept(); err == nil {
						tt.app(conn)
						_ = conn.Close()
					}
				}()
			}

			err = injection{storage: &hookedStorage{socket: socket, values: true}}.checkValues(t.Context())
			if tt.want == "" && err != nil {
				t.Errorf("checkValues() = %v, want no error", err)
			}
			if tt.want != "" && (!errors.Is(err, errStoredValues) || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("checkValues() = %v, want %q", err, tt.want)
			}
		})
	}
}

// assertNoCopyOfValues checks that the file with the values, which may be secrets, is gone.
func assertNoCopyOfValues(t *testing.T, launch runtimeLaunchCall) {
	t.Helper()
	path := launch.env["SIMCTL_CHILD_STOREHOOK_VALUES"]
	if _, err := os.Stat(path); path == "" || !os.IsNotExist(err) {
		t.Errorf("a copy of the values at %q: %v, want none", path, err)
	}
}

// A relaunch must not undo what the user has changed in the meantime.
func TestServeStoresValuesOnlyAtTheFirstLaunch(t *testing.T) {
	t.Parallel()
	rulesPath, rules := writeTestRules(t, "https://hoge.invalid/one")
	valuesPath, values := loadTestValues(t, "at the start of serve")
	writeTestValues(t, valuesPath, "at the start of the stream")

	launches := serveOneStream(t, hooks{rules: rules, values: values}, func() {
		rewriteTestRules(t, rulesPath, "https://hoge.invalid/two")
	})
	if got := launches[0].values; !strings.Contains(got, "at the start of the stream") {
		t.Errorf("the first launch got the values %q, want those that the file has now", got)
	}
	if path, ok := launches[1].env["SIMCTL_CHILD_STOREHOOK_VALUES"]; ok {
		t.Errorf("the second launch got the values in %s", path)
	}
	if launches[1].env["SIMCTL_CHILD_STOREHOOK_SOCKET"] == "" {
		t.Error("the second launch got no socket")
	}
	assertNoCopyOfValues(t, launches[0])
}

func TestServeShowsAPreviewDespiteAMistakeInTheValues(t *testing.T) {
	t.Parallel()
	path, values := loadTestValues(t, "valid")
	if err := os.WriteFile(path, []byte(`{"defaults": [{}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serveOneStream(t, hooks{values: values})[0].values; !strings.Contains(got, "valid") {
		t.Errorf("the launch got the values %q, want those from the start of serve", got)
	}
}

// The stream loop is entered directly, because only the relaunch matters here.
func TestRelaunchAfterRebuildInjectsNetworkRules(t *testing.T) {
	t.Parallel()
	injectionCases(t, true, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
		s, sm, bs, runtime := launchedStream(t, rules)
		startFakeWatchSocket(t, s.dirs.Socket)
		s.forceRebuildCh = make(chan struct{}, 1)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runStreamLoop(ctx, s, sm, bs, nil) }()
		s.forceRebuildCh <- struct{}{}
		waitForLaunches(t, runtime, 1)
		cancel()
		<-done
		check(t, takeLaunches(runtime)[0].env)
	})
}

// Each loop follows the file by itself, so all are run.
func TestChangedRulesRelaunchThePreview(t *testing.T) {
	t.Parallel()
	loops := map[string]func(ctx context.Context, s *stream, sm *StreamManager, bs *build.Settings) error{
		"serve": func(ctx context.Context, s *stream, sm *StreamManager, bs *build.Settings) error {
			return runStreamLoop(ctx, s, sm, bs, nil)
		},
		"watch": func(ctx context.Context, s *stream, sm *StreamManager, bs *build.Settings) error {
			wctx := watchContext{device: s.deviceUDID, injection: s.injection, networkRules: s.networkRules,
				toolchain: sm.toolchain, app: s.appRunner, copier: sm.copier, sources: sm.sources}
			return runWatcher(ctx, s.file, sm.pc, bs, s.dirs, wctx, s.ws, strings.NewReader(""), defaultServiceDeps(nil).newWatcher, nil)
		},
	}
	for name, loop := range loops {
		t.Run(name, func(t *testing.T) {
			path, rules := writeTestRules(t, "https://hoge.invalid/one")
			s, sm, bs, runtime := launchedStream(t, rules)

			// The app shows the result of a hot reload when the rules change.
			startFakeWatchSocket(t, s.dirs.Socket)
			if err := deploy(t.Context(), "/thunks/thunk_1.dylib", hotReloadedMessage, s.dirs, bs, watchContext{}, s.ws); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- loop(ctx, s, sm, bs) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("the loop ended with %v", err)
				}
			}()

			rewriteTestRules(t, path, "https://hoge.invalid/two")
			waitForLaunches(t, runtime, 1)
			env := takeLaunches(runtime)[0].env
			if plan := planIn(t, env); !strings.Contains(plan, "invalid/two") {
				t.Errorf("plan = %s, want the new rule", plan)
			}
			if libraries := env["SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"]; !strings.HasSuffix(libraries, "storehook.dylib:/thunks/thunk_1.dylib") {
				t.Errorf("injected libraries = %q, want the hooks and the thunk of the last hot reload", libraries)
			}

			// A mistake must not disturb the running preview. The next valid version proves
			// that the mistake was seen and skipped.
			if err := os.WriteFile(path, []byte(`{"rules": [{"url": "hoge"}]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second) // longer than the watcher needs to see it
			rewriteTestRules(t, path, "https://hoge.invalid/three")
			waitForLaunches(t, runtime, 2)
			launches := takeLaunches(runtime)
			if plan := planIn(t, launches[len(launches)-1].env); len(launches) != 2 || !strings.Contains(plan, "invalid/three") {
				t.Errorf("%d launches, plan = %s, want 2 and the last rule", len(launches), plan)
			}
		})
	}
}

func TestChangedRulesKeepTheThunkOfTheLastRebuild(t *testing.T) {
	t.Parallel()
	path, rules := writeTestRules(t, "https://hoge.invalid/one")
	s, sm, bs, runtime := launchedStream(t, rules)
	startFakeWatchSocket(t, s.dirs.Socket)
	s.forceRebuildCh = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runStreamLoop(ctx, s, sm, bs, nil) }()

	s.forceRebuildCh <- struct{}{}
	waitForLaunches(t, runtime, 1)
	rewriteTestRules(t, path, "https://hoge.invalid/two")
	waitForLaunches(t, runtime, 2)
	cancel()
	<-done

	launches := takeLaunches(runtime)
	rebuilt, relaunched := thunkIn(t, launches[0].env), thunkIn(t, launches[1].env)
	if rebuilt == "/thunks/thunk_0.dylib" || relaunched != rebuilt {
		t.Errorf("rebuilt with %q and relaunched with %q, want the same new thunk", rebuilt, relaunched)
	}
}

func TestChangedRulesAfterARebuildThatCouldNotLaunch(t *testing.T) {
	t.Parallel()
	path, rules := writeTestRules(t, "https://hoge.invalid/one")
	s, sm, bs, runtime := launchedStream(t, rules)
	startFakeWatchSocket(t, s.dirs.Socket)
	runtime.failLaunches = 1
	s.forceRebuildCh = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runStreamLoop(ctx, s, sm, bs, nil) }()

	s.forceRebuildCh <- struct{}{}
	waitForCondition(t, 5*time.Minute, func() bool { // see waitForLaunches
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		return runtime.failLaunches == 0
	})
	rewriteTestRules(t, path, "https://hoge.invalid/two")
	waitForLaunches(t, runtime, 1)
	s.forceRebuildCh <- struct{}{}
	waitForLaunches(t, runtime, 2)
	cancel()
	<-done

	launches := takeLaunches(runtime)
	rebuilt, next := thunkIn(t, launches[0].env), thunkIn(t, launches[1].env)
	if rebuilt == "/thunks/thunk_0.dylib" {
		t.Errorf("relaunched with %q, want the thunk that was compiled for the installed app", rebuilt)
	}
	if next == rebuilt {
		t.Errorf("compiled over %q while the app was running it", next)
	}
}

// The installed app is still the old one, so the thunk from before still fits it.
func TestThunkAfterAFailedDeploy(t *testing.T) {
	t.Parallel()
	s, _, bs, runtime := launchedStream(t, nil)
	before := s.ws.thunkDylib
	runtime.failLaunches = 1

	err := deploy(t.Context(), "/thunks/thunk_1.dylib", hotReloadedMessage, s.dirs, bs, watchContext{app: s.appRunner}, s.ws)
	if err == nil {
		t.Fatal("deploy succeeded, want the error of the launch")
	}
	if s.ws.thunkDylib != before {
		t.Errorf("thunk = %q, want %q", s.ws.thunkDylib, before)
	}
}

func TestChangedRulesSurviveAFailedLaunch(t *testing.T) {
	t.Parallel()
	path, rules := writeTestRules(t, "https://hoge.invalid/one")
	s, sm, bs, runtime := launchedStream(t, rules)
	startFakeWatchSocket(t, s.dirs.Socket)
	runtime.failLaunches = 1
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runStreamLoop(ctx, s, sm, bs, nil) }()

	rewriteTestRules(t, path, "https://hoge.invalid/two")
	waitForLaunches(t, runtime, 1)
	cancel()
	<-done
	if plan := planIn(t, takeLaunches(runtime)[0].env); !strings.Contains(plan, "invalid/two") {
		t.Errorf("plan = %s, want the new rule", plan)
	}
}

// launchedStream returns a stream as it is after the first launch of its app,
// which is not counted in the launches of the returned runtime.
func launchedStream(t *testing.T, rules *nethook.Rules) (*stream, *StreamManager, *build.Settings, *fakeSimRuntimeManager) {
	t.Helper()
	dir := t.TempDir()
	pc, bs, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	runtime := newFakeSimRuntimeManager()
	session, err := runtime.CreateSession(t.Context(), simruntime.CreateSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	toolchain := &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}
	sm := NewRuntimeStreamManager(runtime, protocol.NewEventWriter(&syncBuffer{}), pc, "", nil,
		&buildLog{}, &fakeBuildRunner{}, toolchain, &fakeAppRunner{}, copier, &errSourceLister{}, false, 32, 0)

	s := newTestStream("a")
	s.file = writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
	s.deviceUDID = session.DeviceUDID
	s.networkRules = rules
	s.appRunner = newSimRuntimeAppRunner(runtime, session.ID)
	s.ws = newTestWatchState(nil)
	s.ws.thunkDylib = "/thunks/thunk_0.dylib"
	if s.dirs, err = newPreviewDirs(pc.PrimaryPath(), session.DeviceUDID); err != nil {
		t.Fatal(err)
	}
	if s.injection, err = prepareInjection(t.Context(), s.dirs, bs.DeploymentTarget, hooks{rules: rules, live: true}, toolchain); err != nil {
		t.Fatal(err)
	}
	return s, sm, bs, runtime
}

// removeProjectCache deletes what the test writes to the user's cache directory.
func removeProjectCache(t *testing.T, pc ProjectConfig) {
	t.Helper()
	dirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dirs.Root) })
}

func waitForLaunches(t *testing.T, runtime *fakeSimRuntimeManager, n int) {
	t.Helper()
	// Without prebuilt helpers, as on CI, the first launch waits until they are built.
	waitForCondition(t, 5*time.Minute, func() bool { return len(takeLaunches(runtime)) >= n })
}

func takeLaunches(runtime *fakeSimRuntimeManager) []runtimeLaunchCall {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	return slices.Clone(runtime.launches)
}
