package remote_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/remote"
)

// socketDir returns a directory with a short path, which t.TempDir() does not have.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func listen(t *testing.T, dir, name string, p remote.Preview) *remote.Server {
	t.Helper()
	s, err := remote.Listen(remote.SocketPath(dir, name), p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func list(t *testing.T, dir string) []remote.Preview {
	t.Helper()
	previews, err := remote.List(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return previews
}

func files(previews []remote.Preview) []string {
	var files []string
	for _, p := range previews {
		files = append(files, p.File)
	}
	return files
}

func TestListFindsOnlyRunningPreviews(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	if got := list(t, filepath.Join(dir, "missing")); len(got) != 0 {
		t.Errorf("without a directory: %v", got)
	}

	b := listen(t, dir, "1", remote.Preview{Device: "B", File: "b.swift", Storage: "/b.app"})
	defer b.Close()
	a := listen(t, dir, "2", remote.Preview{Device: "A", File: "a.swift"})
	leaveStaleSocket(t, remote.SocketPath(dir, "3"))
	if err := os.WriteFile(filepath.Join(dir, "4.app"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got := list(t, dir)
	if want := []string{"a.swift", "b.swift"}; !slices.Equal(files(got), want) {
		t.Fatalf("previews = %v, want %v", got, want)
	}
	if got[1].Device != "B" || got[1].Storage != "/b.app" {
		t.Errorf("preview = %+v, want what was passed to Listen", got[1])
	}

	a.Close()
	b.SetFile("c.swift")
	if got := files(list(t, dir)); !slices.Equal(got, []string{"c.swift"}) {
		t.Errorf("after one has ended and the other has switched: %v", got)
	}
}

// leaveStaleSocket creates what a killed process leaves behind.
func leaveStaleSocket(t *testing.T, path string) {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	_ = listener.Close()
}

func TestListenReplacesAStaleSocket(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	leaveStaleSocket(t, remote.SocketPath(dir, "a"))
	s := listen(t, dir, "a", remote.Preview{File: "a.swift"})
	defer s.Close()
	if got := files(list(t, dir)); len(got) != 1 {
		t.Errorf("previews = %v, want the new one", got)
	}
	info, err := os.Stat(remote.SocketPath(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode of the socket = %o, want 600", got)
	}
}

func TestRelaunchReturnsTheOutcome(t *testing.T) {
	t.Parallel()
	for _, outcome := range []error{nil, errors.New("cannot show the preview")} {
		dir := socketDir(t)
		s := listen(t, dir, "a", remote.Preview{})
		go func() { (<-s.Relaunches()).Finish(outcome) }()

		err := list(t, dir)[0].Relaunch(t.Context())
		if (err == nil) != (outcome == nil) || err != nil && err.Error() != outcome.Error() {
			t.Errorf("Relaunch() = %v, want %v", err, outcome)
		}
		s.Close()
	}
}

func TestRelaunchStillHappensAfterTheClientGaveUp(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	s := listen(t, dir, "a", remote.Preview{})
	defer s.Close()
	p := list(t, dir)[0]

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := p.Relaunch(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Relaunch() = %v, want the error of the context", err)
	}
	select {
	case request := <-s.Relaunches():
		request.Finish(nil)
	case <-time.After(time.Minute):
		t.Error("the request is lost")
	}
}

func TestRelaunchEndsWithThePreview(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	s := listen(t, dir, "a", remote.Preview{})
	p := list(t, dir)[0]
	go func() {
		<-s.Relaunches()
		s.Close()
	}()
	if err := p.Relaunch(t.Context()); err == nil || !strings.Contains(err.Error(), "the preview has ended") {
		t.Errorf("Relaunch() = %v, want that the preview has ended", err)
	}
}

func TestServerIgnoresOtherClients(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	s := listen(t, dir, "a", remote.Preview{File: "a.swift"})
	defer s.Close()
	for _, message := range []string{"", "GET / HTTP/1.1\n", "{}\n"} {
		conn, err := net.Dial("unix", remote.SocketPath(dir, "a"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write([]byte(message))
		_ = conn.Close()
	}
	if got := list(t, dir); len(got) != 1 {
		t.Errorf("previews = %v, want one", got)
	}
}

func TestPreviewWithoutServer(t *testing.T) {
	t.Parallel()
	var s *remote.Server
	s.SetFile("a.swift")
	s.Close()
	select {
	case <-s.Relaunches():
		t.Error("got a request")
	default:
	}
}
