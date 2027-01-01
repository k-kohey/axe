package preview

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/remote"
)

// remotePreview returns what other axe commands find while the loop of f runs.
func remotePreview(t *testing.T, f *watchFixture) remote.Preview {
	t.Helper()
	f.waitUntilIdle() // the loop has started
	previews, err := remote.List(t.Context(), filepath.Dir(f.dirs.Remote))
	if err != nil {
		t.Fatal(err)
	}
	if len(previews) != 1 {
		t.Fatalf("found %v, want one preview", previews)
	}
	return previews[0]
}

func TestRemoteRelaunchKeepsTheThunk(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, live := f.watch(true)
	edit(f.hogePath, strings.Replace(hogeSource, `"a"`, `"b"`, 1), "reload")
	p := remotePreview(t, f)

	f.expect(func() {
		if err := p.Relaunch(t.Context()); err != nil {
			t.Errorf("Relaunch() = %v", err)
		}
	}, "launch")
	f.stop()
	if want := "thunk_1.dylib"; filepath.Base(live.ws.thunkDylib) != want {
		t.Errorf("thunk = %q, want %q, which has the edit", live.ws.thunkDylib, want)
	}
}

func TestRemoteRelaunchReportsWhatWentWrong(t *testing.T) {
	t.Parallel()
	t.Run("the preview is not shown", func(t *testing.T) {
		f := newWatchFixture(t)
		f.watch(true)
		p := remotePreview(t, f)
		f.setMountReply("PREVIEW_ERR:not available\n")
		if err := p.Relaunch(t.Context()); err == nil || !strings.Contains(err.Error(), "cannot show the preview") {
			t.Errorf("Relaunch() = %v, want that the preview is not shown", err)
		}
	})
	t.Run("the app does not start, not even at the second attempt", func(t *testing.T) {
		f := newWatchFixture(t)
		f.watch(true)
		p := remotePreview(t, f)
		f.app.launchErr = errors.New("no simulator")
		f.expect(func() {
			if err := p.Relaunch(t.Context()); err == nil || !strings.Contains(err.Error(), "no simulator") {
				t.Errorf("Relaunch() = %v, want the error of the launch", err)
			}
		}, "launch", "launch")
	})
}

func TestRemoteKnowsTheCurrentFile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.watch(true)
	if got := remotePreview(t, f); got.File != f.hogePath || got.Storage != f.dirs.Storage {
		t.Errorf("preview = %+v, want %s and %s", got, f.hogePath, f.dirs.Storage)
	}
	f.switchTo(f.fugaPath, "reload")
	if got := remotePreview(t, f); got.File != f.fugaPath {
		t.Errorf("file after switching = %s, want %s", got.File, f.fugaPath)
	}
}

func TestRemoteEndsWithThePreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.watch(true)
	f.waitUntilIdle()
	if err := os.WriteFile(f.dirs.Storage, nil, 0o600); err != nil { // the app would create it
		t.Fatal(err)
	}
	f.stop()
	for _, path := range []string{f.dirs.Remote, f.dirs.Storage} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is left behind: %v", filepath.Base(path), err)
		}
	}
}

func TestPreviewsWithTheSameDeviceOrProjectHaveTheirOwnSockets(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	for _, project := range []string{"/a/Hoge.xcodeproj", "/b/Hoge.xcodeproj"} {
		for _, device := range []string{"A", "B"} {
			dirs, err := newPreviewDirs(project, device)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{dirs.Remote, dirs.Storage} {
				if seen[path] {
					t.Errorf("%s is used twice", path)
				}
				seen[path] = true
				if len(path) >= len(dirs.Socket) {
					t.Errorf("%s is longer than %s, whose length is checked", path, dirs.Socket)
				}
			}
		}
	}
}
