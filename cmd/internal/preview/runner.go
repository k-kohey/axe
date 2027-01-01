package preview

import (
	"context"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/runner"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// BuildRunner is an alias for build.Runner, kept for backward compatibility.
type BuildRunner = build.Runner

// ToolchainRunner abstracts swiftc, clang, codesign, and xcrun operations for testability.
type ToolchainRunner interface {
	SDKPath(ctx context.Context, sdk string) (string, error)
	CompileSwift(ctx context.Context, args []string) ([]byte, error)
	CompileC(ctx context.Context, args []string) ([]byte, error)
	Codesign(ctx context.Context, path string) error
}

// AppRunner runs apps on one simulator.
type AppRunner interface {
	Terminate(ctx context.Context, bundleID string) error
	Install(ctx context.Context, appPath string) error
	// Launch starts a new process of the app, ending a running one. It returns the process
	// id, or 0 if that is unknown.
	Launch(ctx context.Context, bundleID string, env map[string]string) (pid int, err error)
	// StartOver replaces a simulator and an app that were reused by fresh ones. It returns
	// false if nothing was reused.
	StartOver(ctx context.Context) (bool, error)
}

// FileCopier abstracts file copy operations for testability.
type FileCopier interface {
	CopyDir(ctx context.Context, src, dst string) error
}

// SourceLister abstracts git-based source file listing for testability.
type SourceLister interface {
	SwiftFiles(ctx context.Context, root string) ([]string, error)
	watch.DirLister
}

// runners are the external tools behind previews. Tests replace them.
type runners struct {
	build     BuildRunner
	toolchain ToolchainRunner
	copier    FileCopier
	sources   SourceLister
}

func defaultRunners() runners {
	return runners{build: build.NewRunner(), toolchain: &runner.Toolchain{}, copier: &runner.FileCopy{}, sources: &runner.SourceList{}}
}

// Compile-time interface compliance checks.
var (
	_ ToolchainRunner = (*runner.Toolchain)(nil)
	_ FileCopier      = (*runner.FileCopy)(nil)
	_ SourceLister    = (*runner.SourceList)(nil)
)
