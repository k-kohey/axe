package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
)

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
		opts:    RunOptions{Options: Options{PC: pc}, SourceFile: source, PreviewSelector: "0", PreferredDevice: "wanted"},
		runtime: runtime, build: br, dirs: dirs, enter: enter, loaded: loaded, source: source,
		deps: serviceDeps{
			in:      in,
			runners: runners{build: br, toolchain: &sessionToolchainRunner{sdkPathResult: "/fake/sdk"}, copier: copier, sources: &errSourceLister{}},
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

// details returns what the user learns of err, which the start of watch has printed before it returns.
func details(err error) string {
	var shown *shownError
	if errors.As(err, &shown) {
		err = shown.err
	}
	return fmt.Sprint(err)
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
		{"does not build", func(f *runFixture) { f.build.buildErr = broken }, "broken", false},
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
				if !strings.Contains(details(err), tt.want) {
					t.Errorf("error = %v, want one with %q", err, tt.want)
				}
				if !tt.tooEarly && !f.runtime.isShutDown() {
					t.Error("the simulator was not shut down")
				}
			})
		}
	}
}

// atTheSameTime returns what two parts of the start have to call. A call waits until the other part has
// called too, and fails if that runs only later. It goes on waiting if its context ends, because the
// other part may cancel that as soon as both have called.
func atTheSameTime() (one, other func(context.Context) error) {
	meet := func(mine, others chan struct{}) func(context.Context) error {
		return func(context.Context) error {
			close(mine)
			select {
			case <-others:
				return nil
			case <-time.After(30 * time.Second):
				return errors.New("one part waits for the other")
			}
		}
	}
	a, b := make(chan struct{}), make(chan struct{})
	return meet(a, b), meet(b, a)
}

func nothing(context.Context) error { return nil }

// stepToolchain calls a step before it compiles the first thunk.
type stepToolchain struct {
	ToolchainRunner
	once      sync.Once
	onCompile func(context.Context) error
}

func (r *stepToolchain) CompileSwift(ctx context.Context, args []string) ([]byte, error) {
	var err error
	r.once.Do(func() { err = r.onCompile(ctx) })
	if err != nil {
		return nil, err
	}
	return r.ToolchainRunner.CompileSwift(ctx, args)
}

func TestRun_WatchStartsTheSimulatorDuringTheBuild(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.opts.Watch = true
	onBuild, bootDuringBuild := atTheSameTime()
	onCompile, bootDuringCompile := atTheSameTime()
	f.deps.runners.build = &stepBuildRunner{fakeBuildRunner: *f.build, onFetch: nothing, onBuild: onBuild}
	f.deps.runners.toolchain = &stepToolchain{ToolchainRunner: f.deps.runners.toolchain, onCompile: onCompile}
	f.runtime.onCreate = func(ctx context.Context) error {
		if err := bootDuringBuild(ctx); err != nil {
			return err
		}
		return bootDuringCompile(ctx)
	}
	f.runtime.installErr = errors.New("far enough")
	if err := runWithDeps(t.Context(), f.opts, f.deps); err == nil || !strings.Contains(err.Error(), "far enough") {
		t.Errorf("error = %v, want that of the installation", err)
	}
}

// Whichever part of the start ends early also ends the other one, and the user learns why.
func TestRun_WatchEndsDuringTheStart(t *testing.T) {
	t.Parallel()
	type part func(ctx context.Context, stop func()) error
	ready := func(context.Context, func()) error { return nil }
	fails := func(context.Context, func()) error { return errors.New("broken") }
	goesOn := func(ctx context.Context, _ func()) error { <-ctx.Done(); return ctx.Err() }
	stopped := func(ctx context.Context, stop func()) error { stop(); return goesOn(ctx, nil) }
	for name, tt := range map[string]struct {
		build, boot part // once both have started
		want        string
		booted      bool
	}{
		"build fails during the boot":      {build: fails, boot: goesOn, want: "xcodebuild build failed: broken"},
		"build fails after the boot":       {build: fails, boot: ready, want: "xcodebuild build failed: broken", booted: true},
		"boot fails during the build":      {build: goesOn, boot: fails, want: "creating simulator session: broken"},
		"user stops axe during both":       {build: stopped, boot: goesOn, want: "context canceled"},
		"user stops axe during the build":  {build: stopped, boot: ready, want: "context canceled", booted: true},
		"user stops axe during the boot":   {build: ready, boot: stopped, want: "context canceled"},
		"boot fails after the build ended": {build: ready, boot: fails, want: "creating simulator session: broken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.opts.Watch = true
			ctx, stop := context.WithTimeout(t.Context(), time.Minute)
			defer stop()
			buildStarts, bootStarts := atTheSameTime()
			step := func(starts func(context.Context) error, then part) func(context.Context) error {
				return func(ctx context.Context) error {
					if err := starts(ctx); err != nil {
						return err
					}
					return then(ctx, stop)
				}
			}
			f.deps.runners.build = &stepBuildRunner{fakeBuildRunner: *f.build, onFetch: nothing, onBuild: step(buildStarts, tt.build)}
			f.runtime.onCreate = step(bootStarts, tt.boot)

			err := runWithDeps(ctx, f.opts, f.deps)
			if !strings.Contains(details(err), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
			if !f.runtime.isShutDown() {
				t.Error("the simulator was not shut down")
			}
			// Without a session, the simulator may be in use by another axe process, and the socket as well.
			if _, err := os.Lstat(f.dirs.Socket); errors.Is(err, fs.ErrNotExist) != tt.booted {
				t.Errorf("socket: %v, want it removed: %v", err, tt.booted)
			}
		})
	}
}

// Not parallel, because it replaces os.Stderr.
func TestRun_WatchReportsItsProgress(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(*runFixture)
		want    []string // the lines of parts that run at the same time are sorted
	}{
		{"until the launch", func(f *runFixture) { f.runtime.failLaunches = 9 }, []string{
			"[1/4] Resolving simulator... (0s)",
			"[2/4] Building app and starting simulator...",
			"      Building app (0s)",
			"      Compiling thunk (0s)",
			"      Starting simulator (0s)",
			"[3/4] Installing app on simulator... (0s)",
			"[4/4] Launching app... (0s)",
		}},
		{"build fails during the boot", func(f *runFixture) {
			buildStarts, bootStarts := atTheSameTime()
			f.build.buildErr = errors.New("broken")
			f.deps.runners.build = &stepBuildRunner{fakeBuildRunner: *f.build, onFetch: nothing, onBuild: func(ctx context.Context) error {
				return errors.Join(buildStarts(ctx), errors.New("broken"))
			}}
			f.runtime.onCreate = func(ctx context.Context) error {
				_ = bootStarts(ctx)
				<-ctx.Done()
				return ctx.Err()
			}
		}, []string{
			"[1/4] Resolving simulator... (0s)",
			"[2/4] Building app and starting simulator...",
			"      Building app failed (0s)",
			"xcodebuild build failed: broken",
			"the output of xcodebuild",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRunFixture(t)
			f.opts.Watch = true
			tt.arrange(f)
			output := captureStderr(t, func() {
				if err := runWithDeps(t.Context(), f.opts, f.deps); err == nil {
					t.Error("no error")
				}
			})
			got := strings.Split(strings.TrimSpace(regexp.MustCompile(`\([0-9.]+s\)`).ReplaceAllString(output, "(0s)")), "\n")
			// Printed by the first test that runs after a change to the tools.
			got = slices.DeleteFunc(got, func(line string) bool { return line == "Waiting for another build of the Swift tools..." })
			parts := slices.DeleteFunc(slices.Clone(got), func(line string) bool { return !strings.HasPrefix(line, " ") })
			slices.Sort(parts)
			if i := slices.IndexFunc(got, func(line string) bool { return strings.HasPrefix(line, " ") }); i >= 0 {
				copy(got[i:], parts)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = stderr
	f()
	os.Stderr = original
	_ = stderr.Close()
	output, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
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
