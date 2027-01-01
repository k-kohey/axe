package preview

import (
	"context"
	"errors"
	"github.com/k-kohey/axe/internal/preview/build"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

func TestSendWatchStatus_StreamScoped(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	wctx := watchContext{
		streamID: "stream-a",
		ew:       ew,
	}
	sendWatchStatus(wctx, "building")

	events := collectEvents(t, &buf)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].StreamID != "stream-a" {
		t.Fatalf("streamId = %q, want %q", events[0].StreamID, "stream-a")
	}
	if events[0].StreamStatus == nil {
		t.Fatal("expected streamStatus payload")
	}
	if phase, _ := events[0].StreamStatus["phase"].(string); phase != "building" {
		t.Fatalf("phase = %q, want %q", phase, "building")
	}
}

func TestReload_SendsCompilingStatusInServeMode(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	wctx := watchContext{
		streamID: "stream-a",
		ew:       protocol.NewEventWriter(&buf),
	}

	// Missing types is fine for this test; we only verify that status is emitted.
	_ = reload(context.Background(), thunkJob{}, &reloadPlan{target: &previewTarget{}}, wctx, newTestWatchState(nil))

	events := filterEvents(collectEvents(t, &buf), "stream-a")
	if len(events) == 0 {
		t.Fatal("expected at least one status event")
	}
	first := events[0]
	if first.StreamStatus == nil {
		t.Fatal("expected streamStatus payload")
	}
	if phase, _ := first.StreamStatus["phase"].(string); phase != "compiling_thunk" {
		t.Fatalf("phase = %q, want %q", phase, "compiling_thunk")
	}
}

// newTestWatchState returns the state for an app without any source files.
func newTestWatchState(indexCache *sharedIndexCache) *watchState {
	thunk := &launchThunk{target: &previewTarget{}, code: readBaseline(nil)}
	return newWatchState(thunk, nil, "0", indexCache, &buildLog{}, 0, 0)
}

func TestSwitchFile_NonexistentPath(t *testing.T) {
	t.Parallel()
	ws := newTestWatchState(nil)
	pc, _ := NewProjectConfig("dummy.xcodeproj", "", "Scheme", "")
	bs := &build.Settings{}
	dirs := previewDirs{}

	wctx := watchContext{}
	err := switchFile(context.Background(), "/nonexistent/path/File.swift", pc, bs, dirs, wctx, ws)
	if err == nil {
		t.Fatal("expected error for nonexistent file, got nil")
	}
	expected := "source file not found: /nonexistent/path/File.swift"
	if err.Error() != expected {
		t.Errorf("expected %q, got %q", expected, err.Error())
	}
}

// errSourceLister is a SourceLister that returns the given error, respecting context cancellation.
type errSourceLister struct{ err error }

func (e *errSourceLister) SwiftFiles(ctx context.Context, _ string) ([]string, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, e.err
}
func (e *errSourceLister) SwiftDirs(ctx context.Context, _ string) ([]string, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, e.err
}

// errToolchainRunner is a ToolchainRunner that returns the given error, respecting context cancellation.
type errToolchainRunner struct{ err error }

func (e *errToolchainRunner) SDKPath(ctx context.Context, _ string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", e.err
}
func (e *errToolchainRunner) CompileSwift(ctx context.Context, _ []string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, e.err
}
func (e *errToolchainRunner) CompileC(ctx context.Context, _ []string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, e.err
}
func (e *errToolchainRunner) Codesign(ctx context.Context, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e.err
}

func TestSwitchFile_CancelledContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Create a valid source file so os.Stat passes.
	sourcePath := filepath.Join(dir, "V.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview { V() }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	analysis.ResetCache()

	ws := newTestWatchState(nil)
	pc, _ := NewProjectConfig(filepath.Join(dir, "dummy.xcodeproj"), "", "Scheme", "")
	bs := &build.Settings{ModuleName: "TestModule"}
	dirs := previewDirs{Thunk: dir}
	errFake := errors.New("cancelled")
	wctx := watchContext{
		sources:   &errSourceLister{err: errFake},
		toolchain: &errToolchainRunner{err: errFake},
	}

	// Cancel the context before calling switchFile.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := switchFile(ctx, sourcePath, pc, bs, dirs, wctx, ws)
	if err == nil {
		t.Fatal("expected error for cancelled context, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestEvictLRU(t *testing.T) {
	t.Parallel()
	t.Run("no eviction needed", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift", "/src/B.swift"}
		lastUsed := map[string]int64{"/src/Target.swift": 3, "/src/A.swift": 1, "/src/B.swift": 2}
		result := evictLRU(tracked, "/src/Target.swift", 0, lastUsed)
		if len(result) != 3 {
			t.Errorf("expected 3 files, got %d: %v", len(result), result)
		}
	})

	t.Run("evict least recently used", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift", "/src/B.swift", "/src/C.swift"}
		// A has lowest tick → should be evicted first.
		lastUsed := map[string]int64{"/src/Target.swift": 4, "/src/A.swift": 1, "/src/B.swift": 3, "/src/C.swift": 2}
		result := evictLRU(tracked, "/src/Target.swift", 1, lastUsed)
		if len(result) != 3 {
			t.Fatalf("expected 3 files after evicting 1, got %d: %v", len(result), result)
		}
		// Target should always be kept.
		if result[0] != "/src/Target.swift" {
			t.Errorf("source file should be at index 0, got %q", result[0])
		}
		// A.swift (least recently used) should be evicted.
		for _, f := range result {
			if f == "/src/A.swift" {
				t.Error("A.swift should have been evicted (LRU)")
			}
		}
	})

	t.Run("evict multiple by LRU order", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift", "/src/B.swift", "/src/C.swift"}
		// C has highest tick (most recently used), A and B have lowest.
		lastUsed := map[string]int64{"/src/Target.swift": 4, "/src/A.swift": 1, "/src/B.swift": 2, "/src/C.swift": 3}
		result := evictLRU(tracked, "/src/Target.swift", 2, lastUsed)
		if len(result) != 2 {
			t.Fatalf("expected 2 files after evicting 2, got %d: %v", len(result), result)
		}
		if result[0] != "/src/Target.swift" {
			t.Errorf("source file should remain, got %q", result[0])
		}
		if result[1] != "/src/C.swift" {
			t.Errorf("only C.swift should remain as dep (most recently used), got %q", result[1])
		}
	})

	t.Run("source file protected", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift"}
		lastUsed := map[string]int64{"/src/Target.swift": 1, "/src/A.swift": 2}
		result := evictLRU(tracked, "/src/Target.swift", 5, lastUsed) // try to evict more than available
		if len(result) != 1 {
			t.Fatalf("expected 1 file (source only), got %d: %v", len(result), result)
		}
		if result[0] != "/src/Target.swift" {
			t.Errorf("source file should always be kept, got %q", result[0])
		}
	})

	t.Run("source file matched with unclean path", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift"}
		lastUsed := map[string]int64{"/src/Target.swift": 1, "/src/A.swift": 2}
		// sourceFile has extra path components that filepath.Clean normalizes.
		result := evictLRU(tracked, "/src/./Target.swift", 5, lastUsed)
		if len(result) != 1 {
			t.Fatalf("expected 1 file (source only), got %d: %v", len(result), result)
		}
		if result[0] != "/src/Target.swift" {
			t.Errorf("source file should always be kept, got %q", result[0])
		}
	})

	t.Run("missing lastUsed entries treated as zero tick", func(t *testing.T) {
		tracked := []string{"/src/Target.swift", "/src/A.swift", "/src/B.swift"}
		// A has no lastUsed entry (tick=0), B has tick=1 → A evicted first.
		lastUsed := map[string]int64{"/src/Target.swift": 2, "/src/B.swift": 1}
		result := evictLRU(tracked, "/src/Target.swift", 1, lastUsed)
		if len(result) != 2 {
			t.Fatalf("expected 2 files after evicting 1, got %d: %v", len(result), result)
		}
		for _, f := range result {
			if f == "/src/A.swift" {
				t.Error("A.swift should have been evicted (zero tick = oldest)")
			}
		}
	})
}

// buildInfoFixtureV is the minimal previewable source used by the --build-info tests.
const buildInfoFixtureV = `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    V()
}
`

// With --build-info, a thunk compile failure must surface as-is: xcodebuild cannot rebuild
// the app, so the build Runner is never called and the original compile error is returned.
func TestSwitchFile_BuildInfoCompileFailureKeepsOriginalError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sourcePath := writeFixtureFile(t, dir, "V.swift", buildInfoFixtureV)
	analysis.ResetCache()

	errCompile := errors.New("swiftc exploded")
	br := &fakeBuildRunner{}
	pc := ProjectConfig{BuildInfoPath: filepath.Join(dir, "build-info.json")}
	wctx := watchContext{
		sources:   &errSourceLister{err: errCompile},
		toolchain: &errToolchainRunner{err: errCompile},
		build:     br,
	}

	cache := buildTestCache(map[string]*pb.IndexFileData{
		sourcePath: {
			Types: []*pb.IndexTypeInfo{{
				Name: "V", Kind: pb.TypeKind_TYPE_KIND_STRUCT, AccessLevel: "internal",
				InheritedTypes: []string{"View"},
				Members: []*pb.IndexMemberInfo{
					{Name: "body", Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: 4},
				},
			}},
		},
	})
	ws := newTestWatchState(newSharedIndexCache(cache))

	err := switchFile(context.Background(), sourcePath, pc, &build.Settings{ModuleName: "TestModule"}, previewDirs{Thunk: dir}, wctx, ws)
	if !errors.Is(err, errCompile) {
		t.Fatalf("expected the original compile error, got %v", err)
	}
	if br.buildArgs != nil || br.fetchArgs != nil {
		t.Errorf("build Runner must not be called: build=%v fetch=%v", br.buildArgs, br.fetchArgs)
	}
}

// With --build-info, a dependency change cannot be rebuilt; the error must come back before
// any "building" status is sent, or serve clients would stay stuck in that phase.
func TestRebuildPreview_BuildInfoFailsBeforeBuildingStatus(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	br := &fakeBuildRunner{}
	wctx := watchContext{streamID: "s", ew: protocol.NewEventWriter(&buf), build: br}
	pc := ProjectConfig{BuildInfoPath: "/tmp/build-info.json"}
	ws := newTestWatchState(nil)

	_, _, err := rebuildPreview(context.Background(), "/tmp/V.swift", "0", ws.target, pc, &build.Settings{}, previewDirs{}, wctx, ws)
	if !errors.Is(err, build.ErrRebuildUnsupported) {
		t.Fatalf("expected ErrRebuildUnsupported, got %v", err)
	}
	if events := collectEvents(t, &buf); len(events) != 0 {
		t.Errorf("no status event expected, got %d", len(events))
	}
	if br.buildArgs != nil || br.fetchArgs != nil {
		t.Errorf("build Runner must not be called")
	}
}
