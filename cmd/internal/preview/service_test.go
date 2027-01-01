package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
)

func TestRunServeWithDepsUsesRuntimeManagerAndShutsItDown(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	projectDir := filepath.Join(tmpDir, "GenericApp.xcodeproj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceDir := filepath.Join(tmpDir, "Sources")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "GenericView.swift"), []byte("import SwiftUI\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pc, err := build.NewProjectConfig(projectDir, "", "GenericApp", "Debug")
	if err != nil {
		t.Fatal(err)
	}

	runtime := newFakeSimRuntimeManager()
	var gotDeviceSetPath string
	var out syncBuffer

	err = runServeWithDeps(context.Background(), pc, nil, nil, false, 32, 0, serviceDeps{
		in:  bytes.NewReader(nil),
		out: &out,
		runners: func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
			return nopRunners()
		},
		newRuntime: func(_ context.Context, deviceSetPath string) (simruntime.Manager, error) {
			gotDeviceSetPath = deviceSetPath
			return runtime, nil
		},
		newWatcher: defaultServiceDeps(nil).newWatcher,
	})
	if err != nil {
		t.Fatalf("runServeWithDeps: %v", err)
	}
	if gotDeviceSetPath == "" {
		t.Fatal("runtime factory was not called")
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if !runtime.shutdown {
		t.Fatal("expected runtime.Shutdown to be called")
	}

	events := collectEvents(t, &out)
	if len(events) == 0 {
		t.Fatal("expected hello event")
	}
}

// With --build-info, `preview build` has nothing to build and must say so instead of
// reporting a successful build.
func TestRunBuildRejectsBuildInfo(t *testing.T) {
	t.Parallel()
	err := RunBuild(ProjectConfig{BuildInfoPath: filepath.Join(t.TempDir(), "build-info.json")})
	if !errors.Is(err, build.ErrRebuildUnsupported) {
		t.Fatalf("expected ErrRebuildUnsupported, got %v", err)
	}
}

// editingBuildRunner builds the app at path, and calls edit while the first build is running.
type editingBuildRunner struct {
	fakeBuildRunner
	path string
	edit func()
	once sync.Once
}

func (r *editingBuildRunner) Build(context.Context, []string) ([]byte, error) {
	r.once.Do(r.edit)
	if err := os.MkdirAll(r.path, 0o755); err != nil {
		return nil, err
	}
	return nil, os.WriteFile(filepath.Join(r.path, "TestModule"), nil, 0o755)
}

// Serve has to record its first build. Otherwise an edit during that build passes for the code of
// the app, which is newer than the edit, and is not reloaded.
func TestServe_RecordsFirstBuild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pc, _, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	source := writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
	projectDirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := newPreviewDirs(pc.PrimaryPath(), "SIMRUNTIME-UDID")
	if err != nil {
		t.Fatal(err)
	}
	var shown atomic.Int32
	startFakeWatchSocket(t, dirs.Socket, func(string) { shown.Add(1) })
	br := &editingBuildRunner{
		fakeBuildRunner: fakeBuildRunner{fetchOutput: []byte(testModuleSettings)},
		path:            filepath.Join(projectDirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app"),
		edit: func() {
			writeFixtureFile(t, dir, "HogeView.swift", strings.Replace(injectionTestSource, "Hello", "Edited", 1))
		},
	}

	runtime, stop := serveFile(t, pc, source, hooks{}, br, copier)
	waitForLaunches(t, runtime, 1)
	waitForCondition(t, 30*time.Second, func() bool { return shown.Load() > 1 })
	stop()
}

// runFixture is a project with one file, whose app and simulator are fakes.
type runFixture struct {
	opts    RunOptions
	deps    serviceDeps
	runtime *fakeSimRuntimeManager
	build   *fakeBuildRunner
	dirs    previewDirs
	enter   io.Writer   // every line asks for the next preview
	loaded  chan string // the thunks that the app has loaded
	source  string
}

const twoPreviewsSource = injectionTestSource + "#Preview(\"Second\") { HogeView() }\n"

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	dir := t.TempDir()
	pc, _, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	source := writeFixtureFile(t, dir, "HogeView.swift", twoPreviewsSource)
	dirs, err := newPreviewDirs(pc.PrimaryPath(), "RUN-UDID")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app"), 0o755); err != nil {
		t.Fatal(err)
	}
	runtime := newFakeSimRuntimeManager()
	loaded := make(chan string, 16)
	startFakeScreenSocket(t, dirs.Socket, &runtime.screen, func(dylib string) { loaded <- dylib })

	br := &fakeBuildRunner{fetchOutput: []byte(testModuleSettings)}
	in, enter := io.Pipe()
	t.Cleanup(func() { _ = enter.Close() })
	return &runFixture{
		opts:    RunOptions{SourceFile: source, PC: pc, PreviewSelector: "0", PreferredDevice: "wanted"},
		runtime: runtime, build: br, dirs: dirs, enter: enter, loaded: loaded, source: source,
		deps: serviceDeps{
			in: in,
			runners: func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
				return br, &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}, &fakeAppRunner{}, copier, &errSourceLister{}
			},
			resolveDevice: func(_ context.Context, preferredUDID string) (string, string, bool, error) {
				if preferredUDID != "wanted" {
					return "", "", false, fmt.Errorf("asked for the simulator %q", preferredUDID)
				}
				return "RUN-UDID", filepath.Join(dir, "device-set"), false, nil
			},
			newRuntime: func(context.Context, string) (simruntime.Manager, error) { return runtime, nil },
			newWatcher: defaultServiceDeps(nil).newWatcher,
		},
	}
}

func (f *runFixture) waitForReload(t *testing.T) {
	t.Helper()
	select {
	case <-f.loaded:
	case <-time.After(time.Minute):
		t.Fatal("the app did not load a thunk")
	}
}

// Watching ends without an error when the user stops it, and leaves no simulator behind.
func TestRun_WatchUntilStopped(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.opts.Watch = true
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runWithDeps(ctx, f.opts, f.deps) }()

	f.waitForReload(t)
	writeFixtureFile(t, filepath.Dir(f.source), "HogeView.swift", strings.Replace(twoPreviewsSource, "Hello", "Edited", 1))
	f.waitForReload(t)
	if _, err := io.WriteString(f.enter, "\n"); err != nil {
		t.Fatal(err)
	}
	f.waitForReload(t)
	if f.runtime.isShutDown() {
		t.Error("the simulator was shut down while watching")
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopping ended with %v", err)
	}
	if !f.runtime.isShutDown() {
		t.Error("the simulator was not shut down")
	}
	if n := len(f.loaded); n > 0 {
		t.Errorf("the app loaded %d more thunks than there were changes", n)
	}
}

// Without the simulator, every later edit would fail.
func TestRun_WatchEndsWithTheSimulator(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.opts.Watch = true
	f.runtime.events <- simruntime.Event{Error: &simruntime.ErrorEvent{Message: "companion ended"}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	err := runWithDeps(ctx, f.opts, f.deps)
	if err == nil || !strings.Contains(err.Error(), "companion ended") {
		t.Errorf("error = %v, want that the simulator ended", err)
	}
}

func TestRun_OneshotGivesTheScreenshot(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	var got []byte
	f.opts.OnScreenshot = func(_ context.Context, data []byte) error {
		got = data
		return nil
	}
	if err := runWithDeps(t.Context(), f.opts, f.deps); err != nil {
		t.Fatal(err)
	}
	if want := f.runtime.screen.png(); !bytes.Equal(got, want) {
		t.Errorf("screenshot = %d bytes, want the %d bytes of the screen", len(got), len(want))
	}
	if !f.runtime.isShutDown() {
		t.Error("the simulator was not shut down")
	}
}

// Whatever goes wrong, the user has to learn of it, and no simulator may keep running.
func TestRun_Failures(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	tests := []struct {
		name     string
		arrange  func(*runFixture)
		want     string
		tooEarly bool // fails before there is a simulator to shut down
	}{
		{"no preview", func(f *runFixture) { f.opts.PreviewSelector = "7" }, "7", true},
		{"no simulator", func(f *runFixture) {
			f.deps.resolveDevice = func(context.Context, string) (string, string, bool, error) { return "", "", false, broken }
		}, "broken", true},
		{"no runtime", func(f *runFixture) {
			f.deps.newRuntime = func(context.Context, string) (simruntime.Manager, error) { return nil, broken }
		}, "creating simulator runtime: broken", true},
		{"does not build", func(f *runFixture) { f.build.buildErr = broken }, "broken", true},
		{"no session", func(f *runFixture) { f.runtime.createErr = broken }, "creating simulator session: broken", false},
		{"not installed", func(f *runFixture) { f.runtime.installErr = broken }, "broken", false},
		{"not launched", func(f *runFixture) { f.runtime.failLaunches = 9 }, "launch failed", false},
	}
	for _, watch := range []bool{false, true} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s/watch=%v", tt.name, watch), func(t *testing.T) {
				t.Parallel()
				f := newRunFixture(t)
				f.opts.Watch = watch
				tt.arrange(f)
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				err := runWithDeps(ctx, f.opts, f.deps)
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("error = %v, want one with %q", err, tt.want)
				}
				if !tt.tooEarly && !f.runtime.isShutDown() {
					t.Error("the simulator was not shut down")
				}
			})
		}
	}
}

func TestRun_ShowsTheWindowOfAnExternalSimulator(t *testing.T) {
	t.Parallel()
	for _, external := range []bool{false, true} {
		for _, watch := range []bool{false, true} {
			t.Run(fmt.Sprintf("external=%v/watch=%v", external, watch), func(t *testing.T) {
				t.Parallel()
				f := newRunFixture(t)
				f.opts.Watch = watch
				f.deps.resolveDevice = func(context.Context, string) (string, string, bool, error) { return "RUN-UDID", "", external, nil }
				f.runtime.installErr = errors.New("far enough")
				if err := runWithDeps(t.Context(), f.opts, f.deps); err == nil {
					t.Fatal("no error")
				}
				if got := f.runtime.createReqs; len(got) != 1 || got[0].DeviceUDID != "RUN-UDID" || got[0].NoHeadless != external {
					t.Errorf("sessions = %+v, want one with NoHeadless = %v", got, external)
				}
			})
		}
	}
}

// preview build warms up the cache, so it builds even if there is a build.
func TestRunBuild_IgnoresPreviousBuild(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := runBuild(t.Context(), f.opts.PC, f.build); err != nil {
		t.Fatal(err)
	}
	if f.build.buildArgs == nil {
		t.Error("nothing was built")
	}
}
