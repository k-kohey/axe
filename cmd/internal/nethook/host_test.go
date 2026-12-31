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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/simdylib"
)

// These tests need no simulator. They build the real hook source for macOS and
// inject it into testdata/probe.m, a small URLSession client. Both are built
// with Thread Sanitizer, which makes the probe exit with an error when it finds
// a data race, so every test here is also a race test.
//
// The probe is an app bundle because App Transport Security ignores bare
// executables. Without the bundle, requests succeed here that fail on iOS.

const deploymentTarget = "17.0"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nethook-probe-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	probePath = filepath.Join(dir, "Probe.app", "Contents", "MacOS", "probe")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var (
	probePath  string
	buildProbe = sync.OnceValue(func() error {
		if err := os.MkdirAll(filepath.Dir(probePath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(probePath), "..", "Info.plist"), []byte(probeInfoPlist), 0o600); err != nil {
			return err
		}
		_, err := clang("-fobjc-arc", "-fsanitize=thread", "-g", "-framework", "Foundation", "-o", probePath, "testdata/probe.m")
		return err
	})
)

const probeInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>com.example.nethook.probe</string>
	<key>CFBundleExecutable</key><string>probe</string>
	<key>CFBundlePackageType</key><string>APPL</string>
</dict></plist>
`

func clang(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xcrun", append([]string{"clang"}, args...)...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("clang: %w\n%s", err, out)
	}
	return out, nil
}

func requireXcode(t *testing.T) {
	t.Helper()
	if _, err := sdkPath("macosx"); err != nil {
		t.Skipf("Xcode not available: %v", err)
	}
}

var sdkPath = func() func(string) (string, error) {
	var cache sync.Map
	return func(sdk string) (string, error) {
		if path, ok := cache.Load(sdk); ok {
			return path.(string), nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "xcrun", "--sdk", sdk, "--show-sdk-path").Output()
		if err != nil {
			return "", err
		}
		path := strings.TrimSpace(string(out))
		cache.Store(sdk, path)
		return path, nil
	}
}()

// hostToolchain runs the compiler command that simdylib asks for, with the
// target changed to macOS. It compiles once and hands out copies.
type hostToolchain struct {
	once  sync.Once
	dylib []byte
	err   error
}

var host = &hostToolchain{}

func (*hostToolchain) SDKPath(context.Context, string) (string, error) { return sdkPath("macosx") }
func (*hostToolchain) Codesign(context.Context, string) error          { return nil } // the linker already signed it

func (h *hostToolchain) CompileC(_ context.Context, args []string) ([]byte, error) {
	output := args[slices.Index(args, "-o")+1]
	h.once.Do(func() {
		args := slices.Clone(args[2:]) // without "xcrun clang"
		args[slices.Index(args, "-target")+1] = map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH] + "-apple-macos14.0"
		if _, h.err = clang(append(args, "-fsanitize=thread", "-g")...); h.err == nil {
			h.dylib, h.err = os.ReadFile(output)
		}
	})
	if h.err != nil {
		return nil, h.err
	}
	return nil, os.WriteFile(output, h.dylib, 0o755)
}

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
	requireXcode(t)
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
	requireXcode(t)
	if err := buildProbe(); err != nil {
		t.Fatal(err)
	}
	stdin, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	// The probe is started directly: /usr/bin/env and /bin/sh would drop DYLD_INSERT_LIBRARIES.
	cmd := exec.CommandContext(ctx, probePath)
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

// simulatorToolchain builds the way a real caller does, and treats warnings as errors.
type simulatorToolchain struct{}

func (simulatorToolchain) SDKPath(_ context.Context, sdk string) (string, error) { return sdkPath(sdk) }

func (simulatorToolchain) CompileC(_ context.Context, args []string) ([]byte, error) {
	return clang(append(slices.Clone(args[2:]), "-Wall", "-Werror")...)
}

func (simulatorToolchain) Codesign(ctx context.Context, path string) error {
	return exec.CommandContext(ctx, "codesign", "--force", "--sign", "-", path).Run()
}

func TestPrepareBuildsForAnOldSimulatorTarget(t *testing.T) {
	requireXcode(t)
	if _, err := sdkPath("iphonesimulator"); err != nil {
		t.Skipf("simulator SDK not available: %v", err)
	}

	rules, err := nethook.Load(writeRules(t, `{"rules": []}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rules.Prepare(t.Context(), t.TempDir(), "15.0", simulatorToolchain{}); err != nil {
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
