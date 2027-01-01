package preview

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/preview/runner"
	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/procgroup"
	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/storehook"
)

// serviceDeps is what Run and RunServe use outside of this process.
type serviceDeps struct {
	in            io.Reader
	out           io.Writer
	runners       func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister)
	resolveDevice func(ctx context.Context, preferredUDID string) (udid, deviceSetPath string, isExternal bool, err error)
	newRuntime    func(ctx context.Context, deviceSetPath string) (simruntime.Manager, error)
	newWatcher    newWatcherFunc
}

type newWatcherFunc func(ctx context.Context, watchRoot string, sl SourceLister) (*watch.SharedWatcher, error)

func defaultServiceDeps(reuse *platform.Reuse) serviceDeps {
	return serviceDeps{
		in:      os.Stdin,
		out:     os.Stdout,
		runners: defaultRunners,
		resolveDevice: func(ctx context.Context, preferredUDID string) (string, string, bool, error) {
			return platform.ResolveAxeSimulator(ctx, &platform.RealSimctlRunner{}, preferredUDID)
		},
		newRuntime: func(ctx context.Context, deviceSetPath string) (simruntime.Manager, error) {
			return simruntime.New(
				ctx,
				simruntime.WithDeviceSetPath(deviceSetPath),
				simruntime.WithSkipOrphanCleanup(deviceSetPath == ""),
				simruntime.WithReuse(reuse),
			)
		},
		newWatcher: func(ctx context.Context, watchRoot string, sl SourceLister) (*watch.SharedWatcher, error) {
			return watch.NewSharedWatcher(ctx, watchRoot, sl)
		},
	}
}

// stepper tracks the current step number and total for progress output.
type stepper struct {
	n     int
	total int
}

// begin prints "[n/total] label" and returns a function that prints the elapsed time.
func (s *stepper) begin(label string) func() {
	s.n++
	fmt.Fprintf(os.Stderr, "[%d/%d] %s", s.n, s.total, label)
	start := time.Now()
	return func() {
		fmt.Fprintf(os.Stderr, " (%.1fs)\n", time.Since(start).Seconds())
	}
}

// defaultRunners creates the production implementations of all runner interfaces.
func defaultRunners() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
	return build.NewRunner(), &runner.Toolchain{}, &runner.App{}, &runner.FileCopy{}, &runner.SourceList{}
}

// Run shows one preview: once, or with hot reload until the user stops it.
func Run(opts RunOptions) error {
	// Set up signal-based context early so that long-running operations
	// (build with lock, compileThunk, etc.) can be cancelled via Ctrl+C.
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	return runWithDeps(ctx, opts, defaultServiceDeps(opts.Reuse))
}

func runWithDeps(ctx context.Context, opts RunOptions, deps serviceDeps) error {
	// Fail before the slow build and boot if there is nothing to preview.
	if _, err := resolvePreview(opts.SourceFile, opts.PreviewSelector, opts.Expr); err != nil {
		return err
	}
	if opts.Watch {
		return runWatch(ctx, opts, deps)
	}
	return runOneshot(ctx, opts, deps)
}

// runWatch shows the preview and reloads it at every edit, until ctx is done.
func runWatch(ctx context.Context, opts RunOptions, deps serviceDeps) error {
	br, tc, _, fc, sl := deps.runners()
	step := &stepper{total: 6}

	done := step.begin("Resolving simulator...")
	device, deviceSetPath, isExternalDevice, err := deps.resolveDevice(ctx, opts.PreferredDevice)
	done()
	if err != nil {
		return err
	}

	dirs, err := newPreviewDirs(opts.PC.PrimaryPath(), device)
	if err != nil {
		return err
	}

	done = step.begin("Building...")
	builds := &buildLog{}
	builds.expect(opts.SourceFile)
	result, err := build.Prepare(ctx, opts.PC, dirs.ProjectDirs, opts.ReuseBuild, builds.runner(br))
	done()
	if err != nil {
		return err
	}
	bs := result.Settings

	indexCache := newSharedIndexCache(nil)
	done = step.begin("Compiling thunk...")
	thunk, err := compileLaunchThunk(ctx, launchThunkConfig{
		sourceFile:    opts.SourceFile,
		selector:      opts.PreviewSelector,
		pc:            opts.PC,
		bs:            bs,
		dirs:          dirs,
		indexCache:    indexCache,
		builds:        builds,
		preThunkDepth: opts.PreThunkDepth,
		strict:        opts.Strict,
		build:         br,
		toolchain:     tc,
		justBuilt:     result.Built,
		onStatus:      func(string) {},
	})
	done()
	if err != nil {
		return err
	}

	done = step.begin("Creating simulator session...")
	runtime, err := deps.newRuntime(ctx, deviceSetPath)
	if err != nil {
		done()
		return fmt.Errorf("creating simulator runtime: %w", err)
	}
	// Runs on normal return, error return, and signal-triggered return.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		removeSocket(dirs.Socket)
		runtime.Shutdown(cleanupCtx) // also stops the session
	}()
	session, err := runtime.CreateSession(ctx, simruntime.CreateSessionRequest{
		DeviceUDID: device,
		NoHeadless: opts.NoHeadless || isExternalDevice,
	})
	done()
	if err != nil {
		return fmt.Errorf("creating simulator session: %w", err)
	}
	app := newSimRuntimeAppRunner(runtime, session.ID)

	terminateApp(ctx, bs, device, deviceSetPath, app)

	done = step.begin("Installing app on simulator...")
	_, err = installApp(ctx, bs, dirs, device, deviceSetPath, app, fc)
	done()
	if err != nil {
		return err
	}

	inj, err := prepareInjection(ctx, dirs, bs.DeploymentTarget, hooks{rules: opts.NetworkRules, values: opts.StoredValues, live: true}, tc)
	if err != nil {
		return err
	}

	done = step.begin("Launching app...")
	launched, previewErr := showPreview(ctx, bs, inj, thunk.dylibPath, dirs.Socket, device, deviceSetPath, app)
	done()
	inj = inj.withoutValues() // a relaunch keeps what the user or the app has stored since
	if !launched {
		return previewErr
	}
	reportPreviewFailure(ctx, previewErr)

	ws := newWatchState(thunk, previewErr, opts.PreviewSelector, indexCache, builds, opts.MaxThunkFiles, opts.PreThunkDepth)

	watchCtx, stopWatching := context.WithCancel(ctx)
	defer stopWatching()
	runtimeErrCh := make(chan error, 1)
	go relaySimRuntimeEvents(watchCtx, runtime, session.ID, runtimeErrCh)

	wctx := watchContext{
		device:        device,
		deviceSetPath: deviceSetPath,
		injection:     inj,
		networkRules:  opts.NetworkRules,
		strict:        opts.Strict,
		build:         br,
		toolchain:     tc,
		app:           app,
		copier:        fc,
		sources:       sl,
	}

	if !thunk.appStale && previewErr == nil {
		fmt.Fprintln(os.Stderr, "Preview launched with hot-reload support.")
	}
	return runWatcher(ctx, opts.SourceFile, opts.PC, bs, dirs, wctx, ws, deps.in, deps.newWatcher, runtimeErrCh)
}

// runOneshot handles the oneshot preview mode (no watch, no serve) using
// PreviewSession. Build and Boot run in parallel, then a single
// CapturePreview captures the preview.
func runOneshot(ctx context.Context, opts RunOptions, deps serviceDeps) error {
	br, tc, ar, fc, _ := deps.runners()
	step := &stepper{total: 3}

	done := step.begin("Resolving simulator...")
	device, deviceSetPath, isExternalDevice, err := deps.resolveDevice(ctx, opts.PreferredDevice)
	done()
	if err != nil {
		return err
	}

	done = step.begin("Preparing session...")
	runtime, err := deps.newRuntime(ctx, deviceSetPath)
	if err != nil {
		done()
		return fmt.Errorf("creating simulator runtime: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		runtime.Shutdown(cleanupCtx)
	}()
	sess, err := NewPreviewSession(ctx, SessionConfig{
		PC:               opts.PC,
		DeviceUDID:       device,
		DeviceSetPath:    deviceSetPath,
		IsExternalDevice: isExternalDevice,
		NoHeadless:       opts.NoHeadless,
		ReuseBuild:       opts.ReuseBuild,
		NetworkRules:     opts.NetworkRules,
		StoredValues:     opts.StoredValues,
		BuildRunner:      br,
		Toolchain:        tc,
		AppRunner:        ar,
		Copier:           fc,
		RuntimeManager:   runtime,
	})
	done()
	if err != nil {
		return err
	}
	defer sess.Close()

	done = step.begin("Capturing preview...")
	err = sess.CapturePreview(ctx, CaptureRequest{
		SourceFile:      opts.SourceFile,
		PreviewSelector: opts.PreviewSelector,
		Expr:            opts.Expr,
	})
	if err == nil && opts.OnScreenshot != nil {
		var data []byte
		data, err = sess.StillScreenshot(ctx)
		if err == nil {
			err = opts.OnScreenshot(ctx, data)
		}
	}
	done()
	return err
}

// RunServe is the multi-stream entry point for serve mode.
// It reads AddStream/RemoveStream commands from stdin and manages
// multiple preview streams concurrently via StreamManager.
// A nil reuse gives every stream a fresh simulator.
func RunServe(pc ProjectConfig, rules *nethook.Rules, values *storehook.Values, reuse *platform.Reuse, strict bool, maxThunkFiles, preThunkDepth int) error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	return runServeWithDeps(ctx, pc, rules, values, strict, maxThunkFiles, preThunkDepth, defaultServiceDeps(reuse))
}

func runServeWithDeps(ctx context.Context, pc ProjectConfig, rules *nethook.Rules, values *storehook.Values, strict bool, maxThunkFiles, preThunkDepth int, deps serviceDeps) error {
	ew := protocol.NewEventWriter(deps.out)

	// Advertise the protocol version to the extension.
	if err := ew.Send(&pb.Event{
		Payload: &pb.Event_Hello{
			Hello: &pb.Hello{ProtocolVersion: protocol.ProtocolVersion},
		},
	}); err != nil {
		return fmt.Errorf("sending hello: %w", err)
	}

	deviceSetPath, err := platform.AxeDeviceSetPath()
	if err != nil {
		return fmt.Errorf("resolving device set path: %w", err)
	}
	if err := os.MkdirAll(deviceSetPath, 0o755); err != nil {
		return fmt.Errorf("creating device set directory: %w", err)
	}

	runtime, err := deps.newRuntime(ctx, deviceSetPath)
	if err != nil {
		return fmt.Errorf("creating simulator runtime: %w", err)
	}

	br, tc, ar, fc, sl := deps.runners()

	projDirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}
	builds := &buildLog{}
	preparer := build.NewPreparer(pc, projDirs, true, builds.runner(br))

	sm := NewRuntimeStreamManager(runtime, ew, pc, deviceSetPath, preparer, builds, br, tc, ar, fc, sl, strict, maxThunkFiles, preThunkDepth)
	sm.networkRules = rules
	sm.storedValues = values

	// Start shared file watcher for all streams.
	watcher, err := deps.newWatcher(ctx, pc.ProjectRoot(), sl)
	if err != nil {
		return fmt.Errorf("creating shared file watcher: %w", err)
	}
	sm.watcher = watcher
	defer watcher.Close()

	// Read commands from stdin. When stdin closes (extension crash/exit),
	// the loop returns and we proceed to cleanup.
	runCommandLoop(ctx, deps.in, ew, sm)

	sm.StopAll()

	return nil
}

// RunBuild executes only the xcodebuild build phase.
// This builds the project with the flags required for axe preview
// (dynamic replacement and private imports) without launching a simulator
// or compiling thunks. Useful for pre-warming the build cache.
func RunBuild(pc ProjectConfig) error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	return runBuild(ctx, pc, build.NewRunner())
}

func runBuild(ctx context.Context, pc ProjectConfig, br BuildRunner) error {
	if pc.UsesBuildInfo() {
		// Nothing here would be built: the app comes from another build system.
		return fmt.Errorf("preview build does not support --build-info / BUILD_INFO: %w", build.ErrRebuildUnsupported)
	}

	dirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}

	step := &stepper{total: 1}
	done := step.begin("Building...")
	// Always build (reuse=false): the purpose of this command is to populate
	// the build cache, so skipping the build would defeat its intent.
	result, err := build.Prepare(ctx, pc, dirs, false, br)
	done()
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "\nBuild complete.\n")
	fmt.Fprintf(os.Stderr, "  Module:    %s\n", result.Settings.ModuleName)
	fmt.Fprintf(os.Stderr, "  Build dir: %s\n", dirs.Build)
	return nil
}
