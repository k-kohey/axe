package preview

import (
	"context"
	"errors"
	"github.com/k-kohey/axe/internal/preview/build"
	"os"
	"path/filepath"
	"slices"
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
func (e *errSourceLister) IgnoredDirs(ctx context.Context, _ string, _ []string) ([]string, error) {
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
	wctx := watchContext{runners: runners{
		sources:   &errSourceLister{err: errFake},
		toolchain: &errToolchainRunner{err: errFake},
	}}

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
	// From the most to the least recently used, except for the source file. D was never used.
	tracked := []string{"/src/A.swift", "/src/B.swift", "/src/Target.swift", "/src/C.swift", "/src/D.swift"}
	lastUsed := map[string]int64{"/src/A.swift": 4, "/src/B.swift": 3, "/src/C.swift": 2, "/src/Target.swift": 1}
	for name, tt := range map[string]struct {
		source string
		evict  int
		want   []string
	}{
		"nothing":                         {source: "/src/Target.swift", evict: 0, want: tracked},
		"negative":                        {source: "/src/Target.swift", evict: -1, want: tracked},
		"the one that was never used":     {source: "/src/Target.swift", evict: 1, want: tracked[:4]},
		"the two that are longest unused": {source: "/src/Target.swift", evict: 2, want: tracked[:3]},
		"never the source":                {source: "/src/Target.swift", evict: 9, want: tracked[2:3]},
		"source with another spelling":    {source: "/src/./Target.swift", evict: 9, want: tracked[2:3]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := evictLRU(slices.Clone(tracked), tt.source, tt.evict, lastUsed); !slices.Equal(got, tt.want) {
				t.Errorf("kept %q, want %q", got, tt.want)
			}
		})
	}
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
	wctx := watchContext{runners: runners{
		sources:   &errSourceLister{err: errCompile},
		toolchain: &errToolchainRunner{err: errCompile},
		build:     br,
	}}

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
	wctx := watchContext{streamID: "s", ew: protocol.NewEventWriter(&buf), runners: runners{build: br}}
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
