package platform

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// idleTime is how long a simulator is left running for the next session. A running
// simulator takes a gigabyte of memory or more, so it must not stay for long.
const idleTime = 10 * time.Minute

// expiryPoll bounds how late an expirer notices that its device was taken, or that the
// Mac was asleep when the idle time ended.
const expiryPoll = time.Minute

// Reuse lets sessions, also those of different axe processes, hand on a running simulator
// instead of booting one each. A nil *Reuse makes every session start with a boot and end
// with a shutdown.
type Reuse struct {
	// StartExpirer starts a process that outlives this one and calls ExpireIdleDevice,
	// so that an idle device is shut down even if axe is never run again.
	StartExpirer func(udid string) error
}

// idleLeases records which devices of a set were left running on purpose, and until when,
// in <set>/<udid>.idle. It is what tells them from devices that a crashed process left
// behind. A session deletes the lease when it takes the device, so the lease of a session
// that crashes is gone too. Leases are changed only while holding the lock of the device.
type idleLeases struct {
	setPath string
}

const leaseSuffix = ".idle"

func (l idleLeases) path(udid string) string {
	return filepath.Join(l.setPath, udid+leaseSuffix)
}

func (l idleLeases) grant(udid string, until time.Time) error {
	if err := os.WriteFile(l.path(udid), []byte(until.Format(time.RFC3339Nano)), 0o600); err != nil {
		return fmt.Errorf("recording the idle simulator: %w", err)
	}
	return nil
}

func (l idleLeases) revoke(udid string) error {
	if err := os.Remove(l.path(udid)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("deleting the record of an idle simulator: %w", err)
	}
	return nil
}

// expiry returns the end of the lease, and false if there is none. An unreadable lease
// counts as one that has ended.
func (l idleLeases) expiry(udid string) (time.Time, bool) {
	data, err := os.ReadFile(l.path(udid))
	if err != nil {
		return time.Time{}, !os.IsNotExist(err)
	}
	until, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	if err != nil {
		slog.Debug("Unreadable idle lease", "udid", udid, "err", err)
		return time.Time{}, true
	}
	return until, true
}

func (l idleLeases) isValid(udid string) bool {
	until, ok := l.expiry(udid)
	return ok && time.Now().Before(until)
}

// isUnused reports whether a session could take the device, judging by a listing: it is
// shut down, or was left running, no matter whether its time is over by now.
func (l idleLeases) isUnused(d simDevice) bool {
	_, isIdle := l.expiry(d.UDID)
	return isIdle || d.State == stateShutdown
}

func (l idleLeases) udids() []string {
	entries, err := os.ReadDir(l.setPath)
	if err != nil {
		slog.Debug("Failed to list idle leases", "err", err)
	}
	var udids []string
	for _, entry := range entries {
		if udid, ok := strings.CutSuffix(entry.Name(), leaseSuffix); ok {
			udids = append(udids, udid)
		}
	}
	return udids
}

// ExpireIdleDevice waits until the idle time of the device is over and shuts it down,
// unless a session has taken it by then.
func ExpireIdleDevice(ctx context.Context, simctl SimctlRunner, deviceSetPath, udid string) error {
	leases := idleLeases{setPath: deviceSetPath}
	until, ok := leases.expiry(udid)
	if !ok {
		return nil
	}
	// The lease comes from a file, so this compares wall clocks and is right after sleep.
	for remaining := time.Until(until); remaining > 0; remaining = time.Until(until) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(remaining, expiryPoll)):
		}
		if current, ok := leases.expiry(udid); !ok || !current.Equal(until) {
			return nil // taken, or idle again with an expirer of its own
		}
	}
	return NewDevicePool(simctl, deviceSetPath, nil).stopUnused(ctx, udid, false)
}
