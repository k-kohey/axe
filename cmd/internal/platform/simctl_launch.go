package platform

import (
	"log/slog"
	"strconv"
	"strings"
)

// LaunchArgs are the simctl arguments that start a new process of the app. Without the flag,
// simctl brings a running app to the front, which ignores the environment of the launch.
func LaunchArgs(udid, bundleID string) []string {
	return []string{"launch", "--terminate-running-process", udid, bundleID}
}

// LaunchedPID returns the process id that simctl launch printed as "<bundle-id>: <pid>",
// or 0 if there is none.
func LaunchedPID(output []byte, bundleID string) int {
	for line := range strings.Lines(string(output)) {
		if after, ok := strings.CutPrefix(line, bundleID+": "); ok {
			if pid, err := strconv.Atoi(strings.TrimSpace(after)); err == nil && pid > 0 {
				return pid
			}
		}
	}
	slog.Warn("simctl launch did not print a process id, so a crash at launch is noticed late", "output", string(output))
	return 0
}
