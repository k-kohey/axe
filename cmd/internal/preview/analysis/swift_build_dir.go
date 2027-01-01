package analysis

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// swiftBuildTimeout bounds one run of swift, and so also how long another process waits for it.
const swiftBuildTimeout = 10 * time.Minute

// swiftBuildDir is a folder in which swift builds the package of the tools.
type swiftBuildDir struct {
	path string
	// lock is an exclusive lock on path, or nil if no other process knows the folder.
	lock *os.File
}

// newTemporarySwiftBuildDir is for released versions: their sources never change, so a second build
// would not profit from the first.
func newTemporarySwiftBuildDir() (*swiftBuildDir, error) {
	path, err := os.MkdirTemp("", "axe-swift-analysis-build-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp dir: %w", err)
	}
	return &swiftBuildDir{path: path}, nil
}

// openSharedSwiftBuildDir is for development, where the sources of the tools change. Nearly all the
// time of a build goes into swift-syntax, so the folder is kept and is the same for all sources with
// the same dependencies, that is, the same manifest, Swift and configuration.
func openSharedSwiftBuildDir(manifest, swiftVersion []byte, configuration string) (*swiftBuildDir, error) {
	h := sha256.New()
	h.Write(manifest)
	h.Write(swiftVersion)
	h.Write([]byte(configuration))
	path := filepath.Join(swiftCacheRoot(), fmt.Sprintf("build-%x", h.Sum(nil)))

	lock, err := lockSwiftCacheDir(path, syscall.LOCK_EX, swiftBuildTimeout)
	if err != nil {
		return nil, err
	}
	// Swift compiles everything again if the path changes, and the cache can be behind a symlink.
	if path, err = filepath.EvalSymlinks(path); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("resolving build dir: %w", err)
	}
	return &swiftBuildDir{path: path, lock: lock}, nil
}

func (d *swiftBuildDir) close() {
	if d.lock != nil {
		_ = d.lock.Close()
		return
	}
	_ = os.RemoveAll(d.path)
}

// writeSources makes the package consist of files. It leaves a file that is the same already alone,
// because swift compiles again what has a new modification time.
func (d *swiftBuildDir) writeSources(files map[string][]byte) error {
	for name, data := range files {
		dst := filepath.Join(d.path, name)
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("creating dir for %s: %w", name, err)
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return fmt.Errorf("writing %s: %w", name, err)
		}
	}
	// Swift compiles whatever is in the folder of a target, also a file that only other sources have.
	return filepath.WalkDir(filepath.Join(d.path, swiftPackageName, "Sources"), func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		name, err := filepath.Rel(d.path, path)
		if err != nil {
			return err
		}
		if _, ok := files[name]; ok {
			return nil
		}
		return os.Remove(path)
	})
}

// build returns the path of the built product.
func (d *swiftBuildDir) build(product, configuration string) (string, error) {
	scratch := filepath.Join(d.path, swiftPackageName, ".build")

	// Swift normally continues after a build that was killed. But what it was writing can be broken,
	// a clone of a dependency for example, and then every later build fails. This file remembers
	// that, to tell such a failure from one of the sources, which needs no build from zero.
	unfinished := filepath.Join(d.path, "unfinished")
	_, statErr := os.Stat(unfinished)
	if err := os.WriteFile(unfinished, nil, 0o600); err != nil {
		return "", fmt.Errorf("preparing build dir: %w", err)
	}
	err := d.runSwift(product, configuration)
	if statErr == nil && hasExited(err) {
		fmt.Fprintln(os.Stderr, "An earlier build was interrupted. Building from zero...")
		if err := os.RemoveAll(scratch); err != nil {
			return "", fmt.Errorf("removing interrupted build: %w", err)
		}
		err = d.runSwift(product, configuration)
	}
	if err == nil || hasExited(err) {
		_ = os.Remove(unfinished)
	}
	if err != nil {
		return "", fmt.Errorf("building %s in %s: %w", product, d.path, err)
	}

	bin := filepath.Join(scratch, configuration, product)
	if _, err := os.Stat(bin); err != nil {
		return "", fmt.Errorf("built binary not found at %s: %w", bin, err)
	}
	return bin, nil
}

func (d *swiftBuildDir) runSwift(product, configuration string) error {
	ctx, cancel := context.WithTimeout(context.Background(), swiftBuildTimeout)
	defer cancel()
	cmd := procgroup.Command(ctx, "swift", "build", "-c", configuration, "--product", product,
		"--package-path", filepath.Join(d.path, swiftPackageName))
	cmd.Stderr = os.Stderr
	if d.lock != nil {
		// Swift goes on when axe is killed. It inherits the lock, so that nobody else builds here
		// until it has ended.
		cmd.ExtraFiles = []*os.File{d.lock}
	}
	return cmd.Run()
}

// hasExited reports whether err is from a process that failed by itself and was not killed.
func hasExited(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.Exited()
}
