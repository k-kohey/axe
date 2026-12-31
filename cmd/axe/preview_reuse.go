package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/spf13/cobra"
)

// addFreshFlag adds --fresh to a command that shows previews.
func addFreshFlag(cmd *cobra.Command, fresh *bool, byDefault bool) {
	cmd.Flags().BoolVar(fresh, "fresh", byDefault,
		"boot the simulator and install the app even if a previous run left them ready, and shut the simulator down on exit")
}

// isCI reports whether this runs in CI, where usually no next run benefits from a
// simulator that is left running.
func isCI() bool {
	return os.Getenv("CI") != ""
}

// simulatorReuse returns how sessions hand on simulators, or nil for --fresh.
func simulatorReuse(fresh bool) *platform.Reuse {
	if fresh {
		return nil
	}
	return &platform.Reuse{StartExpirer: startExpirer}
}

// expireCommand is the command line of simulatorExpireCmd.
var expireCommand = []string{"preview", "simulator", "expire"}

// startExpirer runs simulatorExpireCmd in a process that survives this one and its terminal.
func startExpirer(udid string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, append(slices.Clone(expireCommand), udid)...)
	cmd.Dir = "/" // the current directory may be deleted or unmounted meanwhile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

var simulatorExpireCmd = &cobra.Command{
	Use:    "expire <udid>",
	Short:  "Shut down a simulator that was left running, once its idle time is over",
	Hidden: true, // axe starts it by itself
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		deviceSetPath, err := platform.AxeDeviceSetPath()
		if err != nil {
			return err
		}
		if err := platform.ExpireIdleDevice(context.Background(), &platform.RealSimctlRunner{}, deviceSetPath, args[0]); err != nil {
			return fmt.Errorf("shutting down idle simulator: %w", err)
		}
		return nil
	},
}

func init() {
	simulatorCmd.AddCommand(simulatorExpireCmd)
}
