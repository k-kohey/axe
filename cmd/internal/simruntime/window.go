package simruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/procgroup"
)

// errNoSimulatorApp is returned with Xcode 27 or later, where Device Hub replaced the
// Simulator app. Device Hub only shows simulators of Xcode's own device set.
var errNoSimulatorApp = errors.New("this Xcode has no Simulator app to show the preview in. " +
	"To see it in Device Hub, pass a simulator of `xcrun simctl list devices` with --device")

// showWindow shows a booted device of the given set in the Simulator app, until ctx is done.
func showWindow(ctx context.Context, udid, deviceSetPath string) error {
	out, err := procgroup.Command(ctx, "xcode-select", "-p").Output()
	if err != nil {
		return fmt.Errorf("locating Xcode: %w", err)
	}
	app := simulatorApp(strings.TrimSpace(string(out)))
	if app == "" {
		return errNoSimulatorApp
	}
	cmd := procgroup.Command(ctx, app, "-DeviceSetPath", deviceSetPath, "-CurrentDeviceUDID", udid)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting the Simulator app: %w", err)
	}
	go func() { _ = cmd.Wait() }() // only reaps the process; the user may quit the app at any time
	return nil
}

// simulatorApp returns the executable of the Simulator app, or "" if this Xcode has none.
func simulatorApp(developerDir string) string {
	path := filepath.Join(developerDir, "Applications", "Simulator.app", "Contents", "MacOS", "Simulator")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}
