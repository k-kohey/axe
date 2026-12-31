package preview

import (
	"context"
	"fmt"
	"io"
	"maps"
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
)

const injectionTestSource = `import SwiftUI
struct HogeView: View {
    var body: some View { Text("Hello") }
}
#Preview { HogeView() }
`

func loadTestRules(t *testing.T) *nethook.Rules {
	t.Helper()
	path := writeFixtureFile(t, t.TempDir(), "rules.json", `{"rules": [{"url": "*", "fail": "timedOut"}]}`)
	rules, err := nethook.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// injectionCases runs test once without and once with network rules. check
// asserts what one launch of the app has to receive in that case.
func injectionCases(t *testing.T, test func(t *testing.T, rules *nethook.Rules, check func(t *testing.T, env map[string]string))) {
	const (
		libraries = "SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"
		plan      = "SIMCTL_CHILD_NETHOOK_PLAN"
	)
	standard := []string{"SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH", libraries, "SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG"}

	check := func(t *testing.T, env map[string]string, wantKeys, wantLibraries []string) {
		t.Helper()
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
		test(t, loadTestRules(t), func(t *testing.T, env map[string]string) {
			t.Helper()
			check(t, env, append(slices.Clone(standard), plan), []string{"axe-preview-loader.dylib", "nethook.dylib"})
			if _, err := os.Stat(env[plan]); err != nil {
				t.Errorf("the plan that the app has to read: %v", err)
			}
		})
	})
}

func TestSessionLaunchInjectsNetworkRules(t *testing.T) {
	injectionCases(t, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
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
		startFakeSocket(t, sess.dirs.Socket)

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
	injectionCases(t, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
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

		runtime := newFakeSimRuntimeManager()
		in, commands := io.Pipe()
		served := make(chan error, 1)
		go func() {
			served <- runServeWithDeps(t.Context(), pc, rules, false, 32, 0, serveDeps{
				in:  in,
				out: &syncBuffer{},
				runners: func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
					br := &fakeBuildRunner{fetchOutput: []byte("TARGET_NAME = TestModule\nPRODUCT_MODULE_NAME = TestModule\nFULL_PRODUCT_NAME = TestModule.app\n" +
						"PRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule\nIPHONEOS_DEPLOYMENT_TARGET = 17.0\n")}
					return br, &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}, &fakeAppRunner{}, copier, &errSourceLister{}
				},
				newRuntime: func(string) (simruntime.Manager, error) { return runtime, nil },
				newWatcher: defaultServeDeps().newWatcher,
			})
		}()

		command := fmt.Sprintf(`{"streamId":"a","addStream":{"file":%q,"deviceType":"iPhone-16-Pro","runtime":"iOS-18-2"}}`, source)
		if _, err := fmt.Fprintln(commands, command); err != nil {
			t.Fatal(err)
		}
		waitForCondition(t, 30*time.Second, func() bool { return len(takeLaunches(runtime)) == 1 })
		_ = commands.Close()
		if err := <-served; err != nil {
			t.Fatalf("runServeWithDeps: %v", err)
		}
		check(t, takeLaunches(runtime)[0].env)
	})
}

// The stream loop is entered directly: a stream that starts without an index
// store, as every stream here does, is degraded and refuses to rebuild.
func TestRelaunchAfterRebuildInjectsNetworkRules(t *testing.T) {
	injectionCases(t, func(t *testing.T, rules *nethook.Rules, check func(*testing.T, map[string]string)) {
		dir := t.TempDir()
		pc, bs, copier := setupSimRuntimeStreamTestProject(t, dir)
		removeProjectCache(t, pc)

		runtime := newFakeSimRuntimeManager()
		session, err := runtime.CreateSession(t.Context(), simruntime.CreateSessionRequest{})
		if err != nil {
			t.Fatal(err)
		}
		dirs, err := newPreviewDirs(pc.PrimaryPath(), session.DeviceUDID)
		if err != nil {
			t.Fatal(err)
		}
		toolchain := &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}
		inj, err := prepareInjection(t.Context(), dirs, bs.DeploymentTarget, rules, toolchain)
		if err != nil {
			t.Fatal(err)
		}

		s := newTestStream("a")
		s.file = writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
		s.dirs = dirs
		s.injection = inj
		s.appRunner = newSimRuntimeAppRunner(runtime, session.ID)
		s.ws = &watchState{previewSelector: "0", trackedFiles: []string{s.file}}
		s.forceRebuildCh = make(chan struct{}, 1)
		sm := NewRuntimeStreamManager(runtime, protocol.NewEventWriter(&syncBuffer{}), pc, "", nil,
			&fakeBuildRunner{}, toolchain, &fakeAppRunner{}, copier, &errSourceLister{}, false, 32, 0)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runStreamLoop(ctx, s, sm, bs, nil) }()
		s.forceRebuildCh <- struct{}{}
		waitForCondition(t, 30*time.Second, func() bool { return len(takeLaunches(runtime)) == 1 })
		cancel()
		<-done
		check(t, takeLaunches(runtime)[0].env)
	})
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

func takeLaunches(runtime *fakeSimRuntimeManager) []runtimeLaunchCall {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	return slices.Clone(runtime.launches)
}
