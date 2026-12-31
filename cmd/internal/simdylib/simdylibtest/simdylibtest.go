// Package simdylibtest runs dylibs that are meant for the simulator in tests on
// macOS, which need no simulator.
//
// Everything for macOS is built with Thread Sanitizer, which makes a process exit
// with an error when it finds a data race. Every test with it is also a race test.
package simdylibtest

import (
	"context"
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
)

var hostFlags = []string{"-fsanitize=thread", "-g"}

// RequireXcode skips the test if the SDK, such as "macosx", is not installed.
func RequireXcode(t testing.TB, sdk string) {
	t.Helper()
	if _, err := sdkPath(sdk); err != nil {
		t.Skipf("the %s SDK is not available: %v", sdk, err)
	}
}

// Host is a simdylib.Toolchain that changes the target to macOS. It compiles
// once and hands out copies, so use one value for each source.
type Host struct {
	once  sync.Once
	dylib []byte
	err   error
}

// SDKPath returns the macOS SDK for every sdk.
func (*Host) SDKPath(context.Context, string) (string, error) { return sdkPath("macosx") }

// Codesign does nothing, because the linker has already signed the dylib.
func (*Host) Codesign(context.Context, string) error { return nil }

// CompileC runs the compiler command that simdylib asks for.
func (h *Host) CompileC(_ context.Context, args []string) ([]byte, error) {
	output := args[slices.Index(args, "-o")+1]
	h.once.Do(func() {
		args := slices.Clone(args[2:]) // without "xcrun clang"
		args[slices.Index(args, "-target")+1] = map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH] + "-apple-macos14.0"
		if _, h.err = clang(append(args, hostFlags...)...); h.err == nil {
			h.dylib, h.err = os.ReadFile(output)
		}
	})
	if h.err != nil {
		return nil, h.err
	}
	return nil, os.WriteFile(output, h.dylib, 0o755)
}

// Simulator is a simdylib.Toolchain that builds the way a real caller does, and
// treats warnings as errors.
type Simulator struct{}

// SDKPath returns the path of the sdk.
func (Simulator) SDKPath(_ context.Context, sdk string) (string, error) { return sdkPath(sdk) }

// CompileC runs the compiler command that simdylib asks for.
func (Simulator) CompileC(_ context.Context, args []string) ([]byte, error) {
	return clang(append(slices.Clone(args[2:]), "-Wall", "-Werror")...)
}

// Codesign signs the dylib ad hoc.
func (Simulator) Codesign(ctx context.Context, path string) error {
	return exec.CommandContext(ctx, "codesign", "--force", "--sign", "-", path).Run()
}

// BuildProbe builds an Objective-C program for macOS, to inject a dylib into. It
// returns the path of the executable in dir, for BundleProbe.
func BuildProbe(dir, source string) (string, error) {
	executable := filepath.Join(dir, "probe")
	args := append([]string{"-fobjc-arc", "-framework", "Foundation", "-o", executable, source}, hostFlags...)
	if _, err := clang(args...); err != nil {
		return "", err
	}
	return executable, nil
}

// BundleProbe makes an app in dir out of the executable, because the system treats
// bare executables differently from apps. It returns the path of the executable in the app.
//
// Start that one directly: /usr/bin/env and /bin/sh would drop DYLD_INSERT_LIBRARIES.
func BundleProbe(executable, dir, bundleID string) (string, error) {
	contents := filepath.Join(dir, "Probe.app", "Contents")
	bundled := filepath.Join(contents, "MacOS", "probe")
	if err := os.MkdirAll(filepath.Dir(bundled), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), fmt.Appendf(nil, probeInfoPlist, bundleID), 0o600); err != nil {
		return "", err
	}
	// A link, because the system inspects every new file before it runs it.
	return bundled, os.Link(executable, bundled)
}

const probeInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>%s</string>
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

var sdkPaths sync.Map

func sdkPath(sdk string) (string, error) {
	if path, ok := sdkPaths.Load(sdk); ok {
		return path.(string), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xcrun", "--sdk", sdk, "--show-sdk-path").Output()
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(string(out))
	sdkPaths.Store(sdk, path)
	return path, nil
}
