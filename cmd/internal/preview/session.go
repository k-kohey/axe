package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/preview/runner"
	"github.com/k-kohey/axe/internal/simruntime"
	"github.com/k-kohey/axe/internal/storehook"
	"golang.org/x/sync/errgroup"
)

// SessionConfig holds parameters for creating a PreviewSession.
type SessionConfig struct {
	PC               build.ProjectConfig
	DeviceUDID       string
	DeviceType       string
	Runtime          string
	DeviceSetPath    string
	IsExternalDevice bool
	NoHeadless       bool
	Preparer         *build.Preparer
	ReuseBuild       bool
	NetworkRules     *nethook.Rules    // nil leaves the app's network traffic alone
	StoredValues     *storehook.Values // every launch of the app starts with them; nil leaves alone what is stored
	Reuse            *platform.Reuse   // nil starts with a fresh simulator; ignored if RuntimeManager is set

	BuildRunner    BuildRunner
	Toolchain      ToolchainRunner
	AppRunner      AppRunner
	Copier         FileCopier
	RuntimeManager simruntime.Manager
}

// CaptureRequest describes a single preview capture within an existing session.
type CaptureRequest struct {
	SourceFile      string
	PreviewSelector string
	Expr            string // Swift expression to show instead of a #Preview
	OnReady         func(ctx context.Context, device, setPath string) error
}

// PreviewSession manages the Boot/Install lifecycle for a simulator,
// allowing multiple previews to be captured without repeating the full cycle.
//
// PreviewSession is NOT goroutine-safe. Callers must not call CapturePreview
// concurrently on the same session. Each parallel worker should create its
// own session.
type PreviewSession struct {
	cfg         SessionConfig
	dirs        previewDirs
	bs          *build.Settings
	injection   injection
	runtime     simruntime.Manager
	sessionID   string
	ownsRuntime bool

	// Hot-reload state (mutable, not goroutine-safe).
	reloadCounter int  // incremented after each successful reload/launch
	appLaunched   bool // true after first successful cold start
}

// NewPreviewSession creates a PreviewSession by running Build and Boot in parallel,
// then installing the app and preparing the injected libraries.
func NewPreviewSession(ctx context.Context, cfg SessionConfig) (*PreviewSession, error) {
	runtime := cfg.RuntimeManager
	ownsRuntime := false
	if runtime == nil {
		var err error
		runtime, err = simruntime.New(
			ctx,
			simruntime.WithDeviceSetPath(cfg.DeviceSetPath),
			simruntime.WithSkipOrphanCleanup(cfg.DeviceSetPath == ""),
			simruntime.WithReuse(cfg.Reuse),
		)
		if err != nil {
			return nil, fmt.Errorf("creating simulator runtime: %w", err)
		}
		ownsRuntime = true
	}

	projDirs, err := build.NewProjectDirs(cfg.PC.PrimaryPath())
	if err != nil {
		return nil, fmt.Errorf("preview project dirs: %w", err)
	}

	// Parallel: Build + runtime session creation.
	g, gctx := errgroup.WithContext(ctx)

	var bs *build.Settings
	g.Go(func() error {
		var result *build.Result
		var bErr error
		if cfg.Preparer != nil {
			result, bErr = cfg.Preparer.Prepare(gctx)
		} else {
			result, bErr = build.Prepare(gctx, cfg.PC, projDirs, cfg.ReuseBuild, cfg.BuildRunner)
		}
		if bErr != nil {
			return fmt.Errorf("build: %w", bErr)
		}
		bs = result.Settings
		return nil
	})

	var info *simruntime.SessionInfo
	g.Go(func() error {
		req := simruntime.CreateSessionRequest{
			DeviceType: cfg.DeviceType,
			Runtime:    cfg.Runtime,
			DeviceUDID: cfg.DeviceUDID,
			NoHeadless: cfg.NoHeadless || cfg.IsExternalDevice,
		}
		var createErr error
		info, createErr = runtime.CreateSession(gctx, req)
		if createErr != nil {
			return fmt.Errorf("creating simulator session: %w", createErr)
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		if info != nil {
			_ = runtime.StopSession(context.Background(), info.ID)
		}
		if ownsRuntime {
			runtime.Shutdown(context.Background())
		}
		return nil, err
	}

	dirs, err := newPreviewDirs(cfg.PC.PrimaryPath(), info.DeviceUDID)
	if err != nil {
		_ = runtime.StopSession(context.Background(), info.ID)
		if ownsRuntime {
			runtime.Shutdown(context.Background())
		}
		return nil, fmt.Errorf("preview dirs: %w", err)
	}

	// Sequential: Install + injected libraries (requires both Build result and Boot completion)
	appRunner := newSimRuntimeAppRunner(runtime, info.ID)
	terminateApp(ctx, bs, info.DeviceUDID, cfg.DeviceSetPath, appRunner)

	if _, err := installApp(ctx, bs, dirs, info.DeviceUDID, cfg.DeviceSetPath, appRunner, cfg.Copier); err != nil {
		_ = runtime.StopSession(context.Background(), info.ID)
		if ownsRuntime {
			runtime.Shutdown(context.Background())
		}
		return nil, fmt.Errorf("install: %w", err)
	}

	inj, err := prepareInjection(ctx, dirs, bs.DeploymentTarget, hooks{rules: cfg.NetworkRules, values: cfg.StoredValues}, cfg.Toolchain)
	if err != nil {
		_ = runtime.StopSession(context.Background(), info.ID)
		if ownsRuntime {
			runtime.Shutdown(context.Background())
		}
		return nil, fmt.Errorf("prepare injection: %w", err)
	}

	cfg.DeviceUDID = info.DeviceUDID
	return &PreviewSession{
		cfg:         cfg,
		dirs:        dirs,
		bs:          bs,
		injection:   inj,
		runtime:     runtime,
		sessionID:   info.ID,
		ownsRuntime: ownsRuntime,
	}, nil
}

// CapturePreview compiles a main-only thunk for the given source file and
// delivers it to the running app. On the first call, a cold start is performed.
// Subsequent calls use hot-reload via SendReloadCommand, falling back to cold
// start on failure. A *codegen.PreviewError is returned as is: the session stays
// usable, because the app is still running.
func (s *PreviewSession) CapturePreview(ctx context.Context, req CaptureRequest) error {
	preview, err := resolvePreview(req.SourceFile, req.PreviewSelector, req.Expr)
	if err != nil {
		return err
	}
	counter := s.reloadCounter
	dylibPath, err := compileMainOnlyPipeline(ctx, req.SourceFile, s.bs, s.dirs, preview, counter, s.cfg.Toolchain)
	if err != nil {
		return fmt.Errorf("compile thunk: %w", err)
	}

	mountErr := s.mount(ctx, dylibPath)
	var previewErr *codegen.PreviewError
	if mountErr != nil && !errors.As(mountErr, &previewErr) {
		return mountErr
	}

	// Increment counter once the app has loaded the dylib, before OnReady.
	// This ensures dlopen sees a unique path next time (avoids cache hit).
	s.reloadCounter++
	cleanOldDylibs(s.dirs.Thunk, counter-1)
	if mountErr != nil {
		return mountErr
	}

	if req.OnReady != nil {
		if err := req.OnReady(ctx, s.cfg.DeviceUDID, s.cfg.DeviceSetPath); err != nil {
			return fmt.Errorf("on-ready: %w", err)
		}
	}

	return nil
}

// mount shows the preview of the dylib in the running app, or in a new one.
func (s *PreviewSession) mount(ctx context.Context, dylibPath string) error {
	if s.appLaunched {
		err := codegen.SendReloadCommand(ctx, s.dirs.Socket, dylibPath)
		var previewErr *codegen.PreviewError
		if err == nil || errors.As(err, &previewErr) {
			return err
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("hot-reload canceled: %w", err)
		}
		slog.Warn("Hot-reload failed, falling back to cold start", "err", err)
		s.appLaunched = false
	}
	return s.coldStart(ctx, dylibPath)
}

// coldStart terminates any running app, launches fresh and waits until the preview is on
// the screen.
func (s *PreviewSession) coldStart(ctx context.Context, dylibPath string) error {
	appRunner := newSimRuntimeAppRunner(s.runtime, s.sessionID)
	terminateApp(ctx, s.bs, s.cfg.DeviceUDID, s.cfg.DeviceSetPath, appRunner)

	_, err := showPreview(ctx, s.bs, s.injection, dylibPath, s.dirs.Socket, s.cfg.DeviceUDID, s.cfg.DeviceSetPath, appRunner)
	if err == nil {
		err = s.waitForLaunchAnimation(ctx)
	}
	var previewErr *codegen.PreviewError
	s.appLaunched = err == nil || errors.As(err, &previewErr)
	return err
}

// Screenshot captures the screen at once.
func (s *PreviewSession) Screenshot(ctx context.Context) ([]byte, error) {
	return s.pictureOfApp(ctx, s.captureScreen)
}

func (s *PreviewSession) captureScreen(ctx context.Context) ([]byte, error) {
	return s.runtime.Screenshot(ctx, s.sessionID)
}

// pictureOfApp returns the picture that capture takes, or an error if the app is gone by
// then: a picture of the home screen must not pass for the preview.
func (s *PreviewSession) pictureOfApp(ctx context.Context, capture func(context.Context) ([]byte, error)) ([]byte, error) {
	picture, err := capture(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkAppAlive(ctx); err != nil {
		return nil, err
	}
	return picture, nil
}

func (s *PreviewSession) checkAppAlive(ctx context.Context) error {
	if err := codegen.Ping(ctx, s.dirs.Socket); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.appLaunched = false
		return fmt.Errorf("the app did not survive the preview: %w", err)
	}
	return nil
}

// Pace of StillScreenshot. A view that appears with an animation takes well under a second;
// the timeout is for previews that never stop moving.
const (
	stillInterval = 200 * time.Millisecond
	stillTimeout  = 3 * time.Second
)

// StillScreenshot captures the screen once it has stopped changing, so that the picture
// does not show the preview fading in. A preview that keeps moving is captured as it is
// after stillTimeout.
func (s *PreviewSession) StillScreenshot(ctx context.Context) ([]byte, error) {
	return s.pictureOfApp(ctx, func(ctx context.Context) ([]byte, error) {
		return captureStill(ctx, s.captureScreen, stillInterval, stillTimeout)
	})
}

// captureStill calls capture until two pictures in a row are identical or timeout has passed,
// and returns the last one.
func captureStill(ctx context.Context, capture func(context.Context) ([]byte, error), interval, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	previous, err := capture(ctx)
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		current, err := capture(ctx)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(current, previous) || time.Now().After(deadline) {
			return current, nil
		}
		previous = current
	}
}

// Close terminates the app, removes the socket, and stops the runtime session.
func (s *PreviewSession) Close() {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Once the session gives the simulator back, these files can be those of the next one.
	removeSocket(s.dirs.Socket)
	removeSocket(s.dirs.Storage)
	s.injection = s.injection.withoutValues()

	if s.runtime != nil && s.sessionID != "" {
		if err := s.runtime.StopSession(cleanupCtx, s.sessionID); err != nil {
			slog.Debug("Failed to stop preview runtime session", "sessionId", s.sessionID, "err", err)
		}
	}

	if s.ownsRuntime && s.runtime != nil {
		s.runtime.Shutdown(cleanupCtx)
	}
}

// DefaultSessionRunners returns the production implementations of runner interfaces
// for use with SessionConfig. This keeps the report package from directly
// depending on the runner package.
func DefaultSessionRunners() (BuildRunner, ToolchainRunner, AppRunner, FileCopier) {
	return build.NewRunner(), &runner.Toolchain{}, &runner.App{}, &runner.FileCopy{}
}
