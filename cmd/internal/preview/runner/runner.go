// Package runner provides production implementations of the runner interfaces
// defined in the parent preview package. Each type wraps external CLI tools
// (swiftc, simctl, git, etc.) via os/exec.
// xcodebuild operations are handled by the build package.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/procgroup"
)

// --- Toolchain ---

// Toolchain executes real toolchain commands (swiftc, clang, codesign, xcrun).
type Toolchain struct{}

func (r *Toolchain) SDKPath(ctx context.Context, sdk string) (string, error) {
	out, err := procgroup.Command(ctx, "xcrun", "--sdk", sdk, "--show-sdk-path").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (r *Toolchain) CompileSwift(ctx context.Context, args []string) ([]byte, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("empty command args")
	}
	return procgroup.Command(ctx, args[0], args[1:]...).CombinedOutput()
}

func (r *Toolchain) CompileC(ctx context.Context, args []string) ([]byte, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("empty command args")
	}
	return procgroup.Command(ctx, args[0], args[1:]...).CombinedOutput()
}

func (r *Toolchain) Codesign(ctx context.Context, path string) error {
	out, err := procgroup.Command(ctx, "codesign", "--force", "--sign", "-", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w\n%s", err, out)
	}
	return nil
}

// --- FileCopy ---

// FileCopy executes real file copy commands.
type FileCopy struct{}

func (r *FileCopy) CopyDir(ctx context.Context, src, dst string) error {
	out, err := procgroup.Command(ctx, "cp", "-a", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("copying directory: %w\n%s", err, out)
	}
	return nil
}

// --- SourceList ---

// SourceList uses git to list source files.
type SourceList struct{}

func (r *SourceList) SwiftFiles(ctx context.Context, root string) ([]string, error) {
	out, err := procgroup.Command(ctx,
		"git", "-C", root, "ls-files", "-z", // unquoted names
		"--cached", "--others", "--exclude-standard",
		"*.swift",
	).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}

	var files []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			files = append(files, filepath.Join(root, name))
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no Swift files found")
	}
	return files, nil
}

func (r *SourceList) SwiftDirs(ctx context.Context, root string) ([]string, error) {
	files, err := r.SwiftFiles(ctx, root)
	return watch.DirsOf(files), err
}

// IgnoredDirs returns those of dirs that git ignores. All paths have to be absolute.
func (r *SourceList) IgnoredDirs(ctx context.Context, root string, dirs []string) ([]string, error) {
	cmd := procgroup.Command(ctx, "git", "-C", root, "check-ignore", "-z", "--stdin")
	cmd.Stdin = strings.NewReader(strings.Join(dirs, "\x00"))
	out, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
		return nil, nil // none of them
	}
	if err != nil {
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}
