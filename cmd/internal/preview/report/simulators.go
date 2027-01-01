package report

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
)

// session captures previews on a simulator of its own, one at a time.
type session interface {
	CapturePreview(ctx context.Context, req preview.CaptureRequest) error
	Screenshot(ctx context.Context) ([]byte, error)
	Close()
}

// openSession starts a simulator with the app on it.
type openSession func(context.Context) (session, error)

// outside is what a report uses outside of axe. Tests replace it.
type outside struct {
	// simulators prepares n simulators, which open starts one by one. done has to be called
	// after the last session is closed.
	simulators func(ctx context.Context, opts ReportOptions, preparer *build.Preparer, n int) (open openSession, done func(), err error)
	// show opens the finished report for the user.
	show func(path string)
}

// prepareSimulators builds the app once for several simulators. A single simulator can boot
// while the app is built, and it is the only one that --device can choose.
func prepareSimulators(ctx context.Context, opts ReportOptions, preparer *build.Preparer, n int) (_ openSession, done func(), err error) {
	cfg := preview.SessionConfig{
		PC:           opts.PC,
		Preparer:     preparer,
		ReuseBuild:   opts.ReuseBuild,
		NetworkRules: opts.NetworkRules,
		StoredValues: opts.StoredValues,
	}
	cfg.BuildRunner, cfg.Toolchain, cfg.Copier = preview.DefaultSessionRunners()

	simctl := &platform.RealSimctlRunner{}
	if n == 1 {
		cfg.DeviceUDID, cfg.DeviceSetPath, cfg.IsExternalDevice, err = platform.ResolveAxeSimulator(ctx, simctl, opts.Device)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving simulator: %w", err)
		}
	} else {
		cfg.DeviceType, cfg.Runtime, err = platform.FindDefaultDeviceSpec(ctx, simctl)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving device spec: %w", err)
		}
		if cfg.DeviceSetPath, err = platform.AxeDeviceSetPath(); err != nil {
			return nil, nil, err
		}
		if err := os.MkdirAll(cfg.DeviceSetPath, 0o755); err != nil {
			return nil, nil, fmt.Errorf("creating device set directory: %w", err)
		}
		if _, err := preparer.Prepare(ctx); err != nil {
			return nil, nil, err
		}
	}

	cfg.RuntimeManager, err = simruntime.New(
		ctx,
		simruntime.WithDeviceSetPath(cfg.DeviceSetPath),
		simruntime.WithSkipOrphanCleanup(cfg.DeviceSetPath == ""),
		simruntime.WithReuse(opts.Reuse),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("creating simulator runtime: %w", err)
	}
	open := func(ctx context.Context) (session, error) { return preview.NewPreviewSession(ctx, cfg) }
	done = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cfg.RuntimeManager.Shutdown(ctx)
	}
	return open, done, nil
}

// showInBrowser opens the report with the application that the user has chosen for its type.
func showInBrowser(path string) {
	opener, err := exec.LookPath("open")
	if err != nil {
		return
	}
	if err := exec.Command(opener, path).Start(); err != nil {
		slog.Warn("failed to open report", "err", err)
	}
}
