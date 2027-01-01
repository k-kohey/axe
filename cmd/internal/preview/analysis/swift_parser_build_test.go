package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestBuildSwiftTools puts the tools into axe's cache, where the tests of all packages look for them.
// CI and `mise run test:go` run it by its name before all others: compiling swift-syntax takes many
// minutes, and otherwise several packages would start with that at once.
func TestBuildSwiftTools(t *testing.T) {
	for product, ensure := range map[string]func() (string, error){
		"axe-parser": ensureSwiftParser, "axe-index-reader": ensureIndexReader,
	} {
		path, err := ensure()
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || filepath.Base(path) != product || info.Mode()&0o111 == 0 {
			t.Errorf("%s is not an executable: %s, %v", product, path, err)
		}
	}
}

func TestFindPreinstalledBinaryInDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"axe-parser": 0o755, "data": 0o644} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	for product, want := range map[string]string{
		"axe-parser": filepath.Join(dir, "axe-parser"),
		"data":       "", // not executable
		"directory":  "",
		"missing":    "",
	} {
		if got := findPreinstalledBinaryInDir(dir, product); got != want {
			t.Errorf("%s: got %q, want %q", product, got, want)
		}
	}
}

func TestParseChecksumFor(t *testing.T) {
	t.Parallel()
	const checksums = "\nmalformed-line\n" +
		"abc123  axe-parser-darwin-arm64\n" +
		"def456  axe-parser-darwin-amd64\n"
	for name, want := range map[string]string{"axe-parser-darwin-arm64": "abc123", "axe-parser-darwin-amd64": "def456"} {
		if got, err := parseChecksumFor(strings.NewReader(checksums), name); err != nil || got != want {
			t.Errorf("checksum of %s = %q, %v, want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"axe-parser", "malformed-line"} {
		if got, err := parseChecksumFor(strings.NewReader(checksums), name); err == nil {
			t.Errorf("checksum of %s = %q, want an error", name, got)
		}
	}
}

// No release belongs to such a build. It must not even ask GitHub.
func TestDownloadSwiftBinary_WithoutRelease(t *testing.T) {
	version := Version
	t.Cleanup(func() { Version = version })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	for _, Version = range []string{"", "dev"} {
		if path, err := downloadSwiftBinary("axe-parser"); err == nil || !strings.Contains(err.Error(), "no release") {
			t.Errorf("version %q: downloadSwiftBinary() = %q, %v, want that there is no release", Version, path, err)
		}
	}
}

// fakeRelease serves files as a release does. It answers with the status that a path has in
// status, if any.
type fakeRelease struct {
	files    map[string]string
	status   map[string]int
	requests int
}

func (r *fakeRelease) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.requests++
	name := filepath.Base(req.URL.Path)
	content, ok := r.files[name]
	switch {
	case r.status[name] != 0:
		http.Error(w, "broken", r.status[name])
	case !ok:
		http.NotFound(w, req)
	default:
		_, _ = w.Write([]byte(content))
	}
}

func sha(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}

var releaseBinary = "axe-parser-darwin-" + runtime.GOARCH

func TestDownloadReleaseBinary(t *testing.T) {
	t.Parallel()
	const binary = "#!/bin/sh\n"
	good := sha(binary) + "  " + releaseBinary + "\n"
	tests := []struct {
		name    string
		release fakeRelease
		wantErr bool
	}{
		{name: "verified", release: fakeRelease{files: map[string]string{releaseBinary: binary, "checksums.txt": good}}},
		{name: "release from before there were checksums", release: fakeRelease{files: map[string]string{releaseBinary: binary}}},
		{name: "no release", wantErr: true},
		{name: "other content", release: fakeRelease{files: map[string]string{releaseBinary: "evil", "checksums.txt": good}}, wantErr: true},
		{name: "checksum missing", release: fakeRelease{files: map[string]string{releaseBinary: binary, "checksums.txt": "\n"}}, wantErr: true},
		{
			name: "checksums unavailable", wantErr: true,
			release: fakeRelease{
				files:  map[string]string{releaseBinary: binary, "checksums.txt": good},
				status: map[string]int{"checksums.txt": http.StatusServiceUnavailable},
			},
		},
		{
			name: "binary unavailable", wantErr: true,
			release: fakeRelease{
				files:  map[string]string{releaseBinary: binary, "checksums.txt": sha("broken\n") + "  " + releaseBinary + "\n"},
				status: map[string]int{releaseBinary: http.StatusServiceUnavailable},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(&tt.release)
			defer server.Close()
			dir := filepath.Join(t.TempDir(), "releases", "v1.0.0")
			path, err := downloadReleaseBinary("axe-parser", server.URL, dir)
			if tt.wantErr {
				if err == nil {
					t.Errorf("downloadReleaseBinary() = %q, want an error", path)
				}
				if left, _ := filepath.Glob(filepath.Join(dir, "*")); left != nil {
					t.Errorf("files left behind: %q", left)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if content, err := os.ReadFile(path); err != nil || string(content) != binary {
				t.Errorf("binary = %q, %v, want %q", content, err, binary)
			}
			if findPreinstalledBinaryInDir(dir, "axe-parser") != path {
				t.Errorf("%s is no executable", path)
			}
		})
	}
}

func TestDownloadReleaseBinary_Cache(t *testing.T) {
	t.Parallel()
	const binary = "#!/bin/sh\n"
	release := &fakeRelease{files: map[string]string{releaseBinary: binary, "checksums.txt": sha(binary) + "  " + releaseBinary + "\n"}}
	server := httptest.NewServer(release)
	defer server.Close()
	dir := t.TempDir()
	download := func(state string, wantRequests int) string {
		t.Helper()
		release.requests = 0
		path, err := downloadReleaseBinary("axe-parser", server.URL, dir)
		if err != nil {
			t.Fatal(err)
		}
		if release.requests != wantRequests {
			t.Errorf("%s: %d requests, want %d", state, release.requests, wantRequests)
		}
		if content, err := os.ReadFile(path); err != nil || string(content) != binary {
			t.Errorf("%s: binary = %q, %v, want %q", state, content, err, binary)
		}
		return path
	}

	path := download("empty cache", 2)
	download("cached", 0)
	change := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	change(path, "evil", 0o755)
	download("changed binary", 2)
	change(checksumSidecarPath(path), "", 0o600)
	download("empty checksum", 2)
	if err := os.Remove(checksumSidecarPath(path)); err != nil {
		t.Fatal(err)
	}
	download("no checksum", 2)
	change(path, binary, 0o644)
	download("not executable", 2)

	server.Close()
	download("offline", 0)
}

// Another axe process that finds a binary without its checksum deletes it, while this one is
// about to run it.
func TestDownloadReleaseBinary_ChecksumIsThereFirst(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(&fakeRelease{files: map[string]string{releaseBinary: "#!/bin/sh\n"}})
	defer server.Close()
	for range 50 {
		dir := t.TempDir()
		path := filepath.Join(dir, "axe-parser")
		done := make(chan error, 1)
		go func() {
			_, err := downloadReleaseBinary("axe-parser", server.URL, dir)
			done <- err
		}()
		for deadline := time.Now().Add(time.Minute); ; {
			if _, err := os.Stat(path); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the binary does not appear")
			}
		}
		_, sidecarErr := os.Stat(checksumSidecarPath(path))
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if errors.Is(sidecarErr, fs.ErrNotExist) {
			t.Fatal("the binary appears before its checksum")
		}
	}
}
