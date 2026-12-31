package preview

import (
	"context"
	"encoding/json"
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
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	wctx := watchContext{
		serve:    true,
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

func TestSendWatchStatus_NoServeNoEvent(t *testing.T) {
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	wctx := watchContext{
		serve:    false,
		streamID: "stream-a",
		ew:       ew,
	}
	sendWatchStatus(wctx, "building")

	events := collectEvents(t, &buf)
	if len(events) != 0 {
		t.Fatalf("expected no events, got %d", len(events))
	}
}

func TestReloadMultiFile_SendsCompilingStatusInServeMode(t *testing.T) {
	var buf syncBuffer
	wctx := watchContext{
		serve:    true,
		streamID: "stream-a",
		ew:       protocol.NewEventWriter(&buf),
	}
	ws := &watchState{
		reloadCounter:   1,
		previewSelector: "0",
		trackedFiles:    []string{},
	}
	bs := &build.Settings{ModuleName: "TestModule"}

	// Missing types is fine for this test; we only verify that status is emitted.
	_ = reloadMultiFile(context.Background(), "/nonexistent.swift", bs, previewDirs{}, wctx, ws)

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

func TestClassifyChange_BodyOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "V.swift")

	base := `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}
`
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	prevSkeleton, err := analysis.Skeleton(path)
	if err != nil {
		t.Fatal(err)
	}

	// Change only the body content.
	modified := `import SwiftUI

struct V: View {
    var body: some View {
        Text("World")
            .bold()
    }
}
`
	if err := os.WriteFile(path, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	strategy, newSkeleton := classifyChange(path, prevSkeleton)
	if strategy != strategyHotReload {
		t.Errorf("expected strategyHotReload, got %d", strategy)
	}
	if newSkeleton != prevSkeleton {
		t.Errorf("skeleton should not change for body-only edit")
	}
}

func TestClassifyChange_StoredPropertyAdded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "V.swift")

	base := `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}
`
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	prevSkeleton, err := analysis.Skeleton(path)
	if err != nil {
		t.Fatal(err)
	}

	// Add a stored property → structural change.
	modified := `import SwiftUI

struct V: View {
    @State var count = 0

    var body: some View {
        Text("Hello")
    }
}
`
	if err := os.WriteFile(path, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	strategy, newSkeleton := classifyChange(path, prevSkeleton)
	if strategy != strategyRebuild {
		t.Errorf("expected strategyRebuild, got %d", strategy)
	}
	if newSkeleton == prevSkeleton {
		t.Errorf("skeleton should differ for structural change")
	}
}

func TestClassifyChange_FileUnreadable(t *testing.T) {
	strategy, newSkeleton := classifyChange("/nonexistent/path.swift", "abc")
	if strategy != strategyRebuild {
		t.Errorf("expected strategyRebuild for unreadable file, got %d", strategy)
	}
	if newSkeleton != "" {
		t.Errorf("expected empty skeleton for unreadable file, got %q", newSkeleton)
	}
}

func TestClassifyChange_PreviewBodyOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "V.swift")

	base := `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    V()
}
`
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	prevSkeleton, err := analysis.Skeleton(path)
	if err != nil {
		t.Fatal(err)
	}

	// Change only the #Preview body.
	modified := `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    V()
        .preferredColorScheme(.dark)
}
`
	if err := os.WriteFile(path, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	strategy, _ := classifyChange(path, prevSkeleton)
	if strategy != strategyHotReload {
		t.Errorf("expected strategyHotReload for #Preview body change, got %d", strategy)
	}
}

func TestSwitchFile_NonexistentPath(t *testing.T) {
	ws := &watchState{}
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

	ws := &watchState{}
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

func TestReadStdinCommands_JSONServeMode(t *testing.T) {
	// Create a pipe to simulate stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	ch := make(chan stdinCommand, 10)

	// Save and restore os.Stdin.
	origStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()

	go readStdinCommands(ch, true)

	// Write a JSON switchFile command.
	data, _ := json.Marshal(stdinCommand{Type: "switchFile", Path: "/path/to/File.swift"})
	_, _ = w.Write(data)
	_, _ = w.WriteString("\n")
	cmd := <-ch
	if cmd.Type != "switchFile" || cmd.Path != "/path/to/File.swift" {
		t.Errorf("expected switchFile command, got %+v", cmd)
	}

	// Write a JSON tap command.
	data, _ = json.Marshal(stdinCommand{Type: "tap", X: 0.5, Y: 0.3})
	_, _ = w.Write(data)
	_, _ = w.WriteString("\n")
	cmd = <-ch
	if cmd.Type != "tap" || cmd.X != 0.5 || cmd.Y != 0.3 {
		t.Errorf("expected tap command, got %+v", cmd)
	}

	// Write a JSON swipe command.
	data, _ = json.Marshal(stdinCommand{Type: "swipe", StartX: 0.1, StartY: 0.2, EndX: 0.8, EndY: 0.9, Duration: 0.5})
	_, _ = w.Write(data)
	_, _ = w.WriteString("\n")
	cmd = <-ch
	if cmd.Type != "swipe" || cmd.StartX != 0.1 || cmd.EndX != 0.8 || cmd.Duration != 0.5 {
		t.Errorf("expected swipe command, got %+v", cmd)
	}

	// Write a JSON text command.
	data, _ = json.Marshal(stdinCommand{Type: "text", Value: "hello"})
	_, _ = w.Write(data)
	_, _ = w.WriteString("\n")
	cmd = <-ch
	if cmd.Type != "text" || cmd.Value != "hello" {
		t.Errorf("expected text command, got %+v", cmd)
	}

	// Write a JSON nextPreview command.
	data, _ = json.Marshal(stdinCommand{Type: "nextPreview"})
	_, _ = w.Write(data)
	_, _ = w.WriteString("\n")
	cmd = <-ch
	if cmd.Type != "nextPreview" {
		t.Errorf("expected nextPreview command, got %+v", cmd)
	}

	// Empty line → nextPreview.
	_, _ = w.WriteString("\n")
	cmd = <-ch
	if cmd.Type != "nextPreview" {
		t.Errorf("expected nextPreview for empty line, got %+v", cmd)
	}

	_ = w.Close()
}

func TestReadStdinCommands_LegacyServeMode(t *testing.T) {
	// Test that non-JSON lines in serve mode fallback to switchFile.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	ch := make(chan stdinCommand, 10)

	origStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()

	go readStdinCommands(ch, true)

	// Non-JSON line in serve mode → legacy file path switchFile.
	_, _ = w.WriteString("/path/to/File.swift\n")
	cmd := <-ch
	if cmd.Type != "switchFile" || cmd.Path != "/path/to/File.swift" {
		t.Errorf("expected legacy switchFile, got %+v", cmd)
	}

	_ = w.Close()
}

func TestReadStdinCommands_NonServeMode(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	ch := make(chan stdinCommand, 10)

	origStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()

	go readStdinCommands(ch, false)

	// In non-serve mode, any input → nextPreview.
	_, _ = w.WriteString("/path/to/File.swift\n")
	cmd := <-ch
	if cmd.Type != "nextPreview" {
		t.Errorf("expected nextPreview in non-serve mode, got %+v", cmd)
	}

	_ = w.Close()
}

func TestClassifyChange_ImportAdded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "V.swift")

	base := `import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}
`
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	prevSkeleton, err := analysis.Skeleton(path)
	if err != nil {
		t.Fatal(err)
	}

	modified := `import SwiftUI
import MapKit

struct V: View {
    var body: some View {
        Text("Hello")
    }
}
`
	if err := os.WriteFile(path, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	strategy, _ := classifyChange(path, prevSkeleton)
	if strategy != strategyRebuild {
		t.Errorf("expected strategyRebuild for import addition, got %d", strategy)
	}
}

func TestEvictLRU(t *testing.T) {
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

func TestTryIncrementalReload_BuildingInProgress(t *testing.T) {
	ws := &watchState{
		building:     true,
		trackedFiles: []string{"/src/Target.swift"},
	}
	result := tryIncrementalReload(
		context.Background(),
		[]string{"/src/New.swift"},
		"/src/Target.swift",
		ProjectConfig{},
		&build.Settings{},
		previewDirs{},
		watchContext{},
		ws,
	)
	if result {
		t.Error("expected false when building is in progress")
	}
}

func TestTryIncrementalReload_StaleThreshold(t *testing.T) {
	ws := &watchState{
		incrementalCount: defaultStaleThreshold,
		trackedFiles:     []string{"/src/Target.swift"},
	}
	result := tryIncrementalReload(
		context.Background(),
		[]string{"/src/New.swift"},
		"/src/Target.swift",
		ProjectConfig{},
		&build.Settings{},
		previewDirs{},
		watchContext{},
		ws,
	)
	if result {
		t.Error("expected false when stale threshold reached")
	}
}

func TestTryIncrementalReload_NilDepGraph(t *testing.T) {
	ws := &watchState{
		trackedFiles: []string{"/src/Target.swift"},
		skeletonMap:  map[string]string{"/src/Target.swift": "h1"},
		depGraph:     nil,
	}
	result := tryIncrementalReload(
		context.Background(),
		[]string{"/src/New.swift"},
		"/src/Target.swift",
		ProjectConfig{},
		&build.Settings{},
		previewDirs{},
		watchContext{},
		ws,
	)
	if result {
		t.Error("expected false when depGraph is nil")
	}
}

func TestTryIncrementalReload_AllFilesAlreadyTracked(t *testing.T) {
	ws := &watchState{
		trackedFiles: []string{"/src/Target.swift", "/src/A.swift"},
		skeletonMap:  map[string]string{"/src/Target.swift": "h1", "/src/A.swift": "h2"},
		depGraph:     analysis.NewDependencyGraph([]string{"/src/Target.swift", "/src/A.swift"}),
		lastUsed:     make(map[string]int64),
	}
	result := tryIncrementalReload(
		context.Background(),
		[]string{"/src/A.swift"}, // already tracked
		"/src/Target.swift",
		ProjectConfig{},
		&build.Settings{},
		previewDirs{},
		watchContext{},
		ws,
	)
	if !result {
		t.Error("expected true when all files already tracked (no-op)")
	}
}

func TestTryIncrementalReload_OutsideDepGraph(t *testing.T) {
	ws := &watchState{
		trackedFiles: []string{"/src/Target.swift"},
		skeletonMap:  map[string]string{"/src/Target.swift": "h1"},
		depGraph:     analysis.NewDependencyGraph([]string{"/src/Target.swift", "/src/A.swift"}),
		lastUsed:     make(map[string]int64),
	}
	// /src/Unrelated.swift is not in the dep graph.
	result := tryIncrementalReload(
		context.Background(),
		[]string{"/src/Unrelated.swift"},
		"/src/Target.swift",
		ProjectConfig{},
		&build.Settings{},
		previewDirs{},
		watchContext{},
		ws,
	)
	if !result {
		t.Error("expected true when all dep files are outside graph (filtered to no-op)")
	}
}

func TestStdinCommand_JSONRoundtrip(t *testing.T) {
	tests := []stdinCommand{
		{Type: "switchFile", Path: "/path/to/file.swift"},
		{Type: "nextPreview"},
		{Type: "tap", X: 0.5, Y: 0.3},
		{Type: "swipe", StartX: 0.1, StartY: 0.2, EndX: 0.9, EndY: 0.8, Duration: 0.5},
		{Type: "text", Value: "hello world"},
	}

	for _, tc := range tests {
		data, err := json.Marshal(tc)
		if err != nil {
			t.Fatalf("marshal %+v: %v", tc, err)
		}

		var got stdinCommand
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("unmarshal %s: %v", data, err)
		}

		if got.Type != tc.Type {
			t.Errorf("type mismatch: got %q, want %q", got.Type, tc.Type)
		}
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
	ws := &watchState{indexCache: newSharedIndexCache(cache)}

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
func TestRebuildAndRelaunch_BuildInfoFailsBeforeBuildingStatus(t *testing.T) {
	var buf syncBuffer
	br := &fakeBuildRunner{}
	wctx := watchContext{serve: true, streamID: "s", ew: protocol.NewEventWriter(&buf), build: br}
	pc := ProjectConfig{BuildInfoPath: "/tmp/build-info.json"}
	ws := &watchState{}

	err := rebuildAndRelaunch(context.Background(), "/tmp/V.swift", pc, &build.Settings{}, previewDirs{}, wctx, ws)
	if !errors.Is(err, build.ErrRebuildUnsupported) {
		t.Fatalf("expected ErrRebuildUnsupported, got %v", err)
	}
	if events := collectEvents(t, &buf); len(events) != 0 {
		t.Errorf("no status event expected, got %d", len(events))
	}
	if ws.building {
		t.Error("building flag must not be left set")
	}
	if br.buildArgs != nil || br.fetchArgs != nil {
		t.Errorf("build Runner must not be called")
	}
}
