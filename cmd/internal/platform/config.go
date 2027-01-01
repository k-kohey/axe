package platform

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/k-kohey/axe/internal/procgroup"
	"howett.net/plist"
)

// ProcessLister abstracts process listing for testability.
type ProcessLister interface {
	ListProcesses() (string, error)
}

// RealProcessLister executes the real ps command.
type RealProcessLister struct{}

func (r *RealProcessLister) ListProcesses() (string, error) {
	cmd := exec.Command("ps", "-eo", "pid,args")
	procgroup.Setup(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to run ps: %w", err)
	}
	return string(out), nil
}

// DetectXcodeProject looks for a single .xcworkspace or .xcodeproj in
// the current directory and returns the detected project/workspace path.
// .xcworkspace is preferred over .xcodeproj (workspace contains project + deps).
// If zero or multiple candidates are found, empty strings are returned
// so that the caller can fall back to other sources.
func DetectXcodeProject() (project, workspace string) {
	workspaces, _ := filepath.Glob("*.xcworkspace")
	if len(workspaces) > 1 {
		slog.Warn("Multiple workspaces found; skipping auto-detect", "paths", workspaces)
		return "", ""
	}
	if len(workspaces) == 1 {
		slog.Info("Auto-detected workspace", "path", workspaces[0])
		return "", workspaces[0]
	}

	projects, _ := filepath.Glob("*.xcodeproj")
	if len(projects) > 1 {
		slog.Warn("Multiple projects found; skipping auto-detect", "paths", projects)
		return "", ""
	}
	if len(projects) == 1 {
		slog.Info("Auto-detected project", "path", projects[0])
		return projects[0], ""
	}

	return "", ""
}

// ReadRC parses the .axerc file in the current directory and returns
// all key-value pairs as a map. The file format is KEY=VALUE, one per line.
// Lines starting with '#' are treated as comments. Returns an empty map
// if the file does not exist or cannot be read.
func ReadRC() map[string]string {
	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}

	f, err := os.Open(filepath.Join(cwd, ".axerc"))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	m := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = v
		}
	}
	return m
}

// ResolveAppName returns APP_NAME from the flag value or .axerc file in the current directory.
func ResolveAppName(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}

	if rc := ReadRC(); rc != nil {
		if v := rc["APP_NAME"]; v != "" {
			return v, nil
		}
	}

	return "", fmt.Errorf("APP_NAME not specified. Use --app <name> or set APP_NAME in .axerc")
}

// SimProcess represents a running app process on an iOS simulator.
type SimProcess struct {
	PID        int    `json:"pid"`
	App        string `json:"app"`
	BundleID   string `json:"bundle_id"`
	DeviceUDID string `json:"device_udid"`
	DeviceName string `json:"device_name"`
}

// appProcessRe matches a line of ps for an executable in an app on a simulator: the process id,
// the path of the app, the UDID of the simulator, the name of the app and what follows.
var appProcessRe = regexp.MustCompile(`^(\d+) +(.*?/CoreSimulator/Devices/([0-9A-Fa-f-]+)/.*?/([^/]+)\.app)/(.*)`)

// ListSimulatorProcesses returns all app processes running on iOS simulators.
func ListSimulatorProcesses(simctl SimctlRunner, pl ProcessLister) ([]SimProcess, error) {
	deviceMap, err := buildDeviceMap(simctl)
	if err != nil {
		return nil, err
	}

	psOut, err := pl.ListProcesses()
	if err != nil {
		return nil, err
	}

	return parseSimulatorProcesses(psOut, deviceMap), nil
}

// parseSimulatorProcesses parses ps output and returns simulator app processes.
func parseSimulatorProcesses(psOutput string, deviceMap map[string]string) []SimProcess {
	var procs []SimProcess
	for line := range strings.Lines(psOutput) {
		match := appProcessRe.FindStringSubmatch(strings.TrimSpace(line))
		// The widgets and other extensions of an app are processes of their own.
		if match == nil || strings.Contains(match[5], ".appex/") {
			continue
		}
		pid, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		appPath, udid, app := match[2], match[3], match[4]
		procs = append(procs, SimProcess{
			PID:        pid,
			App:        app,
			BundleID:   readBundleID(appPath),
			DeviceUDID: udid,
			DeviceName: cmp.Or(deviceMap[udid], "unknown"),
		})
	}
	return procs
}

// readBundleID reads CFBundleIdentifier from the Info.plist inside an .app bundle.
func readBundleID(appPath string) string {
	data, err := os.ReadFile(filepath.Join(appPath, "Info.plist"))
	if err != nil {
		return ""
	}
	var info struct {
		BundleID string `plist:"CFBundleIdentifier"`
	}
	if _, err := plist.Unmarshal(data, &info); err != nil {
		return ""
	}
	return info.BundleID
}

// FindProcess returns the PID of the named process by searching simulator processes.
// If device is non-empty and not "booted", only processes on that device are matched.
// When multiple processes match, the first PID is used and a warning is logged.
func FindProcess(simctl SimctlRunner, pl ProcessLister, name string, device string) (int, error) {
	procs, err := ListSimulatorProcesses(simctl, pl)
	if err != nil {
		return 0, fmt.Errorf("looking for process '%s': %w", name, err)
	}

	matched := matchProcesses(procs, name, device)

	if len(matched) == 0 {
		return 0, fmt.Errorf("process '%s' not found. Is the app running?", name)
	}

	if len(matched) > 1 {
		pids := make([]string, len(matched))
		for i, p := range matched {
			pids[i] = fmt.Sprintf("%d(%s)", p.PID, p.DeviceName)
		}
		slog.Warn("Multiple processes found", "name", name, "pids", pids, "selected", matched[0].PID)
	}

	return matched[0].PID, nil
}

// matchProcesses filters processes by app name and optionally by device.
// The device value is matched against both DeviceUDID and DeviceName,
// since simctl accepts either form. If device is empty or "booted",
// all matching processes are returned.
func matchProcesses(procs []SimProcess, name string, device string) []SimProcess {
	var matched []SimProcess
	for _, p := range procs {
		if p.App != name {
			continue
		}
		if device != "" && device != "booted" && p.DeviceUDID != device && p.DeviceName != device {
			continue
		}
		matched = append(matched, p)
	}
	return matched
}

func buildDeviceMap(simctl SimctlRunner) (map[string]string, error) {
	ctx, cancel := simctlContext()
	defer cancel()

	out, err := simctl.ListAllDevices(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list devices: %w", err)
	}

	var result struct {
		Devices map[string][]struct {
			Name string `json:"name"`
			UDID string `json:"udid"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("failed to parse simctl JSON: %w", err)
	}

	m := make(map[string]string)
	for _, devices := range result.Devices {
		for _, d := range devices {
			m[d.UDID] = d.Name
		}
	}
	return m, nil
}
