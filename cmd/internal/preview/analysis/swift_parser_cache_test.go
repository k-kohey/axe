package analysis

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const fakeBinarySize = 32 << 20

// setupFakeSwift points the cache at a temporary HOME and puts a fake `swift`
// first in PATH, so the build path runs without a real toolchain. The versions
// of Swift and macOS are part of the cache key: changing FAKE_MACOS_VERSION
// stands in for an edit of the helper sources, FAKE_SWIFT_VERSION for one that
// also changes their dependencies.
// A build first runs the shell code in FAKE_SWIFT_DOES. See fakeSwiftBuilds for
// what it records.
// It returns the swift-analysis cache root.
func setupFakeSwift(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "$FAKE_SWIFT_VERSION"
  exit 0
fi
while [ $# -gt 0 ]; do
  case "$1" in
    -c) configuration=$2; shift ;;
    --product) product=$2; shift ;;
    --package-path) pkg=$2; shift ;;
  esac
  shift
done
echo "$configuration $pkg" >> "$FAKE_SWIFT_LOG"
eval "$FAKE_SWIFT_DOES"
mkdir -p "$pkg/.build/$configuration"
exec dd if=/dev/zero of="$pkg/.build/$configuration/$product" bs=1048576 count=32 2>/dev/null
`
	bin := t.TempDir()
	for name, content := range map[string]string{"swift": script, "sw_vers": "#!/bin/sh\necho \"$FAKE_MACOS_VERSION\"\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SWIFT_VERSION", "current")
	t.Setenv("FAKE_MACOS_VERSION", "current")
	t.Setenv("FAKE_SWIFT_DOES", "")
	t.Setenv("FAKE_SWIFT_LOG", filepath.Join(bin, "log"))
	return filepath.Join(home, "Library", "Caches", "axe", "swift-analysis")
}

// fakeSwiftBuilds returns "<configuration> <package path>" for each build so far.
func fakeSwiftBuilds(t *testing.T) []string {
	t.Helper()
	log, err := os.ReadFile(os.Getenv("FAKE_SWIFT_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(log)), "\n")
}

func setVersion(t *testing.T, version string) {
	t.Helper()
	old := Version
	t.Cleanup(func() { Version = old })
	Version = version
}

// addCachedVersion creates a cached version, last used at the given time, that
// no process holds.
func addCachedVersion(t *testing.T, root, name string, lastUsed time.Time) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "axe-parser")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, lastUsed, lastUsed); err != nil {
		t.Fatal(err)
	}
	return bin
}

func mustBuild(t *testing.T) string {
	t.Helper()
	bin, err := buildSwiftAnalysisProduct("axe-parser")
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if got := err == nil; got != want {
		t.Errorf("exists(%s) = %v, want %v", path, got, want)
	}
}

func TestBuildSwiftAnalysisProduct_TrimsOnlyStaleVersions(t *testing.T) {
	root := setupFakeSwift(t)
	longAgo := time.Now().Add(-365 * 24 * time.Hour)

	recent := addCachedVersion(t, root, "recent", time.Now().Add(-time.Hour))
	stale := addCachedVersion(t, root, "stale", longAgo)
	release := addCachedVersion(t, root, filepath.Join("releases", "v1.0.0"), longAgo)
	if err := os.Chtimes(filepath.Join(root, "releases"), longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	built := mustBuild(t)

	assertExists(t, built, true)
	assertExists(t, recent, true)
	assertExists(t, filepath.Dir(stale), false)
	assertExists(t, release, true)
}

// A long preview session keeps using the path it resolved at startup, so the
// version must survive however long ago that was.
func TestBuildSwiftAnalysisProduct_KeepsStaleVersionInUse(t *testing.T) {
	setupFakeSwift(t)
	inUse := mustBuild(t)
	longAgo := time.Now().Add(-365 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Dir(inUse), longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FAKE_SWIFT_VERSION", "other")
	other := mustBuild(t)

	if other == inUse {
		t.Fatal("expected a different cache version")
	}
	assertExists(t, inUse, true)
}

func TestBuildSwiftAnalysisProduct_CacheHitRecordsUse(t *testing.T) {
	setupFakeSwift(t)
	dir := filepath.Dir(mustBuild(t))
	longAgo := time.Now().Add(-365 * 24 * time.Hour)
	if err := os.Chtimes(dir, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	mustBuild(t)

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if age := time.Since(info.ModTime()); age > time.Hour {
		t.Errorf("use time was not refreshed: age = %s", age)
	}
}

func TestBuildSwiftAnalysisProduct_ConcurrentBuildsNeverExposePartialBinary(t *testing.T) {
	root := setupFakeSwift(t)
	setVersion(t, "v1.0.0") // Development builds wait for each other.

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := buildSwiftAnalysisProduct("axe-parser"); err != nil {
				t.Errorf("build: %v", err)
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	// Any binary visible at the final path must already be complete.
	pattern := filepath.Join(root, "*", "axe-parser")
	for running := true; running; {
		select {
		case <-done:
			running = false // check once more after the last build
		case <-time.After(100 * time.Microsecond):
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if !running && len(matches) != 1 {
			t.Fatalf("cached binaries = %v, want exactly one", matches)
		}
		for _, m := range matches {
			info, err := os.Stat(m)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() != fakeBinarySize || info.Mode()&0o111 == 0 {
				<-done
				t.Fatalf("incomplete binary visible: size = %d, mode = %v", info.Size(), info.Mode())
			}
		}
	}
}

// An axe version that ignores the locks can remove the directory while the
// build runs. The build must still succeed, and the recreated directory must be
// protected like any other version in use.
func TestBuildSwiftAnalysisProduct_SurvivesRemovalDuringBuild(t *testing.T) {
	root := setupFakeSwift(t)
	setVersion(t, "v1.0.0") // The others also lose the folder in which swift builds.
	t.Setenv("FAKE_SWIFT_DOES", "rm -rf '"+root+"'")

	built := mustBuild(t)

	assertExists(t, built, true)
	trimSwiftCache(root, -time.Hour)
	assertExists(t, built, true)
}

// A lock taken on a directory that was removed or replaced after it was opened
// must not count, for a user of the version or for a remover.
func TestLockCurrentDir_RejectsRemovedDirectory(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]int{"shared": syscall.LOCK_SH, "exclusive": syscall.LOCK_EX} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "version")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()

			check := func(state string, want bool) {
				t.Helper()
				got, err := lockCurrentDir(f, dir, mode)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("%s: locked = %v, want %v", state, got, want)
				}
			}
			check("current", true)
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			check("removed", false)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			check("replaced", false)
		})
	}
}

// Picking a version that is being removed waits, then locks a new directory.
//
// Not parallel: a process that another test starts just then inherits the lease for a moment, so
// closing it here would not release the lock at once.
func TestLeaseSwiftCacheVersion_WaitsForRemoval(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Dir(addCachedVersion(t, root, "version", time.Now()))

	remover, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remover.Close() }()
	if locked, err := tryFlock(remover, syscall.LOCK_EX); err != nil || !locked {
		t.Fatalf("exclusive lock: locked = %v, err = %v", locked, err)
	}

	type result struct {
		lease *os.File
		err   error
	}
	got := make(chan result, 1)
	go func() {
		lease, err := leaseSwiftCacheVersion(dir)
		got <- result{lease, err}
	}()

	select {
	case r := <-got:
		t.Fatalf("lease returned during the removal: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_ = remover.Close()

	r := <-got
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer func() { _ = r.lease.Close() }()

	// Even with no idle time allowed, a leased version is not removed.
	trimSwiftCache(root, -time.Hour)
	assertExists(t, dir, true)

	_ = r.lease.Close()
	trimSwiftCache(root, -time.Hour)
	assertExists(t, dir, false)
}
