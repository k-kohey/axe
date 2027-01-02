package simdevice

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/procgroup"
)

// Boot boots a simulator without a window and returns once it is usable, also if it was booted or
// about to be. The simulator keeps running until it is shut down, also if this process ends. An empty
// setPath stands for Xcode's own device set.
func Boot(ctx context.Context, udid, setPath string) error {
	return boot(ctx, udid, setPath, defaultBootLimits)
}

func boot(ctx context.Context, udid, setPath string, limits bootLimits) error {
	simctl := func(args ...string) []string {
		if setPath != "" {
			return append([]string{"--set", setPath}, args...)
		}
		return args
	}
	var requested atomic.Bool // before, it is shut down anyway
	isShutdown := func(ctx context.Context) bool {
		if !requested.Load() {
			return false
		}
		ctx, cancel := context.WithTimeout(ctx, limits.answer)
		defer cancel()
		out, err := platform.RunSimctl(ctx, nil, simctl("list", "devices", udid)...)
		if err != nil {
			slog.Debug("Cannot tell whether the simulator still boots", "udid", udid, "err", err)
		}
		return bytes.Contains(out, []byte("(Shutdown)"))
	}

	ctx, stop := context.WithCancelCause(ctx)
	progress := newBootProgress()
	var watching sync.WaitGroup
	defer watching.Wait()
	defer stop(nil)
	watching.Go(func() { progress.watch(ctx, udid, limits, isShutdown, stop) })

	_, err := platform.RunSimctl(ctx, nil, simctl("boot", udid)...)
	if err != nil && !strings.Contains(err.Error(), "current state: Boot") { // Booted or Booting
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return fmt.Errorf("simctl boot: %w", err)
	}
	requested.Store(true)
	cmd := procgroup.Command(ctx, "xcrun", append([]string{"simctl"}, simctl("bootstatus", udid)...)...)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = progress, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("booting simulator: %w", context.Cause(ctx))
	}
	if err != nil {
		return fmt.Errorf("simctl bootstatus: %w\n%s", err, &stderr)
	}
	return nil
}
