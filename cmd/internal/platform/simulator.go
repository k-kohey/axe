package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// simctlTimeout only has to catch a simctl that hangs. The first call after the Mac has started
// waits until macOS has prepared the runtimes, which took more than 30 seconds on GitHub's runners.
const simctlTimeout = 3 * time.Minute

// simctlContext returns a context that limits a simctl call.
func simctlContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), simctlTimeout)
}

// Device states as simctl prints them.
const (
	stateBooted       = "Booted"
	stateShutdown     = "Shutdown"
	stateShuttingDown = "Shutting Down"
)

// SimDevice has a name so that other packages can implement SimctlRunner.
type SimDevice = simDevice

type simDevice struct {
	Name                 string `json:"name"`
	UDID                 string `json:"udid"`
	State                string `json:"state"`
	DeviceTypeIdentifier string `json:"deviceTypeIdentifier"`
	RuntimeID            string `json:"-"` // populated by listDevicesInSet, not part of simctl JSON
}

// ResolveSimulator returns the simulator device identifier to use with simctl.
// If flagValue is non-empty, returns it as-is. Otherwise returns "booted".
func ResolveSimulator(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return "booted"
}

// axeDeviceSet is the last part of AxeDeviceSetPath.
const axeDeviceSet = "axe/Simulator Devices"

// AxeDeviceSetPath returns the path to axe's dedicated simulator device set.
func AxeDeviceSetPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Developer", axeDeviceSet), nil
}

// XcodeDeviceSetPath returns the path to the device set that Xcode and simctl use.
func XcodeDeviceSetPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Developer", "CoreSimulator", "Devices"), nil
}

// ensureAxeDeviceSet returns AxeDeviceSetPath and creates the directory on first use, because
// simctl does not accept a device set that does not exist.
func ensureAxeDeviceSet() (string, error) {
	path, err := AxeDeviceSetPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", fmt.Errorf("creating axe device set directory: %w", err)
	}
	return path, nil
}

// ResolveAxeSimulator finds or creates a simulator in the axe device set.
// It returns the UDID, device set path, and whether the device is external
// (belongs to the standard Xcode simulator set rather than the axe set).
//
// Resolution priority:
//  1. preferredUDID (from --device flag) — search axe set first, then standard set
//  2. config.json defaultSimulator — if no session uses it
//  3. First unused device in the axe set
//  4. Auto-create from the latest available iPhone
//
// A device is unused if no session holds its lock. Whether it runs does not matter, be it
// because it was left running or because axe crashed: otherwise the preview would change
// its device type depending on what ran before.
//
// When a device is found in the standard set (isExternal=true), deviceSetPath is
// returned as "" so that downstream simctl commands target the default set.
// External devices are not shut down by axe on exit because the user may be
// using them in other workflows (e.g. Xcode).
//
// NOTE: Race condition with concurrent processes
// The device is locked only when the session starts (DevicePool.AcquireUDID), not here. When
// multiple axe preview processes start simultaneously, the following races may occur:
//   - Two processes both select the same unused device. The later one fails with an error
//     that says that the simulator is in use.
//   - Two processes both reach priority 4, finding no unused devices, and each
//     creates a new simulator. This results in duplicate devices but both work correctly.
//
// A proper fix would hold the lock from the selection on, which means to move the selection
// into the runtime session. The current behavior is acceptable for typical usage since
// duplicate creation is harmless and same-device collision is unlikely in practice.
func ResolveAxeSimulator(ctx context.Context, simctl SimctlRunner, preferredUDID string) (udid, deviceSetPath string, isExternal bool, err error) {
	deviceSetPath, err = ensureAxeDeviceSet()
	if err != nil {
		return "", "", false, err
	}

	listCtx, listCancel := context.WithTimeout(ctx, simctlTimeout)
	defer listCancel()
	devices, axeSetErr := simctl.ListDevices(listCtx, deviceSetPath)

	// Priority 1: explicit preferred UDID.
	if preferredUDID != "" {
		d, external, err := findSimulator(ctx, simctl, preferredUDID, devices, axeSetErr)
		if err != nil {
			return "", "", false, err
		}
		slog.Info("Using specified simulator", "name", d.Name, "udid", d.UDID, "standardXcodeSet", external)
		if external {
			deviceSetPath = ""
		}
		return d.UDID, deviceSetPath, external, nil
	}

	if axeSetErr != nil {
		return "", "", false, fmt.Errorf("listing simulators: %w", axeSetErr)
	}

	// Priority 2-3: pick an unused simulator (config default preferred, then any).
	var defaultUDID string
	store, storeErr := NewConfigStore()
	if storeErr == nil {
		defaultUDID, _ = store.GetDefault()
	}

	locks := NewDeviceLocks(deviceSetPath)
	isUnused := func(d simDevice) bool { return isUnused(locks, d) }
	if selected, ok := selectAvailableSimulator(devices, defaultUDID, isUnused); ok {
		slog.Info("Using simulator", "udid", selected)
		return selected, deviceSetPath, false, nil
	}

	// Priority 4: auto-create from the latest iPhone.
	source, runtime, err := findLatestIPhone(ctx, simctl)
	if err != nil {
		return "", "", false, fmt.Errorf("finding latest iPhone: %w", err)
	}

	slog.Info("Creating simulator in axe device set", "source", source.Name, "deviceType", source.DeviceTypeIdentifier, "runtime", runtime)
	createCtx, createCancel := context.WithTimeout(ctx, simctlTimeout)
	defer createCancel()
	createdUDID, err := simctl.Create(createCtx, nextDeviceName(devices, source.Name), source.DeviceTypeIdentifier, runtime, deviceSetPath)
	if err != nil {
		return "", "", false, fmt.Errorf("creating simulator: %w", err)
	}
	return createdUDID, deviceSetPath, false, nil
}

func isUnused(locks *DeviceLocks, d simDevice) bool {
	// A device that is shutting down is about to become unused; the session waits for it.
	return d.State == stateShuttingDown || !locks.IsHeld(d.UDID)
}

// findSimulator looks for a simulator in the axe device set first, which listing has given devices or
// axeSetErr for, and then in the standard set of Xcode (external).
func findSimulator(ctx context.Context, simctl SimctlRunner, udid string, devices []simDevice, axeSetErr error) (d simDevice, external bool, err error) {
	is := func(d simDevice) bool { return d.UDID == udid }
	if i := slices.IndexFunc(devices, is); i >= 0 {
		return devices[i], false, nil
	}
	xcodeDevices, xcodeErr := listXcodeDevices(ctx, simctl)
	if i := slices.IndexFunc(xcodeDevices, is); i >= 0 {
		return xcodeDevices[i], true, nil
	}
	if err := errors.Join(axeSetErr, xcodeErr); err != nil {
		return simDevice{}, false, fmt.Errorf("looking for simulator %s: %w", udid, err)
	}
	return simDevice{}, false, fmt.Errorf("%w: %s not found in axe device set or standard Xcode simulator set. Run 'axe preview simulator list' or 'xcrun simctl list devices' to see available devices", ErrDeviceUnavailable, udid)
}

func listXcodeDevices(ctx context.Context, simctl SimctlRunner) ([]simDevice, error) {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	out, err := simctl.ListAllDevices(ctx, true)
	if err != nil {
		return nil, err
	}
	return parseDevicesJSON(out)
}

// selectAvailableSimulator picks an unused simulator from devices.
// defaultUDID is tried first; if it is in use or absent, the other devices
// are checked. Returns ("", false) if every device is in use.
func selectAvailableSimulator(devices []simDevice, defaultUDID string, isUnused func(simDevice) bool) (string, bool) {
	// Prefer the configured default if it is unused.
	if defaultUDID != "" {
		i := slices.IndexFunc(devices, func(d simDevice) bool { return d.UDID == defaultUDID })
		switch {
		case i < 0:
			slog.Warn("Default simulator not found in device set, falling back to auto-select", "udid", defaultUDID)
		case isUnused(devices[i]):
			return defaultUDID, true
		default:
			slog.Warn("Default simulator is in use, selecting another", "udid", defaultUDID, "state", devices[i].State)
		}
	}

	// Fall back to the first unused device.
	if i := slices.IndexFunc(devices, isUnused); i >= 0 {
		return devices[i].UDID, true
	}
	return "", false
}

// DeviceChoice is what the user wants to see a preview on.
type DeviceChoice struct {
	UDID                string // "" for any simulator of the kind
	DeviceType, Runtime string
	// IsDefault means that UDID is the default simulator of the user. If it cannot be used, any one of the
	// kind is fine, unlike for a simulator that the user has named for this command.
	IsDefault bool
}

// ChooseDevice returns the simulator preferredUDID, else the default one of the user, else the kind of the
// latest iPhone. Of a default simulator that is in use, it is only the kind, too.
func ChooseDevice(ctx context.Context, simctl SimctlRunner, preferredUDID string) (DeviceChoice, error) {
	latestIPhone := func() (c DeviceChoice, err error) {
		c.DeviceType, c.Runtime, err = FindDefaultDeviceSpec(ctx, simctl)
		return c, err
	}
	udid := preferredUDID
	if udid == "" {
		if store, err := NewConfigStore(); err == nil {
			udid, _ = store.GetDefault()
		}
	}
	if udid == "" {
		return latestIPhone()
	}
	listCtx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	devices, axeSetErr := listAxeDevices(listCtx, simctl)
	d, _, err := findSimulator(ctx, simctl, udid, devices, axeSetErr)
	choice := DeviceChoice{UDID: udid, DeviceType: d.DeviceTypeIdentifier, Runtime: d.RuntimeID, IsDefault: preferredUDID == ""}
	if preferredUDID != "" {
		return choice, err
	}
	if err != nil {
		slog.Warn("Using the latest iPhone instead of the default simulator", "err", err)
		return latestIPhone()
	}
	deviceSetPath, err := AxeDeviceSetPath()
	if err != nil {
		return DeviceChoice{}, err
	}
	if !isUnused(NewDeviceLocks(deviceSetPath), d) {
		slog.Warn("Default simulator is in use, using another one like it", "udid", udid)
		choice.UDID, choice.IsDefault = "", false
	}
	return choice, nil
}

// FindDefaultDeviceSpec returns the device type and runtime identifiers
// for the latest available iPhone. Used by DevicePool.Acquire in report mode.
func FindDefaultDeviceSpec(ctx context.Context, simctl SimctlRunner) (deviceType, runtime string, err error) {
	dev, rt, err := findLatestIPhone(ctx, simctl)
	if err != nil {
		return "", "", err
	}
	return dev.DeviceTypeIdentifier, rt, nil
}

// findLatestIPhone selects the latest available iPhone from the default device set
// without booting it. The selection prefers the highest iOS version and, among
// devices on the same version, the lexicographically largest name.
// Returns the device and its runtime key (e.g. "com.apple.CoreSimulator.SimRuntime.iOS-18-2").
func findLatestIPhone(ctx context.Context, simctl SimctlRunner) (simDevice, string, error) {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()

	out, err := simctl.ListAllDevices(ctx, true)
	if err != nil {
		return simDevice{}, "", fmt.Errorf("listing available devices: %w", err)
	}

	return selectLatestIPhone(out)
}

// selectLatestIPhone parses simctl JSON output and selects the best iPhone device.
// Exported for testing.
func selectLatestIPhone(jsonData []byte) (simDevice, string, error) {
	var result struct {
		Devices map[string][]simDevice `json:"devices"`
	}
	if err := json.Unmarshal(jsonData, &result); err != nil {
		return simDevice{}, "", fmt.Errorf("parsing simctl output: %w", err)
	}

	var best simDevice
	var bestRuntime string
	var bestVersion []int
	for runtime, devices := range result.Devices {
		version := parseIOSVersion(runtime)
		if version == nil {
			continue
		}
		for _, d := range devices {
			if !strings.Contains(d.Name, "iPhone") {
				continue
			}
			if cmp.Or(slices.Compare(version, bestVersion), cmp.Compare(d.Name, best.Name)) > 0 {
				best = d
				bestRuntime = runtime
				bestVersion = version
			}
		}
	}

	if best.UDID == "" {
		return simDevice{}, "", fmt.Errorf("no available iPhone simulator found")
	}
	return best, bestRuntime, nil
}

// parseDevicesJSON parses simctl "list devices --json" output into a flat slice of simDevice.
func parseDevicesJSON(data []byte) ([]simDevice, error) {
	var result struct {
		Devices map[string][]simDevice `json:"devices"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parsing simctl output: %w", err)
	}

	var all []simDevice
	for runtime, devices := range result.Devices {
		for i := range devices {
			devices[i].RuntimeID = runtime
		}
		all = append(all, devices...)
	}
	// Sort by name for deterministic, user-friendly ordering (map iteration is random).
	slices.SortFunc(all, func(a, b simDevice) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.RuntimeID, b.RuntimeID), cmp.Compare(a.UDID, b.UDID))
	})
	return all, nil
}

// iosVersionRe matches a simctl runtime key like "com.apple.CoreSimulator.SimRuntime.iOS-18-2",
// which may also have a patch version.
var iosVersionRe = regexp.MustCompile(`iOS-(\d+(?:-\d+)*)`)

// parseIOSVersion returns the numbers of the iOS version in a simctl runtime key, or nil if the
// key does not represent an iOS runtime.
func parseIOSVersion(runtime string) []int {
	m := iosVersionRe.FindStringSubmatch(runtime)
	if m == nil {
		return nil
	}
	var version []int
	for number := range strings.SplitSeq(m[1], "-") {
		n, _ := strconv.Atoi(number)
		version = append(version, n)
	}
	return version
}
