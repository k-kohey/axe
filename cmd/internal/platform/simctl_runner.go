package platform

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/procgroup"
)

// SimctlRunner abstracts xcrun simctl operations for testability.
type SimctlRunner interface {
	ListDevices(ctx context.Context, setPath string) ([]simDevice, error)
	Clone(ctx context.Context, sourceUDID, name, setPath string) (string, error)
	Create(ctx context.Context, name, deviceType, runtime, setPath string) (string, error)
	Shutdown(ctx context.Context, udid, setPath string) error
	Delete(ctx context.Context, udid, setPath string) error
	// Boot boots a simulator in the default (standard) device set.
	// Returns nil if the device is already booted.
	Boot(ctx context.Context, udid string) error

	// ListAllDevices returns raw JSON for all simulator devices (no --set filter).
	// If onlyAvailable is true, only available devices are listed.
	ListAllDevices(ctx context.Context, onlyAvailable bool) ([]byte, error)
	// ListRuntimes returns raw JSON for available runtimes.
	ListRuntimes(ctx context.Context) ([]byte, error)
	// ListDeviceTypes returns raw JSON for device types.
	ListDeviceTypes(ctx context.Context) ([]byte, error)
}

// RealSimctlRunner executes real xcrun simctl commands.
type RealSimctlRunner struct{}

// RunSimctl runs simctl with env on top of the environment of axe, and returns what it prints to
// stdout. Its stderr only goes into the error, because simctl also prints warnings there when it
// succeeds.
func RunSimctl(ctx context.Context, env map[string]string, args ...string) ([]byte, error) {
	cmd := procgroup.Command(ctx, "xcrun", append([]string{"simctl"}, args...)...)
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w\n%s%s", err, out, &stderr)
	}
	return out, nil
}

func (r *RealSimctlRunner) ListDevices(ctx context.Context, setPath string) ([]simDevice, error) {
	out, err := RunSimctl(ctx, nil, "--set", setPath, "list", "devices", "--json")
	if err != nil {
		return nil, fmt.Errorf("simctl list devices in set: %w", err)
	}
	return parseDevicesJSON(out)
}

func (r *RealSimctlRunner) Clone(ctx context.Context, sourceUDID, name, setPath string) (string, error) {
	out, err := RunSimctl(ctx, nil, "--set", setPath, "clone", sourceUDID, name)
	if err != nil {
		return "", fmt.Errorf("simctl clone: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (r *RealSimctlRunner) Create(ctx context.Context, name, deviceType, runtime, setPath string) (string, error) {
	out, err := RunSimctl(ctx, nil, "--set", setPath, "create", name, deviceType, runtime)
	if err != nil {
		return "", fmt.Errorf("simctl create: %w", err)
	}
	udid := strings.TrimSpace(string(out))
	if err := skipIntelligenceNotice(filepath.Join(setPath, udid)); err != nil {
		slog.Debug("A notification may cover the first previews", "udid", udid, "err", err)
	}
	return udid, nil
}

func (r *RealSimctlRunner) Shutdown(ctx context.Context, udid, setPath string) error {
	_, err := RunSimctl(ctx, nil, "--set", setPath, "shutdown", udid)
	// "Unable to shutdown device in current state: Shutdown" means the device
	// is already shut down — treat as success.
	if err != nil && !strings.Contains(err.Error(), "current state: Shutdown") {
		return fmt.Errorf("simctl shutdown: %w", err)
	}
	return nil
}

func (r *RealSimctlRunner) Delete(ctx context.Context, udid, setPath string) error {
	if _, err := RunSimctl(ctx, nil, "--set", setPath, "delete", udid); err != nil {
		return fmt.Errorf("simctl delete: %w", err)
	}
	return nil
}

func (r *RealSimctlRunner) Boot(ctx context.Context, udid string) error {
	_, err := RunSimctl(ctx, nil, "boot", udid)
	// "Unable to boot device in current state: Booted" means it is
	// already running — treat as success.
	if err != nil && !strings.Contains(err.Error(), "current state: Booted") {
		return fmt.Errorf("simctl boot: %w", err)
	}
	return nil
}

func (r *RealSimctlRunner) ListAllDevices(ctx context.Context, onlyAvailable bool) ([]byte, error) {
	args := []string{"list", "devices"}
	if onlyAvailable {
		args = append(args, "available")
	}
	out, err := RunSimctl(ctx, nil, append(args, "--json")...)
	if err != nil {
		return nil, fmt.Errorf("simctl list devices: %w", err)
	}
	return out, nil
}

func (r *RealSimctlRunner) ListRuntimes(ctx context.Context) ([]byte, error) {
	out, err := RunSimctl(ctx, nil, "list", "runtimes", "available", "--json")
	if err != nil {
		return nil, fmt.Errorf("simctl list runtimes: %w", err)
	}
	return out, nil
}

func (r *RealSimctlRunner) ListDeviceTypes(ctx context.Context) ([]byte, error) {
	out, err := RunSimctl(ctx, nil, "list", "devicetypes", "--json")
	if err != nil {
		return nil, fmt.Errorf("simctl list devicetypes: %w", err)
	}
	return out, nil
}
