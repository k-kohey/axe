package storehook_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/simdylib"
	"github.com/k-kohey/axe/internal/simdylib/simdylibtest"
	"github.com/k-kohey/axe/internal/storehook"
)

// These tests need no simulator. They build the real hook source for macOS and
// inject it into testdata/probe.m, together with a keychain for the tests.

const deploymentTarget = "17.0"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "storehook-probe-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	buildProbe = sync.OnceValues(func() (string, error) {
		return simdylibtest.BuildProbe(dir, "testdata/probe.m")
	})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var (
	buildProbe func() (string, error) // returns the path of the executable
	hook       = &simdylibtest.Host{}
	keychain   = &simdylibtest.Host{}
)

// probe is a running testdata/probe.m with the hook.
type probe struct {
	storehook.App
	bundleID string // also the name of its defaults
	suite    string // for a suite of its own
	cmd      *exec.Cmd
	stdin    io.Closer
	output   *bufio.Reader
	log      *bytes.Buffer // to read after stop

	injection storehook.Injection
}

type options struct {
	bundleID     string // of an earlier probe, to get its defaults
	hangs        bool   // the main thread does nothing
	realKeychain bool
	values       *storehook.Values
}

// start runs a probe of its own for the test, which can therefore run in parallel to others.
func start(t *testing.T, opts options) *probe {
	t.Helper()
	simdylibtest.RequireXcode(t, "macosx")
	executable, err := buildProbe()
	if err != nil {
		t.Fatal(err)
	}

	// The path of a socket must be short, so t.TempDir() is not usable.
	dir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	p := &probe{bundleID: opts.bundleID, log: &bytes.Buffer{}}
	if p.bundleID == "" {
		p.bundleID = "com.example.storehook." + filepath.Base(dir)
	}
	p.suite = p.bundleID + ".suite"
	// macOS has no way to keep the defaults of a program out of the user's preferences.
	t.Cleanup(func() { deleteDefaults(t, p.bundleID, p.suite) })
	if executable, err = simdylibtest.BundleProbe(executable, dir, p.bundleID); err != nil {
		t.Fatal(err)
	}

	p.Socket = filepath.Join(dir, "s")
	injection, err := storehook.Prepare(t.Context(), dir, p.Socket, deploymentTarget, opts.values, hook)
	if err != nil {
		t.Fatal(err)
	}
	p.injection = injection
	libraries := []string{injection.Library}
	if !opts.realKeychain {
		libraries = append(libraries, buildKeychain(t, dir))
	}

	p.cmd = exec.Command(executable)
	p.cmd.Env = append(os.Environ(), "DYLD_INSERT_LIBRARIES="+strings.Join(libraries, ":"))
	for name, value := range injection.Env {
		p.cmd.Env = append(p.cmd.Env, name+"="+value)
	}
	if opts.hangs {
		p.cmd.Env = append(p.cmd.Env, "PROBE_HANGS=1")
	}
	p.cmd.Stderr = p.log
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.output = bufio.NewReader(stdout)
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.stop(t) })
	waitUntilReachable(t, p)
	return p
}

func waitUntilReachable(t *testing.T, p *probe) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		// The socket exists a moment before it accepts connections.
		if conn, err := net.Dial("unix", p.Socket); err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the probe does not listen")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func deleteDefaults(t *testing.T, domains ...string) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range domains {
		// The command fails if the test stored nothing. Otherwise it leaves an empty file behind.
		_ = exec.Command("defaults", "delete", domain).Run()
		err := os.Remove(filepath.Join(me.HomeDir, "Library", "Preferences", domain+".plist"))
		if err != nil && !os.IsNotExist(err) {
			t.Errorf("deleting the defaults of the probe: %v", err)
		}
	}
}

func buildKeychain(t *testing.T, dir string) string {
	t.Helper()
	code, err := os.ReadFile("testdata/keychain.m")
	if err != nil {
		t.Fatal(err)
	}
	library, err := simdylib.Build(t.Context(), simdylib.Source{
		Name: "keychain", Code: string(code), Frameworks: []string{"Foundation", "Security"},
	}, dir, deploymentTarget, keychain)
	if err != nil {
		t.Fatal(err)
	}
	return library
}

// stop ends the probe and fails the test if Thread Sanitizer found something.
func (p *probe) stop(t *testing.T) {
	t.Helper()
	if p.cmd.ProcessState != nil {
		return
	}
	_ = p.stdin.Close()
	if err := p.cmd.Wait(); err != nil {
		t.Errorf("probe: %v\n%s", err, p.log)
	}
}

// kill ends the probe without giving it time to save anything.
func (p *probe) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

func (p *probe) readLine(t *testing.T) string {
	t.Helper()
	line, err := p.output.ReadString('\n')
	if err != nil {
		t.Fatalf("reading the output of the probe: %v", err)
	}
	return strings.TrimSpace(line)
}

// timeout is generous, because it only ends tests that would hang.
func timeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}
