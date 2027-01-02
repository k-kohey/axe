package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const gcMaxAge = 14 * 24 * time.Hour // 2 weeks

// deviceMeta is persisted as <deviceSetPath>/<udid>.meta.json.
type deviceMeta struct {
	LastUsed time.Time `json:"lastUsed"`

	// AutoCreated means that axe made the device for a session, so GarbageCollect may delete it. axe up to
	// 0.0.17 also recorded the use of devices that the user had added, without this field. Nothing tells
	// those from its own ones, so it deletes neither. The own ones that are left over only take up space.
	AutoCreated bool `json:"autoCreated"`
}

// lockWait is how long a session waits for the lock of the device it was told to use.
const lockWait = 5 * time.Second

// ownLockWait is lockWait for a device that a session of this process has. When that one ends because its
// app does not build, the simulator can still be booting, and it takes a while to end that.
const ownLockWait = 30 * time.Second

// AcquiredDevice is a simulator that this process holds the lock of.
type AcquiredDevice struct {
	UDID string
	// Running means that an earlier session left the device running. Otherwise it is shut
	// down and has to be booted.
	Running bool
}

// DevicePool hands out the simulators of a device set to the sessions of this process.
// Other axe processes do the same with the same set, so the state of a device is only
// trusted while holding its lock.
type DevicePool struct {
	mu            sync.Mutex
	deviceSetPath string
	inUse         map[string]bool // UDIDs that this process holds
	locks         *DeviceLocks
	leases        idleLeases
	simctl        SimctlRunner
	reuse         *Reuse // nil boots and shuts down a device for every session
}

// NewDevicePool creates a DevicePool using the given SimctlRunner and device set path.
func NewDevicePool(simctl SimctlRunner, deviceSetPath string, reuse *Reuse) *DevicePool {
	return &DevicePool{
		deviceSetPath: deviceSetPath,
		inUse:         make(map[string]bool),
		locks:         NewDeviceLocks(deviceSetPath),
		leases:        idleLeases{setPath: deviceSetPath},
		simctl:        simctl,
		reuse:         reuse,
	}
}

// Acquire obtains a simulator matching deviceType + runtime.
// Priority: 1. Running device left by an earlier session → 2. Shutdown device
// → 3. Clone existing → 4. Create new.
func (p *DevicePool) Acquire(ctx context.Context, deviceType, runtime string) (AcquiredDevice, error) {
	devices, err := p.listDevices(ctx)
	if err != nil {
		return AcquiredDevice{}, fmt.Errorf("listing devices: %w", err)
	}

	// Find the unused devices and a clone source (any device with matching type+runtime).
	var cloneSource string
	var running, stopped []simDevice
	for _, d := range devices {
		if d.DeviceTypeIdentifier != deviceType || d.RuntimeID != runtime {
			continue
		}
		if cloneSource == "" {
			cloneSource = d.UDID
		}
		switch {
		case p.isReusable(d):
			running = append(running, d)
		case p.leases.isUnused(d):
			stopped = append(stopped, d)
		}
	}
	for _, d := range slices.Concat(running, stopped) {
		device, err := p.claim(ctx, d)
		if err != nil {
			// Most likely another session was faster.
			slog.Debug("Cannot take device", "udid", d.UDID, "err", err)
			continue
		}
		p.updateMetaFile(d.UDID)
		slog.Info("Using existing device from set", "udid", d.UDID, "running", device.Running, "deviceType", deviceType, "runtime", runtime)
		return device, nil
	}

	// Priority 3: clone an existing device.
	name := nextDeviceName(devices, deviceTypeBaseNameFromID(deviceType))
	if cloneSource != "" {
		cloneCtx, cloneCancel := context.WithTimeout(ctx, simctlTimeout)
		udid, err := p.simctl.Clone(cloneCtx, cloneSource, name, p.deviceSetPath)
		cloneCancel()
		if err != nil {
			slog.Warn("Clone failed, falling back to create", "source", cloneSource, "err", err)
		} else if device, err := p.claimNew(ctx, udid); err == nil {
			slog.Info("Cloned device", "udid", udid, "source", cloneSource)
			return device, nil
		}
	}

	// Priority 4: create a new device.
	// Retry if a concurrent Acquire claims the device between Create and claimNew.
	const maxCreateRetries = 3
	for range maxCreateRetries {
		createCtx, createCancel := context.WithTimeout(ctx, simctlTimeout)
		udid, err := p.simctl.Create(createCtx, name, deviceType, runtime, p.deviceSetPath)
		createCancel()
		if err != nil {
			return AcquiredDevice{}, fmt.Errorf("creating device: %w", err)
		}
		if device, err := p.claimNew(ctx, udid); err == nil {
			slog.Info("Created new device", "udid", udid, "deviceType", deviceType, "runtime", runtime)
			return device, nil
		}
	}
	return AcquiredDevice{}, fmt.Errorf("failed to create device after %d attempts (concurrent claim conflicts)", maxCreateRetries)
}

// AcquireUDID obtains the given simulator. It fails if another session uses it.
func (p *DevicePool) AcquireUDID(ctx context.Context, udid string) (AcquiredDevice, error) {
	wait := lockWait
	if p.locks.holds(udid) {
		wait = ownLockWait
	}
	if err := p.locks.LockWithin(ctx, udid, wait); err != nil {
		return AcquiredDevice{}, err
	}
	if p.locks.isXcodeDeviceSet() {
		return AcquiredDevice{UDID: udid}, nil
	}
	devices, err := p.listDevices(ctx)
	if err != nil {
		p.locks.Unlock(udid)
		return AcquiredDevice{}, err
	}
	for _, d := range devices {
		if d.UDID != udid {
			continue
		}
		device, err := p.take(ctx, d)
		if err == nil {
			p.updateMetaFile(udid)
		}
		return device, err
	}
	p.locks.Unlock(udid)
	return AcquiredDevice{}, fmt.Errorf("%w: %s not found in %s", ErrDeviceUnavailable, udid, p.deviceSetPath)
}

// isReusable reports whether a session may continue with the device as it runs.
func (p *DevicePool) isReusable(d simDevice) bool {
	return p.reuse != nil && d.State == stateBooted && p.leases.isValid(d.UDID)
}

// claim locks a device and takes it.
func (p *DevicePool) claim(ctx context.Context, d simDevice) (AcquiredDevice, error) {
	if err := p.locks.Lock(d.UDID); err != nil {
		return AcquiredDevice{}, err
	}
	return p.take(ctx, d)
}

// claimNew claims a device that was just cloned or created. Losing it to a concurrent
// Acquire is fine: that session uses it instead. The other session cannot tell who has made the device,
// so that is recorded first.
func (p *DevicePool) claimNew(ctx context.Context, udid string) (AcquiredDevice, error) {
	p.writeMetaFile(udid, deviceMeta{LastUsed: time.Now(), AutoCreated: true})
	device, err := p.claim(ctx, simDevice{UDID: udid, State: stateShutdown})
	if err != nil {
		slog.Debug("New device already claimed by concurrent acquire", "udid", udid, "err", err)
		return AcquiredDevice{}, err
	}
	return device, nil
}

// take makes a locked device usable for a session. d may have been listed before the
// device was locked. The lease then tells whether a session ran in between, because every
// session that keeps the device running leaves one.
func (p *DevicePool) take(ctx context.Context, d simDevice) (AcquiredDevice, error) {
	running := p.isReusable(d)
	_, wasIdle := p.leases.expiry(d.UDID)
	err := p.leases.revoke(d.UDID)
	if err == nil && !running && (wasIdle || d.State != stateShutdown) {
		err = p.shutdown(ctx, d.UDID)
	}
	if err != nil {
		p.locks.Unlock(d.UDID)
		return AcquiredDevice{}, err
	}

	p.mu.Lock()
	p.inUse[d.UDID] = true
	p.mu.Unlock()
	return AcquiredDevice{UDID: d.UDID, Running: running}, nil
}

// Release gives a device back. With keep, and if the pool reuses devices, it stays running
// for a while, so that the next session does not have to boot it. Otherwise it is shut
// down. Devices of Xcode's own set are left as they are.
func (p *DevicePool) Release(ctx context.Context, udid string, keep bool) error {
	if p.locks.isXcodeDeviceSet() {
		p.locks.Unlock(udid)
		return nil
	}
	p.mu.Lock()
	held := p.inUse[udid]
	delete(p.inUse, udid)
	p.mu.Unlock()
	if !held {
		return fmt.Errorf("device %s not found in active pool", udid)
	}
	p.updateMetaFile(udid)

	if keep && p.reuse != nil {
		err := p.leaveRunning(udid)
		if err == nil {
			p.locks.Unlock(udid)
			slog.Info("Left device running for the next session", "udid", udid, "for", idleTime)
			p.stopOtherIdleDevices(ctx, udid)
			return nil
		}
		slog.Warn("Cannot leave the simulator running for the next session", "udid", udid, "err", err)
	}

	defer p.locks.Unlock(udid)
	if err := p.shutdown(ctx, udid); err != nil {
		return fmt.Errorf("shutting down device %s: %w", udid, err)
	}
	slog.Info("Shut down released device", "udid", udid)
	return nil
}

func (p *DevicePool) leaveRunning(udid string) error {
	if err := p.leases.grant(udid, time.Now().Add(idleTime)); err != nil {
		return err
	}
	if err := p.reuse.StartExpirer(udid); err != nil {
		return errors.Join(fmt.Errorf("starting the process that shuts it down later: %w", err), p.leases.revoke(udid))
	}
	return nil
}

// stopOtherIdleDevices limits the idle devices to one, because each takes a lot of memory.
func (p *DevicePool) stopOtherIdleDevices(ctx context.Context, udid string) {
	for _, other := range p.leases.udids() {
		if other == udid {
			continue
		}
		if err := p.stopUnused(ctx, other, true); err != nil {
			slog.Debug("Failed to stop idle device", "udid", other, "err", err)
		}
	}
}

// stopUnused shuts down a device that no session uses. Unless force is set, a device
// whose idle time is not over keeps running. It fails if the device is in use.
func (p *DevicePool) stopUnused(ctx context.Context, udid string, force bool) error {
	if err := p.locks.Lock(udid); err != nil {
		return err
	}
	defer p.locks.Unlock(udid)
	if !force && p.leases.isValid(udid) {
		return nil
	}
	if err := p.shutdown(ctx, udid); err != nil {
		return err
	}
	return p.leases.revoke(udid)
}

// ShutdownAll shuts down the devices that this process still holds.
// Called at process exit for cleanup.
func (p *DevicePool) ShutdownAll(ctx context.Context) {
	p.mu.Lock()
	held := p.inUse
	p.inUse = make(map[string]bool)
	p.mu.Unlock()

	for udid := range held {
		p.updateMetaFile(udid)
		if err := p.shutdown(ctx, udid); err != nil {
			slog.Debug("Failed to shutdown device during ShutdownAll", "udid", udid, "err", err)
		}
		p.locks.Unlock(udid)
	}
}

// CleanupOrphans shuts down the Booted devices that no process uses and that were not
// left running for the next session, or whose time for that is over.
// Called at process startup before accepting streams.
func (p *DevicePool) CleanupOrphans(ctx context.Context) error {
	devices, err := p.listDevices(ctx)
	if err != nil {
		return fmt.Errorf("listing devices for orphan cleanup: %w", err)
	}

	for _, d := range devices {
		if d.State != stateBooted || p.locks.IsHeld(d.UDID) || p.leases.isValid(d.UDID) {
			continue
		}
		slog.Info("Cleaning up orphaned device", "udid", d.UDID, "name", d.Name)
		if err := p.stopUnused(ctx, d.UDID, false); err != nil {
			slog.Warn("Failed to shutdown orphaned device", "udid", d.UDID, "err", err)
		}
	}
	p.forgetDeletedDevices(devices)
	return nil
}

// forgetDeletedDevices deletes the leases of devices that were deleted without axe.
func (p *DevicePool) forgetDeletedDevices(existing []simDevice) {
	for _, udid := range p.leases.udids() {
		if slices.ContainsFunc(existing, func(d simDevice) bool { return d.UDID == udid }) {
			continue
		}
		if err := p.locks.Lock(udid); err != nil {
			continue // created after the listing
		}
		if err := p.leases.revoke(udid); err != nil {
			slog.Debug("Failed to forget deleted device", "udid", udid, "err", err)
		}
		p.locks.Unlock(udid)
	}
}

func (p *DevicePool) listDevices(ctx context.Context) ([]simDevice, error) {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	return p.simctl.ListDevices(ctx, p.deviceSetPath)
}

func (p *DevicePool) shutdown(ctx context.Context, udid string) error {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	return p.simctl.Shutdown(ctx, udid, p.deviceSetPath)
}

// GarbageCollect deletes devices that axe has made and that haven't been used in gcMaxAge.
// Called at process exit to prevent disk bloat.
func (p *DevicePool) GarbageCollect(ctx context.Context) {
	devices, err := p.listDevices(ctx)
	if err != nil {
		slog.Debug("Failed to list devices for GC", "err", err)
		return
	}

	expired := slices.DeleteFunc(devices, func(d simDevice) bool { return !p.isExpired(d.UDID) })
	for _, d := range expired {
		if err := p.deleteExpired(ctx, d); err != nil {
			slog.Warn("Failed to delete expired device", "udid", d.UDID, "name", d.Name, "err", err)
		}
	}
}

// isExpired is false for a device without a readable meta file, whose age is unknown.
func (p *DevicePool) isExpired(udid string) bool {
	meta, err := p.readMetaFile(udid)
	return err == nil && meta.AutoCreated && time.Since(meta.LastUsed) > gcMaxAge
}

func (p *DevicePool) deleteExpired(ctx context.Context, d simDevice) error {
	if err := p.locks.Lock(d.UDID); err != nil {
		slog.Debug("Skipping GC of locked device", "udid", d.UDID, "err", err)
		return nil
	}
	defer p.locks.Unlock(d.UDID)
	// The device may have been used and released since it was found to be expired.
	if !p.isExpired(d.UDID) {
		return nil
	}
	slog.Info("Garbage collecting expired device", "udid", d.UDID, "name", d.Name)
	return p.delete(ctx, d.UDID)
}

// deleteUnused deletes a device and shuts it down before, if necessary. It fails if the
// device is in use.
func (p *DevicePool) deleteUnused(ctx context.Context, d simDevice) error {
	if err := p.locks.Lock(d.UDID); err != nil {
		return err
	}
	defer p.locks.Unlock(d.UDID)
	if _, isIdle := p.leases.expiry(d.UDID); isIdle || d.State != stateShutdown {
		if err := p.shutdown(ctx, d.UDID); err != nil {
			return err
		}
	}
	return p.delete(ctx, d.UDID)
}

// delete deletes a locked device and what axe has recorded about it.
func (p *DevicePool) delete(ctx context.Context, udid string) error {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	if err := p.simctl.Delete(ctx, udid, p.deviceSetPath); err != nil {
		return err // without the meta file, GarbageCollect would never try again
	}
	if err := os.Remove(p.metaPath(udid)); err != nil && !os.IsNotExist(err) {
		slog.Debug("Failed to remove meta file", "udid", udid, "err", err)
	}
	if err := p.leases.revoke(udid); err != nil {
		slog.Debug("Failed to remove lease", "udid", udid, "err", err)
	}
	// Removed while the flock is still held. A process that opened the
	// file before this can only lock it for a device that no longer exists.
	p.locks.remove(udid)
	return nil
}

func (p *DevicePool) metaPath(udid string) string {
	return filepath.Join(p.deviceSetPath, udid+".meta.json")
}

// updateMetaFile records that the device was used just now, unless it has no meta file. Only devices
// that axe has made for a session get one. Others, like those that the user added, are never collected,
// because their stored values would be lost.
func (p *DevicePool) updateMetaFile(udid string) {
	if meta, err := p.readMetaFile(udid); err == nil {
		meta.LastUsed = time.Now()
		p.writeMetaFile(udid, meta)
	}
}

// writeMetaFile writes or updates the meta file for a device.
func (p *DevicePool) writeMetaFile(udid string, meta deviceMeta) {
	data, err := json.Marshal(meta)
	if err != nil {
		slog.Debug("Failed to marshal meta", "udid", udid, "err", err)
		return
	}
	metaPath := p.metaPath(udid)
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o755); err != nil {
		slog.Debug("Failed to create meta dir", "err", err)
		return
	}
	if err := os.WriteFile(metaPath, data, 0o600); err != nil {
		slog.Debug("Failed to write meta file", "path", metaPath, "err", err)
	}
}

// readMetaFile reads the meta file for a device.
func (p *DevicePool) readMetaFile(udid string) (deviceMeta, error) {
	data, err := os.ReadFile(p.metaPath(udid))
	if err != nil {
		return deviceMeta{}, err
	}
	var meta deviceMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return deviceMeta{}, err
	}
	return meta, nil
}

// deviceTypeBaseNameFromID extracts a human-readable name from a device type identifier.
// e.g. "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro" → "iPhone 16 Pro"
func deviceTypeBaseNameFromID(identifier string) string {
	return strings.ReplaceAll(identifier[strings.LastIndex(identifier, ".")+1:], "-", " ")
}
