package analysis

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// buildAfterEdit builds sources that are not in the cache of results.
func buildAfterEdit(t *testing.T, edit string) error {
	t.Helper()
	t.Setenv("FAKE_MACOS_VERSION", edit)
	_, err := buildSwiftAnalysisProduct("axe-parser")
	return err
}

// What swift compiled is only good for the same path, and only for files that did not change.
func TestSharedSwiftBuildDir_BuildAfterEdit(t *testing.T) {
	root := setupFakeSwift(t)
	mustBuild(t)
	first := fakeSwiftBuilds(t)
	pkg, ok := strings.CutPrefix(first[0], "debug ")
	if !ok {
		t.Fatalf("builds = %q, want a debug build", first)
	}

	// The folder is as a worktree with other sources leaves it.
	sources := filepath.Join(pkg, "Sources", "AxeParserCore")
	removed, edited, same := filepath.Join(sources, "Old.swift"), filepath.Join(sources, "Models.swift"), filepath.Join(sources, "SwiftAnalyzer.swift")
	want, err := os.ReadFile(edited)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{removed, edited} {
		if err := os.WriteFile(path, []byte("// other"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	longAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(same, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	// The tests of other packages have a home directory with a symlink to the cache.
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "Library", "Caches", "axe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(home, "Library", "Caches", "axe", "swift-analysis")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if err := buildAfterEdit(t, "edit"); err != nil {
		t.Fatal(err)
	}

	if builds := fakeSwiftBuilds(t); len(builds) != 2 || builds[1] != builds[0] {
		t.Errorf("builds = %q, want two of the same folder", builds)
	}
	assertExists(t, removed, false)
	if got, err := os.ReadFile(edited); err != nil || string(got) != string(want) {
		t.Errorf("changed source = %q, %v, want the embedded one", got, err)
	}
	if info, err := os.Stat(same); err != nil || !info.ModTime().Equal(longAgo) {
		t.Errorf("unchanged source was written again: %v, %v", info, err)
	}

	t.Setenv("FAKE_SWIFT_VERSION", "other")
	mustBuild(t)
	if builds := fakeSwiftBuilds(t); builds[2] == builds[0] {
		t.Error("two versions of Swift share a folder")
	}
}

func TestSharedSwiftBuildDir_OneBuildAtATime(t *testing.T) {
	setupFakeSwift(t)
	overlap := filepath.Join(t.TempDir(), "overlap")
	t.Setenv("FAKE_SWIFT_DOES", `mkdir "$pkg/busy" || touch '`+overlap+`'; sleep 0.2; rmdir "$pkg/busy"`)

	var wg sync.WaitGroup
	for range 3 {
		for _, product := range []string{"axe-parser", "axe-index-reader"} {
			wg.Go(func() {
				if _, err := buildSwiftAnalysisProduct(product); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()

	assertExists(t, overlap, false)
	if builds := fakeSwiftBuilds(t); len(builds) != 2 {
		t.Errorf("%d builds, want one for each product", len(builds))
	}
}

func TestSharedSwiftBuildDir_FailedBuild(t *testing.T) {
	setupFakeSwift(t)
	mustBuild(t)
	_, pkg, _ := strings.Cut(fakeSwiftBuilds(t)[0], " ")
	compiled := filepath.Join(pkg, ".build", "compiled")
	if err := os.WriteFile(compiled, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// An error in the sources is no reason to compile swift-syntax again.
	t.Setenv("FAKE_SWIFT_DOES", "exit 1")
	for _, edit := range []string{"error", "other error"} {
		if err := buildAfterEdit(t, edit); err == nil {
			t.Fatal("a failed build returns no error")
		}
	}
	assertExists(t, compiled, true)

	t.Setenv("FAKE_SWIFT_DOES", `touch "$pkg/.build/broken"; kill -9 $$`)
	if err := buildAfterEdit(t, "interrupted"); err == nil {
		t.Fatal("an interrupted build returns no error")
	}
	t.Setenv("FAKE_SWIFT_DOES", `[ ! -e "$pkg/.build/broken" ] || exit 1`)
	if err := buildAfterEdit(t, "after interruption"); err != nil {
		t.Errorf("an interrupted build breaks the next one: %v", err)
	}
}

// When axe is killed, its own locks are gone, but swift still builds in the folder.
func TestSharedSwiftBuildDir_LockedUntilSwiftEnds(t *testing.T) {
	const isKilled = "AXE_TEST_IS_KILLED"
	if os.Getenv(isKilled) != "" {
		_, err := buildSwiftAnalysisProduct("axe-parser")
		t.Fatalf("the build ended: %v", err)
	}

	root := setupFakeSwift(t)
	signals := t.TempDir()
	started, building := filepath.Join(signals, "started"), filepath.Join(signals, "building")
	if err := os.WriteFile(building, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The end of the test removes the file too, so the fake never outlives a test that fails.
	t.Setenv("FAKE_SWIFT_DOES", "touch '"+started+"'; while [ -e '"+building+"' ]; do sleep 0.01; done")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	axe := exec.Command(self, "-test.run=^TestSharedSwiftBuildDir_LockedUntilSwiftEnds$")
	axe.Env = append(os.Environ(), isKilled+"=1")
	if err := axe.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Error("swift does not start")
			break
		}
	}
	_ = axe.Process.Kill()
	_ = axe.Wait()

	dirs, err := filepath.Glob(filepath.Join(root, "build-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("build folders = %q, %v, want one", dirs, err)
	}
	if lock, err := tryLockSwiftCacheDir(dirs[0], syscall.LOCK_EX); lock != nil || err != nil {
		t.Fatalf("lock during the build = %v, %v, want none", lock, err)
	}
	trimSwiftCache(root, -time.Hour)
	assertExists(t, dirs[0], true)

	if err := os.Remove(building); err != nil {
		t.Fatal(err)
	}
	mustBuild(t)
	trimSwiftCache(root, -time.Hour)
	assertExists(t, dirs[0], false)
}

func TestReleasedVersionBuildsOnce(t *testing.T) {
	root := setupFakeSwift(t)
	dev := mustBuild(t)
	setVersion(t, "v1.0.0")
	if released := mustBuild(t); released == dev {
		t.Error("a released version uses the debug build")
	}

	builds := fakeSwiftBuilds(t)
	pkg, ok := strings.CutPrefix(builds[1], "release ")
	if !ok {
		t.Errorf("builds = %q, want that the second is a release build", builds)
	}
	assertExists(t, pkg, false)
	if kept, _ := filepath.Glob(filepath.Join(root, "build-*")); len(kept) != 1 {
		t.Errorf("build folders = %q, want only the one for development", kept)
	}
}
