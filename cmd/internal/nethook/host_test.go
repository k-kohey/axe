package nethook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/simdylib"
	"github.com/k-kohey/axe/internal/simdylib/simdylibtest"
)

// These tests need no simulator. They build the real hook source for macOS and
// inject it into testdata/probe.m, a small URLSession client. It is an app bundle
// because App Transport Security ignores bare executables. Without the bundle,
// requests succeed here that fail on iOS.

const deploymentTarget = "17.0"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nethook-probe-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	buildProbe = sync.OnceValues(func() (string, error) {
		executable, err := simdylibtest.BuildProbe(dir, "testdata/probe.m")
		if err != nil {
			return "", err
		}
		return simdylibtest.BundleProbe(executable, dir, "com.example.nethook.probe")
	})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var (
	buildProbe func() (string, error) // returns the path of the executable
	host       = &simdylibtest.Host{}
)

// request and outcome are the JSON that testdata/probe.m reads and prints.
type request struct {
	Session       string            `json:"session,omitempty"` // shared (the default), default, ephemeral, delegate, appProtocols, refusesRedirects or taskRefusesRedirects
	Method        string            `json:"method,omitempty"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers,omitempty"`
	Body          string            `json:"body,omitempty"`
	Upload        bool              `json:"upload,omitempty"`        // send Body with an upload task
	Stream        bool              `json:"stream,omitempty"`        // stream Body, for a session with a delegate
	StreamAfterMs int               `json:"streamAfterMs,omitempty"` // time until the app has the Body that it streams
	DecideAfterMs int               `json:"decideAfterMs,omitempty"` // time that the session's delegate takes for a redirect
	CancelAfterMs *int              `json:"cancelAfterMs,omitempty"`
}

type outcome struct {
	Completions int               `json:"completions"`
	Status      int               `json:"status"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body"`
	Error       string            `json:"error"`   // "domain code"
	Message     string            `json:"message"` // the text an app shows
}

// send runs the probe with the rules file applied and returns the outcome of
// each request, in order, and what the process logged.
func send(t *testing.T, rulesPath string, requests ...request) ([]outcome, string) {
	t.Helper()
	injection := prepare(t, rulesPath)
	env := []string{"DYLD_INSERT_LIBRARIES=" + injection.Library}
	for name, value := range injection.Env {
		env = append(env, name+"="+value)
	}
	outcomes, log, err := runProbe(t, env, requests)
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, log)
	}
	return outcomes, log
}

// prepare runs the real Load and Prepare for the host.
func prepare(t *testing.T, rulesPath string) nethook.Injection {
	t.Helper()
	simdylibtest.RequireXcode(t, "macosx")
	rules, err := nethook.Load(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	injection, err := rules.Prepare(t.Context(), t.TempDir(), deploymentTarget, host)
	if err != nil {
		t.Fatal(err)
	}
	return injection
}

func runProbe(t *testing.T, env []string, requests []request) ([]outcome, string, error) {
	t.Helper()
	simdylibtest.RequireXcode(t, "macosx")
	probe, err := buildProbe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, probe)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, stderr.String(), err
	}

	var outcomes []outcome
	if err := json.Unmarshal(stdout.Bytes(), &outcomes); err != nil {
		return nil, stderr.String(), err
	}
	if len(outcomes) != len(requests) {
		return nil, stderr.String(), fmt.Errorf("%d outcomes for %d requests", len(outcomes), len(requests))
	}
	return outcomes, stderr.String(), nil
}

func TestPrepareBuildsForAnOldSimulatorTarget(t *testing.T) {
	simdylibtest.RequireXcode(t, "iphonesimulator")

	rules, err := nethook.Load(writeRules(t, `{"rules": []}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rules.Prepare(t.Context(), t.TempDir(), "15.0", simdylibtest.Simulator{}); err != nil {
		t.Fatal(err)
	}
}

// stubToolchain stands in for the compiler where the dylib is not run.
type stubToolchain struct{ err error }

func (s stubToolchain) SDKPath(context.Context, string) (string, error) { return "/sdk", s.err }
func (s stubToolchain) Codesign(context.Context, string) error          { return nil }
func (s stubToolchain) CompileC(_ context.Context, args []string) ([]byte, error) {
	return nil, os.WriteFile(args[slices.Index(args, "-o")+1], nil, 0o600)
}

func TestPrepareKeepsEveryDirectoryIndependent(t *testing.T) {
	t.Parallel()

	rules, err := nethook.Load(writeRules(t, `{"rules": [{"url": "*", "fail": "timedOut"}]}`, nil))
	if err != nil {
		t.Fatal(err)
	}

	dirs := make([]string, 8)
	var wg sync.WaitGroup
	for i := range dirs {
		dirs[i] = t.TempDir()
		wg.Go(func() {
			injection, err := rules.Prepare(t.Context(), dirs[i], deploymentTarget, stubToolchain{})
			if err != nil {
				t.Errorf("Prepare: %v", err)
				return
			}
			paths := []string{injection.Library, injection.Env["NETHOOK_PLAN"]}
			for _, path := range paths {
				if filepath.Dir(path) != dirs[i] {
					t.Errorf("%q is outside %q", path, dirs[i])
				}
				if _, err := os.Stat(path); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	for _, dir := range dirs {
		if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) > 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	}
}

func TestPrepareReportsAToolchainFailure(t *testing.T) {
	t.Parallel()

	rules, err := nethook.Load(writeRules(t, `{"rules": []}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("no Xcode")
	var tc simdylib.Toolchain = stubToolchain{err: failure}
	if _, err := rules.Prepare(t.Context(), t.TempDir(), deploymentTarget, tc); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want %v", err, failure)
	}
}
