package preview

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/preview/runner"
	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/storehook"
)

type serveDeps struct {
	in         io.Reader
	out        io.Writer
	runners    func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister)
	newRuntime func(deviceSetPath string) (simruntime.Manager, error)
	newWatcher func(context.Context, string, SourceLister) (*watch.SharedWatcher, error)
}

func defaultServeDeps(reuse *platform.Reuse) serveDeps {
	return serveDeps{
		in:      os.Stdin,
		out:     os.Stdout,
		runners: defaultRunners,
		newRuntime: func(deviceSetPath string) (simruntime.Manager, error) {
			return simruntime.New(simruntime.WithDeviceSetPath(deviceSetPath), simruntime.WithReuse(reuse))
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

// defaultStreamID is used for single-stream mode (before multi-stream support).
const defaultStreamID = "default"

// defaultRunners creates the production implementations of all runner interfaces.
func defaultRunners() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
	return build.NewRunner(), &runner.Toolchain{}, &runner.App{}, &runner.FileCopy{}, &runner.SourceList{}
}

func Run(opts RunOptions) error {
	// Set up signal-based context early so that long-running operations
	// (build with lock, compileThunk, etc.) can be cancelled via Ctrl+C.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	// In serve mode, create an EventWriter to send JSON Lines to stdout.
	var ew *protocol.EventWriter
	if opts.Serve {
		ew = protocol.NewEventWriter(os.Stdout)

		// Advertise the protocol version to the extension.
		if err := ew.Send(&pb.Event{
			Payload: &pb.Event_Hello{
				Hello: &pb.Hello{ProtocolVersion: protocol.ProtocolVersion},
			},
		}); err != nil {
			return fmt.Errorf("sending hello: %w", err)
		}
	}

	br, tc, ar, fc, sl := defaultRunners()

	// Fail before the slow build and boot if there is nothing to preview.
	if _, err := resolvePreview(opts.SourceFile, opts.PreviewSelector, opts.Expr); err != nil {
		return err
	}

	// Oneshot mode: delegate to PreviewSession for a single Build+Boot cycle.
	if !opts.Watch && !opts.Serve {
		return runOneshot(ctx, opts, br, tc, ar, fc)
	}

	// --- Watch/Serve mode below (unchanged) ---

	// sendStatus sends a StreamStatus event in serve mode (no-op otherwise).
	sendStatus := func(phase string) {
		if ew != nil {
			if err := ew.Send(&pb.Event{StreamId: defaultStreamID, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase}}}); err != nil {
				slog.Warn("Failed to send StreamStatus", "phase", phase, "err", err)
			}
		}
	}

	// sendStopped sends a StreamStopped event in serve mode (no-op otherwise).
	sendStopped := func(reason, message, diagnostic string) {
		if ew != nil {
			if err := ew.Send(&pb.Event{StreamId: defaultStreamID, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: reason, Message: message, Diagnostic: diagnostic}}}); err != nil {
				slog.Warn("Failed to send StreamStopped", "reason", reason, "err", err)
			}
		}
	}

	step := &stepper{total: 6}

	simctl := &platform.RealSimctlRunner{}
	var device, deviceSetPath string
	var isExternalDevice bool
	var done func()
	var err error
	if opts.DeviceUDID != "" {
		device = opts.DeviceUDID
		deviceSetPath = opts.DeviceSetPath
	} else {
		done = step.begin("Resolving simulator...")
		device, deviceSetPath, isExternalDevice, err = platform.ResolveAxeSimulator(simctl, opts.PreferredDevice)
		done()
		if err != nil {
			sendStopped("resource_error", err.Error(), "")
			return err
		}
	}

	var dirs previewDirs
	dirs, err = newPreviewDirs(opts.PC.PrimaryPath(), device)
	if err != nil {
		sendStopped("resource_error", err.Error(), "")
		return err
	}

	sendStatus("building")
	done = step.begin("Building...")
	code := readBaseline([]string{opts.SourceFile})
	var result *build.Result
	if opts.Preparer != nil {
		result, err = opts.Preparer.Prepare(ctx)
	} else {
		result, err = build.Prepare(ctx, opts.PC, dirs.ProjectDirs, opts.ReuseBuild, br)
	}
	done()
	if err != nil {
		sendStopped("build_error", err.Error(), "")
		return err
	}
	bs := result.Settings

	indexCache := newSharedIndexCache(nil)
	builds := &buildLog{}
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
		code:          code,
		justBuilt:     result.Built,
		onStatus:      sendStatus,
	})
	done()
	if err != nil {
		sendStopped("build_error", err.Error(), "")
		return err
	}

	// Create a runtime session.
	sendStatus("booting")
	done = step.begin("Creating simulator session...")
	runtime, err := simruntime.New(
		simruntime.WithDeviceSetPath(deviceSetPath),
		simruntime.WithSkipOrphanCleanup(deviceSetPath == ""),
		simruntime.WithReuse(opts.Reuse),
	)
	if err != nil {
		done()
		sendStopped("resource_error", fmt.Sprintf("creating simulator runtime: %v", err), "")
		return fmt.Errorf("creating simulator runtime: %w", err)
	}
	sessionInfo, err := runtime.CreateSession(ctx, simruntime.CreateSessionRequest{
		DeviceUDID: device,
		NoHeadless: opts.NoHeadless || isExternalDevice,
	})
	done()
	if err != nil {
		runtime.Shutdown(context.Background())
		sendStopped("boot_error", fmt.Sprintf("creating simulator session: %v", err), "")
		return fmt.Errorf("creating simulator session: %w", err)
	}
	device = sessionInfo.DeviceUDID
	runtimeApp := newSimRuntimeAppRunner(runtime, sessionInfo.ID)
	runtimeHID := newSimRuntimeInputHandler(runtime, sessionInfo.ID)

	// Shared cleanup: runs on normal return, error return, and signal-triggered return.
	var cancelStream func()
	defer func() {
		if cancelStream != nil {
			cancelStream()
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		removeSocket(dirs.Socket)
		if err := runtime.StopSession(cleanupCtx, sessionInfo.ID); err != nil {
			slog.Debug("Failed to stop simulator runtime session", "sessionId", sessionInfo.ID, "err", err)
		}
		runtime.Shutdown(cleanupCtx)
	}()

	terminateApp(ctx, bs, device, deviceSetPath, runtimeApp)

	sendStatus("installing")
	done = step.begin("Installing app on simulator...")
	_, err = installApp(ctx, bs, dirs, device, deviceSetPath, runtimeApp, fc)
	done()
	if err != nil {
		sendStopped("install_error", err.Error(), "")
		return err
	}

	inj, err := prepareInjection(ctx, dirs, bs.DeploymentTarget, hooks{rules: opts.NetworkRules, values: opts.StoredValues, live: true}, tc)
	if err != nil {
		sendStopped("build_error", err.Error(), "")
		return err
	}

	sendStatus(resultPhase(thunk.appStale))
	done = step.begin("Launching app...")
	launched, previewErr := showPreview(ctx, bs, inj, thunk.dylibPath, dirs.Socket, device, deviceSetPath, runtimeApp)
	done()
	inj = inj.withoutValues() // a relaunch keeps what the user or the app has stored since
	if !launched {
		sendStopped("runtime_error", previewErr.Error(), "")
		return previewErr
	}
	reportPreviewFailure(ctx, previewErr)

	ws := newWatchState(thunk, previewErr, opts.PreviewSelector, indexCache, builds, opts.MaxThunkFiles, opts.PreThunkDepth)

	// Send StreamStarted event in serve mode.
	if ew != nil {
		if err := ew.Send(&pb.Event{StreamId: defaultStreamID, Payload: &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: int32(ws.previewCount)}}}); err != nil {
			slog.Warn("Failed to send StreamStarted", "err", err)
		}
	}

	var idbErrCh chan error
	if opts.Serve {
		streamCtx, cancel := context.WithCancel(context.Background())
		cancelStream = cancel
		idbErrCh = make(chan error, 1)
		go relaySimRuntimeVideo(streamCtx, runtime, sessionInfo.ID, ew, defaultStreamID, device, opts.SourceFile, idbErrCh)
		go relaySimRuntimeEvents(streamCtx, runtime, sessionInfo.ID, idbErrCh)
	}

	wctx := watchContext{
		device:        device,
		deviceSetPath: deviceSetPath,
		injection:     inj,
		networkRules:  opts.NetworkRules,
		streamID:      defaultStreamID,
		serve:         opts.Serve,
		strict:        opts.Strict,
		ew:            ew,
		build:         br,
		toolchain:     tc,
		app:           runtimeApp,
		copier:        fc,
		sources:       sl,
	}

	if !thunk.appStale && previewErr == nil {
		fmt.Fprintln(os.Stderr, "Preview launched with hot-reload support.")
	}
	return runWatcher(ctx, opts.SourceFile, opts.PC, bs, dirs, wctx, ws, runtimeHID, idbErrCh, nil)
}

// runOneshot handles the oneshot preview mode (no watch, no serve) using
// PreviewSession. Build and Boot run in parallel, then a single
// CapturePreview captures the preview.
func runOneshot(ctx context.Context, opts RunOptions, br BuildRunner, tc ToolchainRunner, ar AppRunner, fc FileCopier) error {
	step := &stepper{total: 3}

	simctl := &platform.RealSimctlRunner{}
	var device, deviceSetPath string
	var isExternalDevice bool
	if opts.DeviceUDID != "" {
		device = opts.DeviceUDID
		deviceSetPath = opts.DeviceSetPath
	} else {
		done := step.begin("Resolving simulator...")
		var err error
		device, deviceSetPath, isExternalDevice, err = platform.ResolveAxeSimulator(simctl, opts.PreferredDevice)
		done()
		if err != nil {
			return err
		}
	}

	done := step.begin("Preparing session...")
	sess, err := NewPreviewSession(ctx, SessionConfig{
		PC:               opts.PC,
		DeviceUDID:       device,
		DeviceSetPath:    deviceSetPath,
		IsExternalDevice: isExternalDevice,
		NoHeadless:       opts.NoHeadless,
		Preparer:         opts.Preparer,
		ReuseBuild:       opts.ReuseBuild,
		NetworkRules:     opts.NetworkRules,
		StoredValues:     opts.StoredValues,
		Reuse:            opts.Reuse,
		BuildRunner:      br,
		Toolchain:        tc,
		AppRunner:        ar,
		Copier:           fc,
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
		OnReady:         opts.OnReady,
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
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	return runServeWithDeps(ctx, pc, rules, values, strict, maxThunkFiles, preThunkDepth, defaultServeDeps(reuse))
}

func runServeWithDeps(ctx context.Context, pc ProjectConfig, rules *nethook.Rules, values *storehook.Values, strict bool, maxThunkFiles, preThunkDepth int, deps serveDeps) error {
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

	runtime, err := deps.newRuntime(deviceSetPath)
	if err != nil {
		return fmt.Errorf("creating simulator runtime: %w", err)
	}

	br, tc, ar, fc, sl := deps.runners()

	projDirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}
	preparer := build.NewPreparer(pc, projDirs, true, br)

	sm := NewRuntimeStreamManager(runtime, ew, pc, deviceSetPath, preparer, br, tc, ar, fc, sl, strict, maxThunkFiles, preThunkDepth)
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
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if pc.UsesBuildInfo() {
		// Nothing here would be built: the app comes from another build system.
		return fmt.Errorf("preview build does not support --build-info / BUILD_INFO: %w", build.ErrRebuildUnsupported)
	}

	dirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}

	// Only the build runner is needed; no simulator, app, or toolchain operations.
	br := build.NewRunner()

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
