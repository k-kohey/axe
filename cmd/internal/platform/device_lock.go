package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// ErrDeviceUnavailable means that a simulator is in use or does not exist, so that only another one helps.
var ErrDeviceUnavailable = errors.New("simulator not available")

// DeviceLocks tracks which simulators in a device set are in use by a live
// process. A session holds an exclusive flock on <set>/<udid>.lock for as long
// as it uses the device. The OS releases the flock on process exit (including
// SIGKILL), so a Booted device whose lock is not held has no controlling
// process. It can be cleaned up as an orphan, unless it was left running on
// purpose (see idleLeases).
//
// An empty setPath denotes Xcode's own device set, which axe never cleans up. Locks there only keep the
// sessions of this process apart: the user may use these simulators in other ways at the same time.
type DeviceLocks struct {
	setPath string
	mu      sync.Mutex
	files   map[string]*os.File // UDID → held flock file handle, nil in Xcode's set
}

// NewDeviceLocks creates a DeviceLocks for the given device set path.
func NewDeviceLocks(setPath string) *DeviceLocks {
	return &DeviceLocks{setPath: setPath, files: make(map[string]*os.File)}
}

// isXcodeDeviceSet reports whether this is Xcode's own device set rather than
// the axe one (no --set path). axe never cleans up orphans there, so there is
// nothing to lock.
func (l *DeviceLocks) isXcodeDeviceSet() bool {
	return l.setPath == ""
}

func (l *DeviceLocks) path(udid string) string {
	return filepath.Join(l.setPath, udid+".lock")
}

// Lock creates and holds an exclusive flock for the device. It fails if
// this or another process already holds it.
func (l *DeviceLocks) Lock(udid string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.files[udid]; ok {
		return fmt.Errorf("%w: %s is in use by another preview of this process", ErrDeviceUnavailable, udid)
	}
	if l.isXcodeDeviceSet() {
		l.files[udid] = nil
		return nil
	}
	lockPath := l.path(udid)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("opening lock file %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return fmt.Errorf("%w: %s is in use by another axe process", ErrDeviceUnavailable, udid)
	}

	l.files[udid] = f
	return nil
}

// LockWithin is Lock, but gives the current holder some time to finish. axe processes hold
// the lock of an unused device for a moment while they shut it down.
func (l *DeviceLocks) LockWithin(ctx context.Context, udid string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := l.Lock(udid)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Unlock releases the flock taken by Lock. The lock file stays on disk: if it
// were unlinked, a process that already opened the old file could lock that
// inode while another locks a newly created file for the same UDID. The file
// is removed only when the device itself is deleted.
func (l *DeviceLocks) Unlock(udid string) {
	l.mu.Lock()
	f, ok := l.files[udid]
	if ok {
		delete(l.files, udid)
	}
	l.mu.Unlock()

	if ok && f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

// holds reports whether this process has taken the device's lock through l.
func (l *DeviceLocks) holds(udid string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.files[udid]
	return ok
}

// IsHeld reports whether some process currently holds the device's lock.
// It tries to acquire the lock in non-blocking mode; if that succeeds, the
// controlling process is gone.
func (l *DeviceLocks) IsHeld(udid string) bool {
	if l.isXcodeDeviceSet() {
		return true
	}
	f, err := os.OpenFile(l.path(udid), os.O_RDWR, 0o600)
	if err != nil {
		// A device that was never locked has no file. Any other error → treat as held (safe default).
		return !os.IsNotExist(err)
	}
	defer func() { _ = f.Close() }()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// remove deletes the lock file on disk (best-effort).
func (l *DeviceLocks) remove(udid string) {
	lockPath := l.path(udid)
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		slog.Debug("Failed to remove lock file", "path", lockPath, "err", err)
	}
}
