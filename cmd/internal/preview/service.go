package preview

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/procgroup"
	"github.com/k-kohey/axe/internal/simruntime"
	"golang.org/x/sync/errgroup"
)

// serviceDeps is what Run and RunServe use outside of this process.
type serviceDeps struct {
	in            io.Reader
	out           io.Writer
	runners       runners
	resolveDevice func(ctx context.Context, preferredUDID string) (udid, deviceSetPath string, isExternal bool, err error)
	newRuntime    func(ctx context.Context, deviceSetPath string) (simruntime.Manager, error)
	newWatcher    newWatcherFunc
}

type newWatcherFunc func(ctx context.Context, watchRoot string, sl SourceLister) (*watch.SharedWatcher, error)

func defaultServiceDeps(reuse *platform.Reuse) serviceDeps {
	return serviceDeps{
		in:      os.Stdin,
		out:     os.Stdout,
		runners: defaultRunners(),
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

// stepper tracks the current step number and total for progress output. A nil one prints nothing.
type stepper struct {
	n     int
	total int
}

// begin prints "[n/total] label" and returns a function that prints the elapsed time.
func (s *stepper) begin(label string) func() {
	if s == nil {
		return func() {}
	}
	s.next(label)
	start := time.Now()
	return func() {
		fmt.Fprintf(os.Stderr, " (%.1fs)\n", time.Since(start).Seconds())
	}
}

// next prints "[n/total] label".
func (s *stepper) next(label string) {
	s.n++
	fmt.Fprintf(os.Stderr, "[%d/%d] %s", s.n, s.total, label)
}

// beginPart times a part of a step whose parts run at the same time. The returned function prints how
// it ended, on a line of its own, because other parts print in between, and returns the error to fail
// with. A part that fails after ctx has ended was only canceled, so it is not reported.
func beginPart(ctx context.Context, label string) func(error) error {
	start := time.Now()
	return func(err error) error {
		if err != nil && ctx.Err() != nil {
			return err
		}
		elapsed := time.Since(start).Seconds()
		if err != nil {
			// With the reason, because axe first ends the other parts, which takes a while for a boot.
			fmt.Fprintf(os.Stderr, "      %s failed (%.1fs)\n%v\n", label, elapsed, err)
			return &shownError{label, err}
		}
		fmt.Fprintf(os.Stderr, "      %s (%.1fs)\n", label, elapsed)
		return nil
	}
}

// shownError is an error whose details the user has already seen.
type shownError struct {
	part string
	err  error
}

func (e *shownError) Error() string { return e.part + " failed" }

func (e *shownError) Unwrap() error { return e.err }

// simulatorSets has a runtime for the simulators of axe and, once a stream asks for one of them, another
// one for those of Xcode.
type simulatorSets struct {
	deps serviceDeps
	axe  simruntime.Manager

	mu    sync.Mutex
	xcode simruntime.Manager // nil until it is needed
}

// runtimeFor returns the runtime for the simulator udid, or for any simulator if that is empty.
func (s *simulatorSets) runtimeFor(ctx context.Context, udid string) (simruntime.Manager, error) {
	if udid == "" {
		return s.axe, nil
	}
	_, deviceSetPath, isExternal, err := s.deps.resolveDevice(ctx, udid)
	if err != nil || !isExternal {
		return s.axe, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.xcode == nil {
		created, err := s.deps.newRuntime(ctx, deviceSetPath)
		if err != nil {
			return nil, fmt.Errorf("creating simulator runtime: %w", err)
		}
		s.xcode = created
	}
	return s.xcode, nil
}

func (s *simulatorSets) shutDown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.xcode != nil {
		shutDown(s.xcode)
	}
	shutDown(s.axe)
}

// shutDown gives the simulators back. It does not use the context of the caller, which has ended by
// then if the user stopped axe.
func shutDown(runtime simruntime.Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runtime.Shutdown(ctx)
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
	step := &stepper{total: 4}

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

	step.next("Building app and starting simulator...\n")
	builds := &buildLog{}
	builds.expect(opts.SourceFile)
	cfg := launchConfig{
		opts:       opts.Options,
		runners:    deps.runners,
		sourceFile: opts.SourceFile,
		selector:   opts.PreviewSelector,
		dirs:       dirs,
		indexCache: newSharedIndexCache(nil),
		builds:     builds,
		device:     device,
		hooks:      func() hooks { return hooks{rules: opts.NetworkRules, values: opts.StoredValues, live: true} },
		progress:   step,
	}
	g, gctx := errgroup.WithContext(ctx)

	var thunk *launchThunk
	g.Go(func() error {
		done := beginPart(gctx, "Building app")
		result, err := build.Prepare(gctx, opts.PC, dirs.ProjectDirs, opts.ReuseBuild, builds.runner(deps.runners.build))
		if err = done(err); err != nil {
			return err
		}
		cfg.bs, cfg.justBuilt = result.Settings, result.Built

		done = beginPart(gctx, "Compiling thunk")
		thunk, err = compileLaunchThunk(gctx, cfg)
		return done(err)
	})

	var runtime simruntime.Manager
	var session *simruntime.SessionInfo
	g.Go(func() (err error) {
		done := beginPart(gctx, "Starting simulator")
		defer func() { err = done(err) }()
		created, err := deps.newRuntime(gctx, deviceSetPath)
		if err != nil {
			return fmt.Errorf("creating simulator runtime: %w", err)
		}
		runtime = created // not on failure, when it can be an interface with a nil pointer
		session, err = runtime.CreateSession(gctx, simruntime.CreateSessionRequest{
			DeviceUDID: device,
			NoHeadless: opts.NoHeadless || isExternalDevice,
		})
		if err != nil {
			return fmt.Errorf("creating simulator session: %w", err)
		}
		return nil
	})

	err = g.Wait()
	// Runs on normal return, error return, and signal-triggered return.
	defer func() {
		if session != nil { // otherwise the socket can be that of another axe process with this simulator
			removeSocket(dirs.Socket)
		}
		if runtime != nil {
			shutDown(runtime) // also stops the session
		}
	}()
	if err != nil {
		return err
	}

	p, err := startPreview(ctx, cfg, thunk, newSimRuntimeAppRunner(runtime, session.ID))
	if err != nil {
		return err
	}

	watchCtx, stopWatching := context.WithCancel(ctx)
	defer stopWatching()
	runtimeErrCh := make(chan error, 1)
	go relaySimRuntimeEvents(watchCtx, runtime, session.ID, runtimeErrCh)

	if thunk.buildErr == nil && !p.ws.previewFailed {
		fmt.Fprintln(os.Stderr, "Preview launched with hot-reload support.")
	}
	return runWatcher(ctx, p, deps.in, deps.newWatcher, runtimeErrCh)
}

// runOneshot handles the oneshot preview mode (no watch, no serve) using
// PreviewSession. Build and Boot run in parallel, then a single
// CapturePreview captures the preview.
func runOneshot(ctx context.Context, opts RunOptions, deps serviceDeps) error {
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
	defer shutDown(runtime)
	sess, err := NewPreviewSession(ctx, SessionConfig{
		PC:               opts.PC,
		DeviceUDID:       device,
		DeviceSetPath:    deviceSetPath,
		IsExternalDevice: isExternalDevice,
		NoHeadless:       opts.NoHeadless,
		ReuseBuild:       opts.ReuseBuild,
		NetworkRules:     opts.NetworkRules,
		StoredValues:     opts.StoredValues,
		BuildRunner:      deps.runners.build,
		Toolchain:        deps.runners.toolchain,
		Copier:           deps.runners.copier,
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

// RunServe is the entry point for serve mode, whose client is the parent process.
func RunServe(opts Options) error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	return Serve(ctx, opts, os.Stdin, os.Stdout)
}

// Serve shows previews to a client until ctx is done or in ends. It reads AddStream/RemoveStream
// commands from in, manages multiple preview streams concurrently via StreamManager, and writes
// one event per call to out.
func Serve(ctx context.Context, opts Options, in io.Reader, out io.Writer) error {
	deps := defaultServiceDeps(opts.Reuse)
	deps.in, deps.out = in, out
	return runServeWithDeps(ctx, opts, deps)
}

func runServeWithDeps(ctx context.Context, opts Options, deps serviceDeps) error {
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

	runtime, err := deps.newRuntime(ctx, deviceSetPath)
	if err != nil {
		return fmt.Errorf("creating simulator runtime: %w", err)
	}
	simulators := &simulatorSets{deps: deps, axe: runtime}
	defer simulators.shutDown()

	projDirs, err := build.NewProjectDirs(opts.PC.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}
	watcher, err := deps.newWatcher(ctx, opts.PC.ProjectRoot(), deps.runners.sources)
	if err != nil {
		return fmt.Errorf("creating shared file watcher: %w", err)
	}
	defer watcher.Close()

	builds := &buildLog{}
	preparer := build.NewPreparer(opts.PC, projDirs, true, builds.runner(deps.runners.build))
	sm := newStreamManager(simulators.runtimeFor, ew, opts, deps.runners, preparer, builds, watcher)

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
		return fmt.Errorf("preview build does not support BUILD_INFO: %w", build.ErrRebuildUnsupported)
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
