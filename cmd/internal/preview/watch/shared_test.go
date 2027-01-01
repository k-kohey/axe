package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeDirLister struct {
	dirs    []string
	ignored string // name of the directories that git ignores
	delay   time.Duration
	err     error
}

func (l fakeDirLister) SwiftDirs(context.Context, string) ([]string, error) { return l.dirs, l.err }

func (l fakeDirLister) IgnoredDirs(_ context.Context, _ string, dirs []string) (ignored []string, err error) {
	time.Sleep(l.delay)
	for _, dir := range dirs {
		if filepath.Base(dir) == l.ignored {
			ignored = append(ignored, dir)
		}
	}
	return ignored, l.err
}

func startWatcher(t *testing.T, root string, dl DirLister) *SharedWatcher {
	t.Helper()
	sw, err := NewSharedWatcher(t.Context(), root, dl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sw.Close)
	return sw
}

func listen(sw *SharedWatcher, streamID string) <-chan Change {
	ch := make(chan Change, 100)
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
func nextChange(t *testing.T, ch <-chan Change, ignored string) string {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case change := <-ch:
			if change.Path != ignored {
				return change.Path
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
	sw.AddListener("full", make(chan Change)) // must not hold up the others

	write(t, hoge)
	for name, ch := range map[string]<-chan Change{"a": a, "b": b} {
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
		if got := <-b; got.Path != hoge {
			t.Errorf("removed listener was told about %s", got.Path)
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

// tree creates directories and files below dir. Names of directories end with a slash.
func tree(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, path)
		}
	}
}

func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// expectChange waits until the file at path is reported.
func expectChange(t *testing.T, ch <-chan Change, path string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case got := <-ch:
			if got.Path == path {
				return
			}
		case <-timeout:
			t.Fatalf("no change of %s was reported", path)
		}
	}
}

func TestSharedWatcher_WatchesNewDirectories(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		create func(t *testing.T, root, outside string)
		want   string // below root, reported without another edit
	}{
		{"file", func(t *testing.T, root, _ string) { tree(t, root, "Added/Fuga.swift") }, "Added/Fuga.swift"},
		{"nested", func(t *testing.T, root, _ string) { tree(t, root, "Added/Views/Cells/Fuga.swift") }, "Added/Views/Cells/Fuga.swift"},
		{"between directories with code", func(t *testing.T, root, _ string) { tree(t, root, "Packages/Added/Fuga.swift") }, "Packages/Added/Fuga.swift"},
		{"named like a file", func(t *testing.T, root, _ string) { tree(t, root, "SQLite.swift/Fuga.swift") }, "SQLite.swift/Fuga.swift"},
		{"moved from elsewhere", func(t *testing.T, root, outside string) {
			tree(t, outside, "Added/Views/Fuga.swift")
			move(t, filepath.Join(outside, "Added"), filepath.Join(root, "Added"))
		}, "Added/Views/Fuga.swift"},
		{"renamed", func(t *testing.T, root, _ string) {
			move(t, filepath.Join(root, "Packages"), filepath.Join(root, "Modules"))
		}, "Modules/HogeUI/Sources/Piyo.swift"},
		// What fsnotify remembers of the old directory must not hide the new one.
		{"replaced", func(t *testing.T, root, outside string) {
			move(t, filepath.Join(root, "Packages"), filepath.Join(outside, "Packages"))
			tree(t, root, "Packages/HogeUI/Sources/Piyo.swift")
		}, "Packages/HogeUI/Sources/Piyo.swift"},
		{"replaced twice", func(t *testing.T, root, outside string) {
			for _, name := range []string{"First", "Second"} {
				move(t, filepath.Join(root, "Packages"), filepath.Join(outside, name))
				tree(t, root, "Packages/HogeUI/Sources/Piyo.swift")
				time.Sleep(50 * time.Millisecond) // usually enough to watch the new directory
			}
		}, "Packages/HogeUI/Sources/Piyo.swift"},
		{"replaced within its parent", func(t *testing.T, root, outside string) {
			sources := filepath.Join(root, "Packages/HogeUI/Sources")
			move(t, sources, filepath.Join(outside, "Sources"))
			time.Sleep(50 * time.Millisecond) // usually enough to notice that it is gone
			tree(t, sources, "Piyo.swift")
		}, "Packages/HogeUI/Sources/Piyo.swift"},
	} {
		for lister, git := range map[string]func(dirs ...string) fakeDirLister{
			"git": func(dirs ...string) fakeDirLister { return fakeDirLister{dirs: dirs} },
			"walk": func(...string) fakeDirLister {
				return fakeDirLister{err: errors.New("not a git repository")}
			},
		} {
			t.Run(tt.name+"/"+lister, func(t *testing.T) {
				t.Parallel()
				root, outside := t.TempDir(), t.TempDir()
				tree(t, root, "App/Hoge.swift", "Packages/HogeUI/Sources/Piyo.swift")
				dl := git(filepath.Join(root, "App"), filepath.Join(root, "Packages/HogeUI/Sources"))
				ch := listen(startWatcher(t, root, dl), "a")

				tt.create(t, root, outside)
				want := filepath.Join(root, tt.want)
				expectChange(t, ch, want)

				// Once more, now that the directory is watched: by writing to the file, and by
				// adding another one and a subdirectory.
				other := filepath.Join(filepath.Dir(want), "Other.swift")
				write(t, other)
				expectChange(t, ch, other)
				write(t, want)
				expectChange(t, ch, want)
				below := filepath.Join(filepath.Dir(want), "Below", "Below.swift")
				tree(t, filepath.Dir(want), "Below/Below.swift")
				expectChange(t, ch, below)
			})
		}
	}
}

// Nobody can tell when the watcher has noticed a new directory. So files that are saved shortly
// after it was created have to be reported in any case.
func TestSharedWatcher_MissesNoFileInNewDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ch := listen(startWatcher(t, root, fakeDirLister{dirs: []string{root}}), "a")
	for i := range 200 {
		dir := filepath.Join(root, fmt.Sprint("Added", i), "Views")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i) * 10 * time.Microsecond)
		path := filepath.Join(dir, "Fuga.swift")
		write(t, path)
		expectChange(t, ch, path)
	}
}

// Changes are not reported in the order of their directories, but the events of a directory are in
// order. So each directory that must not be watched is created before one that must be.
func TestSharedWatcher_IgnoresNewDirectoriesWithoutSources(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		lister fakeDirLister
		hidden []string
	}{
		"git":  {fakeDirLister{ignored: "Generated"}, []string{"Generated", ".git", "build"}},
		"walk": {fakeDirLister{err: errors.New("not a git repository")}, []string{".build", "build", "DerivedData"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			tt.lister.dirs = []string{root}
			sw := startWatcher(t, root, tt.lister)
			ch := listen(sw, "a")

			for _, hidden := range tt.hidden {
				tree(t, root, hidden+"/Hidden.swift", "Added/"+hidden+"/Views/Hidden.swift")
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			last := filepath.Join(root, "Last", "Fuga.swift")
			tree(t, root, "Last/Fuga.swift")
			for got := ""; got != last; {
				if got = nextChange(t, ch, got); got != last {
					t.Errorf("%s was reported", got)
				}
			}
			want := []string{root, filepath.Join(root, "Added"), filepath.Join(root, "Last")}
			if got := watchedBy(sw); !slices.Equal(got, want) {
				t.Errorf("watched directories = %q, want %q", got, want)
			}
		})
	}
}

func watchedBy(sw *SharedWatcher) (dirs []string) {
	for _, watcher := range sw.all {
		dirs = append(dirs, watcher.WatchList()...)
	}
	slices.Sort(dirs)
	return dirs
}

// A branch can bring in many directories, and git takes a while to start.
func TestSharedWatcher_AsksGitOnceForManyNewDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ch := listen(startWatcher(t, root, fakeDirLister{dirs: []string{root}, delay: 100 * time.Millisecond}), "a")
	for i := range 200 {
		tree(t, root, fmt.Sprint("Added", i, "/"))
	}
	tree(t, root, "Last/Fuga.swift")
	expectChange(t, ch, filepath.Join(root, "Last/Fuga.swift")) // within less time than 200 delays
}

// Watching a directory takes a file descriptor for each file in it.
func TestSharedWatcher_LimitsFilesInNewDirectories(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	sw := startWatcher(t, root, fakeDirLister{dirs: []string{root}})
	views, sources := listen(sw, "views"), listen(sw, "sources")
	for i := range maxOtherFiles {
		tree(t, outside, fmt.Sprint("Assets/", i, ".json"), fmt.Sprint("Sources/", i, ".json"))
	}
	tree(t, outside, "Assets/Views/Fuga.swift", "Sources/Piyo.swift")
	for _, name := range []string{"Assets", "Sources"} {
		move(t, filepath.Join(outside, name), filepath.Join(root, name))
	}
	for name, ch := range map[string]<-chan Change{"Assets/Views/Fuga.swift": views, "Sources/Piyo.swift": sources} {
		path := filepath.Join(root, name)
		expectChange(t, ch, path)
		write(t, path)
		expectChange(t, ch, path)
	}
	want := []string{root, filepath.Join(root, "Assets/Views"), filepath.Join(root, "Sources")}
	if got := watchedBy(sw); !slices.Equal(got, want) {
		t.Errorf("watched directories = %q, want %q", got, want)
	}
}

// Nothing tells axe about the directory itself when it has too many files to be watched.
func TestSharedWatcher_ReplacedDirectoryWithManyFiles(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	ch := listen(startWatcher(t, root, fakeDirLister{dirs: []string{root}}), "a")
	for i := range maxOtherFiles {
		tree(t, outside, fmt.Sprint("First/", i, ".json"), fmt.Sprint("Second/", i, ".json"))
	}
	tree(t, outside, "First/Views/Fuga.swift", "Second/Views/Fuga.swift")

	assets := filepath.Join(root, "Assets")
	fuga, other := filepath.Join(assets, "Views/Fuga.swift"), filepath.Join(assets, "Views/Other.swift")
	move(t, filepath.Join(outside, "First"), assets)
	expectChange(t, ch, fuga)
	move(t, assets, filepath.Join(outside, "Old"))
	move(t, filepath.Join(outside, "Second"), assets)
	expectChange(t, ch, fuga)
	write(t, other)
	expectChange(t, ch, other)
	write(t, fuga)
	expectChange(t, ch, fuga)
}

// Listeners compare the time with that of a build, which can start before they receive the change.
func TestSharedWatcher_TellsWhenItNoticedAChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ch := listen(startWatcher(t, root, fakeDirLister{dirs: []string{root}}), "a")
	start := time.Now()
	tree(t, root, "Hoge.swift", "Added/Fuga.swift")
	for range 2 {
		var change Change
		select {
		case change = <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("no change was reported")
		}
		if change.At.Before(start) || change.At.After(time.Now()) {
			t.Errorf("%s was noticed at %v, want after %v", change.Path, change.At, start)
		}
	}
}
