package platform

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDeviceLocks(t *testing.T) {
	t.Parallel()
	setPath := t.TempDir()
	first, second := NewDeviceLocks(setPath), NewDeviceLocks(setPath)
	wantLocked(t, setPath, map[string]bool{"A": false})

	if err := first.Lock("A"); err != nil {
		t.Fatal(err)
	}
	wantLocked(t, setPath, map[string]bool{"A": true, "B": false})
	if err := second.Lock("A"); err == nil {
		t.Error("two processes hold the lock")
	}
	second.Unlock("A") // which it does not hold
	wantLocked(t, setPath, map[string]bool{"A": true})

	first.Unlock("A")
	wantLocked(t, setPath, map[string]bool{"A": false})
	if err := second.Lock("A"); err != nil {
		t.Errorf("the lock cannot be taken after Unlock: %v", err)
	}
}

func TestDeviceLocks_IsHeld_InDoubt(t *testing.T) {
	t.Parallel()
	setPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(setPath, "A.lock"), nil, 0o000); err != nil {
		t.Fatal(err)
	}
	wantLocked(t, setPath, map[string]bool{"A": true})
}

func TestDeviceLocks_Unlock_NoDoubleLockAcrossUnlock(t *testing.T) {
	t.Parallel()
	// A contender opens the lock file while it is held and waits. After
	// Unlock, the contender locks that file; a new Lock for the same UDID
	// must then see it as held rather than lock a recreated file.
	setPath := t.TempDir()
	locks := NewDeviceLocks(setPath)
	if err := locks.Lock("RACE-1"); err != nil {
		t.Fatal(err)
	}
	contender, err := os.OpenFile(filepath.Join(setPath, "RACE-1.lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = contender.Close() }()

	locks.Unlock("RACE-1")

	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := NewDeviceLocks(setPath).Lock("RACE-1"); err == nil {
		t.Error("two processes hold the lock")
	}
}

func TestDeviceLocks_XcodeDeviceSet_OnlyInThisProcess(t *testing.T) {
	// A lock file would land in the working directory.
	t.Chdir(t.TempDir())
	locks := NewDeviceLocks("")

	if err := locks.Lock("XCODE-1"); err != nil {
		t.Error(err)
	}
	if err := locks.Lock("XCODE-1"); err == nil {
		t.Error("two sessions hold the lock")
	}
	if err := NewDeviceLocks("").Lock("XCODE-1"); err != nil {
		t.Errorf("another process cannot use the device: %v", err)
	}
	if !locks.IsHeld("XCODE-1") {
		t.Error("the device counts as an orphan")
	}
	locks.Unlock("XCODE-1")
	if err := locks.Lock("XCODE-1"); err != nil {
		t.Errorf("after Unlock: %v", err)
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Errorf("created %v, %v", files, err)
	}
}
