package preview

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-kohey/axe/internal/preview/build"
)

func TestDeploy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// firstResponse answers the hot reload; a relaunched app always answers OK.
		firstResponse string
		wantLaunches  int
		wantShown     bool
	}{
		{"shown", "OK\n", 0, true},
		{"loaded but not shown", "PREVIEW_ERR:not available\n", 0, false},
		{"not loaded", "ERR:symbol not found\n", 1, true},
		{"app crashed", "", 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A Unix socket path must be short, so t.TempDir() is not usable.
			dir, err := os.MkdirTemp("", "axe")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			dirs := previewDirs{Socket: filepath.Join(dir, "s.sock")}

			launches := 0
			reloads := make(chan string, 4)
			startFakeSocketCustom(t, dirs.Socket, func(conn net.Conn) {
				scanner := bufio.NewScanner(conn)
				if !scanner.Scan() {
					return
				}
				reloads <- scanner.Text()
				response := "OK\n"
				if len(reloads) == 1 {
					response = tt.firstResponse
				}
				_, _ = fmt.Fprint(conn, response)
			})

			app := &fakeAppRunner{onLaunch: func() { launches++ }}
			ws := newTestWatchState(nil)
			p := &livePreview{bs: &build.Settings{}, dirs: dirs, app: app, ws: ws}
			err = p.deploy(t.Context(), "/tmp/thunk_1.dylib", hotReloadedMessage)
			if err != nil {
				t.Errorf("deploy() = %v, want no error because the thunk is in the app", err)
			}
			if shown := !ws.previewFailed; shown != tt.wantShown {
				t.Errorf("shown = %v, want %v", shown, tt.wantShown)
			}
			if ws.thunkDylib != "/tmp/thunk_1.dylib" {
				t.Errorf("thunk = %q, want the one that is in the app", ws.thunkDylib)
			}
			if launches != tt.wantLaunches {
				t.Errorf("launches = %d, want %d", launches, tt.wantLaunches)
			}
			if got, want := len(reloads), 1+tt.wantLaunches; got != want {
				t.Errorf("mount requests = %d, want %d", got, want)
			}
		})
	}
}
