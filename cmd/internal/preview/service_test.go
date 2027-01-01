package preview

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
)

func TestRunServeWithDepsUsesRuntimeManagerAndShutsItDown(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	projectDir := filepath.Join(tmpDir, "GenericApp.xcodeproj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceDir := filepath.Join(tmpDir, "Sources")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "GenericView.swift"), []byte("import SwiftUI\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pc, err := build.NewProjectConfig(projectDir, "", "GenericApp", "Debug")
	if err != nil {
		t.Fatal(err)
	}

	runtime := newFakeSimRuntimeManager()
	var gotDeviceSetPath string
	var out syncBuffer

	err = runServeWithDeps(context.Background(), pc, nil, nil, false, 32, 0, serveDeps{
		in:  bytes.NewReader(nil),
		out: &out,
		runners: func() (BuildRunner, ToolchainRunner, AppRunner, FileCopier, SourceLister) {
			return nopRunners()
		},
		newRuntime: func(_ context.Context, deviceSetPath string) (simruntime.Manager, error) {
			gotDeviceSetPath = deviceSetPath
			return runtime, nil
		},
		newWatcher: defaultServeDeps(nil).newWatcher,
	})
	if err != nil {
		t.Fatalf("runServeWithDeps: %v", err)
	}
	if gotDeviceSetPath == "" {
		t.Fatal("runtime factory was not called")
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if !runtime.shutdown {
		t.Fatal("expected runtime.Shutdown to be called")
	}

	events := collectEvents(t, &out)
	if len(events) == 0 {
		t.Fatal("expected hello event")
	}
}

// With --build-info, `preview build` has nothing to build and must say so instead of
// reporting a successful build.
func TestRunBuildRejectsBuildInfo(t *testing.T) {
	t.Parallel()
	err := RunBuild(ProjectConfig{BuildInfoPath: filepath.Join(t.TempDir(), "build-info.json")})
	if !errors.Is(err, build.ErrRebuildUnsupported) {
		t.Fatalf("expected ErrRebuildUnsupported, got %v", err)
	}
}

// editingBuildRunner builds the app at path, and calls edit while the first build is running.
type editingBuildRunner struct {
	fakeBuildRunner
	path string
	edit func()
	once sync.Once
}

func (r *editingBuildRunner) Build(context.Context, []string) ([]byte, error) {
	r.once.Do(r.edit)
	if err := os.MkdirAll(r.path, 0o755); err != nil {
		return nil, err
	}
	return nil, os.WriteFile(filepath.Join(r.path, "TestModule"), nil, 0o755)
}

// Serve has to record its first build. Otherwise an edit during that build passes for the code of
// the app, which is newer than the edit, and is not reloaded.
func TestServe_RecordsFirstBuild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pc, _, copier := setupSimRuntimeStreamTestProject(t, dir)
	removeProjectCache(t, pc)
	source := writeFixtureFile(t, dir, "HogeView.swift", injectionTestSource)
	projectDirs, err := build.NewProjectDirs(pc.PrimaryPath())
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := newPreviewDirs(pc.PrimaryPath(), "SIMRUNTIME-UDID")
	if err != nil {
		t.Fatal(err)
	}
	var shown atomic.Int32
	startFakeWatchSocket(t, dirs.Socket, func(string) { shown.Add(1) })
	br := &editingBuildRunner{
		fakeBuildRunner: fakeBuildRunner{fetchOutput: []byte(testModuleSettings)},
		path:            filepath.Join(projectDirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app"),
		edit: func() {
			writeFixtureFile(t, dir, "HogeView.swift", strings.Replace(injectionTestSource, "Hello", "Edited", 1))
		},
	}

	runtime, stop := serveFile(t, pc, source, hooks{}, br, copier)
	waitForLaunches(t, runtime, 1)
	waitForCondition(t, 30*time.Second, func() bool { return shown.Load() > 1 })
	stop()
}
