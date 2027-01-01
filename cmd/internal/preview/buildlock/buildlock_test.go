package buildlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

var (
	exclusive = (*BuildLock).Lock
	shared    = (*BuildLock).RLock
)

// lockFiles counts how often this process has the lock file in dir open.
func lockFiles(t *testing.T, dir string) int {
	t.Helper()
	path, err := filepath.Glob(filepath.Join(dir, ".*"))
	if err != nil || len(path) != 1 {
		t.Fatalf("files in the build directory = %v, %v, want only the lock", path, err)
	}
	var want syscall.Stat_t
	if err := syscall.Stat(path[0], &want); err != nil {
		t.Fatal(err)
	}
	open := 0
	for fd := range 1024 {
		var got syscall.Stat_t
		if syscall.Fstat(fd, &got) == nil && got.Ino == want.Ino && got.Dev == want.Dev {
			open++
		}
	}
	return open
}

func TestBuildLock_WaitsForConflictingHolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		first, second func(*BuildLock, context.Context) error
	}{
		{"build during a build", exclusive, exclusive},
		{"read during a build", exclusive, shared},
		{"build during a read", shared, exclusive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				holder, waiter := New(dir), New(dir)
				if err := tt.first(holder, t.Context()); err != nil {
					t.Fatal(err)
				}
				acquired := make(chan error, 1)
				go func() { acquired <- tt.second(waiter, t.Context()) }()

				select {
				case err := <-acquired:
					t.Fatalf("got the lock (err = %v) while it was taken", err)
				case <-time.After(10 * time.Minute): // a build can take long
				}
				holder.Unlock()
				select {
				case err := <-acquired:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("did not get the lock after it was released")
				}
				waiter.Unlock()
			})
		})
	}
}

func TestBuildLock_ReadersShare(t *testing.T) {
	t.Parallel()
	// In a build directory that does not exist yet.
	dir := filepath.Join(t.TempDir(), "preview", "build")
	a, b := New(dir), New(dir)
	canceled, cancel := context.WithCancel(t.Context())
	cancel() // so that neither can wait
	for _, lock := range []*BuildLock{a, b} {
		if err := lock.RLock(canceled); err != nil {
			t.Fatal(err)
		}
	}

	a.RUnlock()
	writer := New(dir)
	if err := writer.Lock(canceled); err == nil {
		t.Error("a build got the lock although one reader is left")
	}
	b.RUnlock()
	if err := writer.Lock(canceled); err != nil {
		t.Errorf("a build did not get the lock without readers: %v", err)
	}
	writer.Unlock()
	writer.Unlock() // harmless
	if got := lockFiles(t, dir); got != 0 {
		t.Errorf("the lock file is open %d times after everything is unlocked", got)
	}
}

// A failed attempt must leave nothing behind: watch and serve run for days.
func TestBuildLock_GivesUpWhenCanceled(t *testing.T) {
	t.Parallel()
	for name, lock := range map[string]func(*BuildLock, context.Context) error{"exclusive": exclusive, "shared": shared} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				holder, waiter := New(dir), New(dir)
				if err := holder.Lock(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				start := time.Now()
				if err := lock(waiter, ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error = %v, want that of the context", err)
				}
				if waited := time.Since(start); waited != 300*time.Millisecond {
					t.Errorf("gave up after %v, want 300ms", waited)
				}
				if got := lockFiles(t, dir); got != 1 {
					t.Errorf("the lock file is open %d times, want only by its holder", got)
				}

				waiter.Unlock() // harmless, and does not release the lock of the holder
				if err := lock(waiter, ctx); err == nil {
					t.Error("got the lock while it was taken")
				}
				holder.Unlock()
				if err := lock(waiter, t.Context()); err != nil {
					t.Errorf("another attempt failed: %v", err)
				}
				waiter.Unlock()
			})
		})
	}
}

func TestBuildLock_UnusableDirectory(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(file, "build"), readOnly} {
		if err := New(dir).Lock(t.Context()); err == nil {
			t.Errorf("Lock() in %s succeeded, want an error", dir)
		}
	}
}
