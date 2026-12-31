package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// The helper cache holds one directory per version (see
// buildSwiftAnalysisProduct for the key), shared by every axe process of the
// user. Two things keep a version from being removed:
//
//   - A process that uses a version holds a shared flock on its directory until
//     it exits, and a directory is removed only under an exclusive flock. So a
//     version cannot disappear between being picked and being executed, nor
//     during a long preview session.
//   - The directory's modification time records when the version was last
//     picked, so versions that are idle now but were used recently (another
//     worktree, for example) are kept too.
//
// axe binaries older than this scheme ignore both and still remove every other
// version when they build.

const (
	// swiftCacheMaxIdle is how long an unused version is kept. It only bounds
	// the size of the cache; the locks are what make removal safe.
	swiftCacheMaxIdle = 7 * 24 * time.Hour

	// swiftCacheLockTimeout bounds the wait for another process to finish
	// removing a version, which normally takes milliseconds.
	swiftCacheLockTimeout = 30 * time.Second

	// swiftReleasesDirName holds downloaded release binaries. It sits next to
	// the version directories but is not one, so trimming must skip it.
	swiftReleasesDirName = "releases"
)

// swiftCacheLeases keeps the locked directories referenced for the life of the
// process: a garbage-collected os.File is closed, which would drop its lock.
var swiftCacheLeases struct {
	sync.Mutex
	dirs []*os.File
}

func retainSwiftCacheLease(dir *os.File) {
	swiftCacheLeases.Lock()
	defer swiftCacheLeases.Unlock()
	swiftCacheLeases.dirs = append(swiftCacheLeases.dirs, dir)
}

// leaseSwiftCacheVersion creates dir if needed, locks it against removal and
// records the use. The lock is held until the returned file is closed.
func leaseSwiftCacheVersion(dir string) (*os.File, error) {
	deadline := time.Now().Add(swiftCacheLockTimeout)
	for {
		f, err := tryLeaseSwiftCacheVersion(dir)
		if err != nil {
			return nil, fmt.Errorf("locking cache dir %s: %w", dir, err)
		}
		if f != nil {
			now := time.Now()
			if err := os.Chtimes(dir, now, now); err != nil {
				slog.Warn("Failed to record swift-analysis cache use", "path", dir, "err", err)
			}
			return f, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for the removal of cache dir %s", dir)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// tryLeaseSwiftCacheVersion returns nil without an error when dir is being
// removed by another process and the caller should try again.
func tryLeaseSwiftCacheVersion(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	leased := false
	defer func() {
		if !leased {
			_ = f.Close()
		}
	}()

	leased, err = lockCurrentDir(f, dir, syscall.LOCK_SH)
	if err != nil || !leased {
		return nil, err
	}
	return f, nil
}

// lockCurrentDir locks f, an open handle on dir, without blocking. It reports
// false when another holder conflicts, or when dir was removed or replaced
// since f was opened: the lock is then on an orphan and says nothing about the
// directory now at that path.
func lockCurrentDir(f *os.File, dir string, mode int) (bool, error) {
	locked, err := tryFlock(f, mode)
	if err != nil || !locked {
		return false, err
	}
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(held, current), nil
}

// tryFlock takes a flock without blocking. It reports false when another
// holder conflicts.
func tryFlock(f *os.File, mode int) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case !errors.Is(err, syscall.EINTR):
			return false, fmt.Errorf("flock: %w", err)
		}
	}
}

// trimSwiftCache removes the versions under root that no process uses and that
// were last picked more than maxIdle ago. Failures are only logged: a leftover
// version is harmless and the next build tries again.
func trimSwiftCache(root string, maxIdle time.Duration) {
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Warn("Failed to list swift-analysis cache", "path", root, "err", err)
		return
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == swiftReleasesDirName {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if err := removeIdleSwiftCacheVersion(dir, maxIdle); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("Failed to remove old swift-analysis cache", "path", dir, "err", err)
		}
	}
}

func removeIdleSwiftCacheVersion(dir string, maxIdle time.Duration) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // also releases the lock

	locked, err := lockCurrentDir(f, dir, syscall.LOCK_EX)
	if err != nil || !locked {
		return err
	}
	// Read the use time under the lock: a process may have picked this version
	// and exited just before.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if time.Since(info.ModTime()) <= maxIdle {
		return nil
	}
	slog.Debug("Removing old swift-analysis cache", "path", dir)
	return os.RemoveAll(dir)
}

// writeExecutableAtomic writes data to path through a temporary file and a
// rename, so that other processes see either no file or a complete one.
func writeExecutableAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o755)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
