package simdevice

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// helperSource is the program that talks to the simulator, see helper/main.m. axe compiles it on the
// Mac of the user, like everything that it loads into an app: they need Xcode anyway, it takes a second,
// and a release does not need another binary to download and to sign.
//
//go:embed helper/*.h helper/*.m
var helperSource embed.FS

// compileTimeout only has to catch a compiler that hangs.
const compileTimeout = 5 * time.Minute

// The helper opens the private frameworks when it runs, so what one Xcode has compiled works with the
// others as well. The macOS version is the oldest one that a supported Xcode runs on.
var compilerArgs = []string{
	"--sdk", "macosx", "clang", "-arch", "arm64", "-mmacosx-version-min=15.0",
	"-fobjc-arc", "-fobjc-arc-exceptions", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter",
	"-framework", "Foundation", "-framework", "CoreGraphics", "-framework", "CoreImage",
	"-framework", "CoreMedia", "-framework", "CoreVideo", "-framework", "IOSurface",
	"-framework", "ImageIO", "-framework", "VideoToolbox",
}

// Prepare compiles the helper, unless an earlier axe has done so. Start does it too. But a caller that
// does it first learns of a missing compiler before it builds an app and boots a simulator.
func Prepare(ctx context.Context) error {
	_, err := helperPath(ctx)
	return err
}

func helperPath(ctx context.Context) (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locating the cache: %w", err)
	}
	return compileHelper(ctx, filepath.Join(cacheDir, "axe", "simulator-helper"))
}

// compileHelper returns the path of the helper in cacheDir, which can have those of other versions.
func compileHelper(ctx context.Context, cacheDir string) (string, error) {
	files, err := fs.Glob(helperSource, "helper/*")
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%q", compilerArgs)
	sources := make(map[string][]byte, len(files))
	for _, name := range files { // sorted
		if sources[name], err = helperSource.ReadFile(name); err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(hash, "%q %q", name, sources[name])
	}
	dir := filepath.Join(cacheDir, fmt.Sprintf("%x", hash.Sum(nil)))
	path := filepath.Join(dir, "axe-simulator-helper")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the folder of the simulator helper: %w", err)
	}
	// Other axe processes may compile it at the same time. Each does so in a folder of its own, and
	// what the last one moves into place is complete.
	work, err := os.MkdirTemp(dir, "build-*")
	if err != nil {
		return "", fmt.Errorf("creating the build folder of the simulator helper: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	args := append([]string(nil), compilerArgs...)
	for _, name := range files {
		file := filepath.Join(work, filepath.Base(name))
		if err := os.WriteFile(file, sources[name], 0o600); err != nil {
			return "", fmt.Errorf("writing the source of the simulator helper: %w", err)
		}
		if filepath.Ext(name) == ".m" {
			args = append(args, file)
		}
	}
	built := filepath.Join(work, "helper")
	slog.Debug("Compiling the simulator helper", "path", path)
	ctx, cancel := context.WithTimeoutCause(ctx, compileTimeout, fmt.Errorf("no result within %v", compileTimeout))
	defer cancel()
	out, err := procgroup.Command(ctx, "xcrun", append(args, "-o", built)...).CombinedOutput()
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("compiling the simulator helper: %w\n%s", err, out)
	}
	if err := os.Rename(built, path); err != nil {
		return "", fmt.Errorf("storing the simulator helper: %w", err)
	}
	return path, nil
}
