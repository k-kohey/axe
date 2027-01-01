// Package simdylib compiles an Objective-C source into a codesigned dylib that
// a simulator process can load, and keeps the result until its inputs change.
//
// It depends on the standard library only, so it can move to another project
// together with the packages that build on it.
package simdylib

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// Toolchain runs the Apple developer tools that Build needs.
type Toolchain interface {
	SDKPath(ctx context.Context, sdk string) (string, error)
	CompileC(ctx context.Context, args []string) ([]byte, error)
	Codesign(ctx context.Context, path string) error
}

// Source is one Objective-C file and the frameworks it links against.
type Source struct {
	Name       string // base name of the files Build writes: Name.m, Name.dylib and Name.sha256
	Code       string
	Frameworks []string
}

// Build compiles src into dir for the simulator and returns the dylib path.
// It skips the compilation when dir already holds a dylib built from the same
// source, SDK, deployment target and frameworks.
//
// Concurrent calls must use different directories.
func Build(ctx context.Context, src Source, dir, deploymentTarget string, tc Toolchain) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating directory for %s: %w", src.Name, err)
	}

	sourcePath := filepath.Join(dir, src.Name+".m")
	dylibPath := filepath.Join(dir, src.Name+".dylib")
	keyPath := filepath.Join(dir, src.Name+".sha256")

	sdk, err := tc.SDKPath(ctx, "iphonesimulator")
	if err != nil {
		return "", fmt.Errorf("getting simulator SDK path: %w", err)
	}

	args := []string{
		"xcrun", "clang",
		"-dynamiclib",
		"-fobjc-arc",
		"-target", fmt.Sprintf("arm64-apple-ios%s-simulator", deploymentTarget),
		"-isysroot", sdk,
	}
	for _, framework := range src.Frameworks {
		args = append(args, "-framework", framework)
	}
	args = append(args, "-o", dylibPath, sourcePath)

	// The command line carries the SDK, the target and the frameworks. %q keeps
	// the boundaries between the inputs, so no two sets of inputs share a key.
	key := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q", src.Code, args)))
	if _, err := os.Stat(dylibPath); err == nil {
		if cached, err := os.ReadFile(keyPath); err == nil && string(cached) == key {
			slog.Debug("Dylib cached, skipping compile", "path", dylibPath)
			return dylibPath, nil
		}
	}

	// The old key must not vouch for what a failed build leaves behind.
	if err := os.Remove(keyPath); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("removing the old key of %s: %w", src.Name, err)
	}
	if err := os.WriteFile(sourcePath, []byte(src.Code), 0o600); err != nil {
		return "", fmt.Errorf("writing %s source: %w", src.Name, err)
	}
	slog.Debug("Compiling dylib", "name", src.Name, "args", args)
	if out, err := tc.CompileC(ctx, args); err != nil {
		return "", fmt.Errorf("compiling %s: %w\n%s", src.Name, err, out)
	}
	if err := tc.Codesign(ctx, dylibPath); err != nil {
		return "", fmt.Errorf("codesigning %s: %w", src.Name, err)
	}

	if err := os.WriteFile(keyPath, []byte(key), 0o600); err != nil {
		slog.Warn("Failed to write dylib cache key", "path", keyPath, "err", err)
	}
	slog.Debug("Dylib ready", "path", dylibPath)
	return dylibPath, nil
}
