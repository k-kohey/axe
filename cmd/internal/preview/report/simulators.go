package report

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"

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
func prepareSimulators(ctx context.Context, opts ReportOptions, preparer *build.Preparer, n int) (openSession, func(), error) {
	cfg := preview.SessionConfig{
		PC:           opts.PC,
		Preparer:     preparer,
		ReuseBuild:   opts.ReuseBuild,
		NetworkRules: opts.NetworkRules,
		StoredValues: opts.StoredValues,
		Reuse:        opts.Reuse,
	}
	cfg.BuildRunner, cfg.Toolchain, cfg.AppRunner, cfg.Copier = preview.DefaultSessionRunners()
	open := func(ctx context.Context) (session, error) { return preview.NewPreviewSession(ctx, cfg) }

	if n == 1 {
		var err error
		cfg.DeviceUDID, cfg.DeviceSetPath, cfg.IsExternalDevice, err = platform.ResolveAxeSimulator(ctx, &platform.RealSimctlRunner{}, opts.Device)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving simulator: %w", err)
		}
		return open, func() {}, nil
	}

	runtime, setPath, deviceType, runtimeID, err := setupReportRuntime(ctx, opts.Reuse)
	if err != nil {
		return nil, nil, err
	}
	cfg.RuntimeManager, cfg.DeviceSetPath, cfg.DeviceType, cfg.Runtime = runtime, setPath, deviceType, runtimeID
	done := func() { runtime.Shutdown(context.Background()) }
	if _, err := preparer.Prepare(ctx); err != nil {
		done()
		return nil, nil, err
	}
	return open, done, nil
}

// setupReportRuntime creates a shared simulator runtime and resolves the default device spec.
func setupReportRuntime(ctx context.Context, reuse *platform.Reuse) (runtime simruntime.Manager, setPath, deviceType, runtimeID string, err error) {
	simctl := &platform.RealSimctlRunner{}
	deviceType, runtimeID, err = platform.FindDefaultDeviceSpec(ctx, simctl)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("resolving device spec: %w", err)
	}
	setPath, err = platform.AxeDeviceSetPath()
	if err != nil {
		return nil, "", "", "", err
	}
	if mkErr := os.MkdirAll(setPath, 0o755); mkErr != nil {
		return nil, "", "", "", fmt.Errorf("creating device set directory: %w", mkErr)
	}
	runtime, err = simruntime.New(ctx, simruntime.WithDeviceSetPath(setPath), simruntime.WithReuse(reuse))
	if err != nil {
		return nil, "", "", "", err
	}
	return runtime, setPath, deviceType, runtimeID, nil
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
