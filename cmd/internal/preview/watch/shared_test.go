package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fakeDirLister struct {
	dirs []string
	err  error
}

func (l fakeDirLister) SwiftDirs(context.Context, string) ([]string, error) { return l.dirs, l.err }

func startWatcher(t *testing.T, root string, dl DirLister) *SharedWatcher {
	t.Helper()
	sw, err := NewSharedWatcher(t.Context(), root, dl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sw.Close)
	return sw
}

func listen(sw *SharedWatcher, streamID string) <-chan string {
	ch := make(chan string, 100)
	sw.AddListener(streamID, ch)
	return ch
}

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("struct Hoge {}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// nextChange returns the next reported path that differs from ignored: the system may report
// one write as several changes.
func nextChange(t *testing.T, ch <-chan string, ignored string) string {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case path := <-ch:
			if path != ignored {
				return path
			}
		case <-timeout:
			t.Fatal("no change was reported")
		}
	}
}

func TestSharedWatcher_ReportsChangesToEveryListener(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hoge, fuga := filepath.Join(dir, "Hoge.swift"), filepath.Join(dir, "Fuga.swift")
	write(t, hoge)
	sw := startWatcher(t, dir, fakeDirLister{dirs: []string{dir}})
	a, b := listen(sw, "a"), listen(sw, "b")
	sw.AddListener("full", make(chan string)) // must not hold up the others

	write(t, hoge)
	for name, ch := range map[string]<-chan string{"a": a, "b": b} {
		if got := nextChange(t, ch, ""); got != hoge {
			t.Errorf("listener %s: changed file = %s, want %s", name, got, hoge)
		}
	}

	sw.RemoveListener("b")
	write(t, fuga)
	write(t, filepath.Join(dir, "Piyo.swift"))
	nextChange(t, a, hoge)
	nextChange(t, a, fuga) // by now, the change of fuga would have reached b
	for len(b) > 0 {
		if got := <-b; got != hoge {
			t.Errorf("removed listener was told about %s", got)
		}
	}
}

// Changes are reported in order, so the first one shows that those before it were ignored.
func TestSharedWatcher_ReportsOnlyNewCode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	removed, touched := filepath.Join(dir, "Removed.swift"), filepath.Join(dir, "Touched.swift")
	write(t, removed)
	write(t, touched)
	sw := startWatcher(t, dir, fakeDirLister{dirs: []string{dir}})
	ch := listen(sw, "a")

	write(t, filepath.Join(dir, "README.md"))
	if err := os.Chmod(touched, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(dir, "Added.swift")
	write(t, added)

	if got := nextChange(t, ch, ""); got != added {
		t.Errorf("first reported change = %s, want %s", got, added)
	}
}

func TestSharedWatcher_FindsDirectoriesWithoutGit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "Sources", "Hoge.swift")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, path)
	ch := listen(startWatcher(t, root, fakeDirLister{err: errors.New("not a git repository")}), "a")

	write(t, path)
	if got := nextChange(t, ch, ""); got != path {
		t.Errorf("changed file = %s, want %s", got, path)
	}
}

// A directory can be gone although git still lists it. The others have to be watched anyway.
func TestSharedWatcher_SkipsMissingDirectories(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ch := listen(startWatcher(t, dir, fakeDirLister{dirs: []string{filepath.Join(dir, "gone"), dir}}), "a")

	path := filepath.Join(dir, "Hoge.swift")
	write(t, path)
	if got := nextChange(t, ch, ""); got != path {
		t.Errorf("changed file = %s, want %s", got, path)
	}
}

func TestSharedWatcher_MissingRoot(t *testing.T) {
	t.Parallel()
	sw, err := NewSharedWatcher(t.Context(), filepath.Join(t.TempDir(), "gone"), fakeDirLister{err: errors.New("not a git repository")})
	if err == nil {
		sw.Close()
		t.Error("watching a directory that does not exist must fail")
	}
}

// BUG: the directories are listed once, at the start. Edits of a file in a directory that is added
// later go unnoticed until something else updates the preview. Right would be that Fuga.swift is
// reported first. Turn this test around when that is fixed.
func TestKnownBug_NewDirectoriesAreNotWatched(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ch := listen(startWatcher(t, dir, fakeDirLister{dirs: []string{dir}}), "a")

	added := filepath.Join(dir, "Added")
	if err := os.Mkdir(added, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(added, "Fuga.swift"))
	hoge := filepath.Join(dir, "Hoge.swift")
	write(t, hoge)

	if got := nextChange(t, ch, ""); got != hoge {
		t.Errorf("first reported change = %s, want %s as long as new directories are not watched", got, hoge)
	}
}
