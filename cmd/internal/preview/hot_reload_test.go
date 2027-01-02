package preview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
)

func TestReload_TellsThatItCompiles(t *testing.T) {
	t.Parallel()
	var events eventLog
	p := &livePreview{ws: newTestWatchState(nil), streamClient: streamClient{"s", events.emit}}
	_ = p.reload(context.Background(), thunkJob{}, &reloadPlan{target: &previewTarget{}}) // fails, because there are no types
	if phases := events.phases("s"); len(phases) == 0 || phases[0] != "compiling_thunk" {
		t.Errorf("phases = %q, want compiling_thunk first", phases)
	}
}

// newTestWatchState returns the state for an app without any source files.
func newTestWatchState(indexCache *sharedIndexCache) *watchState {
	thunk := &launchThunk{target: &previewTarget{code: readBaseline(nil)}, code: readBaseline(nil)}
	return newWatchState(thunk, nil, "0", indexCache, &buildLog{}, 0, 0)
}

func TestSwitchFile_NonexistentPath(t *testing.T) {
	t.Parallel()
	pc, _ := NewProjectConfig("dummy.xcodeproj", "", "Scheme", "")
	p := &livePreview{pc: pc, bs: &build.Settings{}, ws: newTestWatchState(nil)}

	err := p.switchFile(context.Background(), "/nonexistent/path/File.swift", 0)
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

	pc, _ := NewProjectConfig(filepath.Join(dir, "dummy.xcodeproj"), "", "Scheme", "")
	errFake := errors.New("cancelled")
	p := &livePreview{
		pc:   pc,
		bs:   &build.Settings{ModuleName: "TestModule"},
		dirs: previewDirs{Thunk: dir},
		runners: runners{
			sources:   &errSourceLister{err: errFake},
			toolchain: &errToolchainRunner{err: errFake},
		},
		ws: newTestWatchState(nil),
	}

	// Cancel the context before calling switchFile.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := p.switchFile(ctx, sourcePath, 0)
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
	p := &livePreview{
		pc:   ProjectConfig{BuildInfoPath: filepath.Join(dir, "build-info.json")},
		bs:   &build.Settings{ModuleName: "TestModule"},
		dirs: previewDirs{Thunk: dir},
		runners: runners{
			sources:   &errSourceLister{err: errCompile},
			toolchain: &errToolchainRunner{err: errCompile},
			build:     br,
		},
		ws: newTestWatchState(newSharedIndexCache(cache)),
	}

	err := p.switchFile(context.Background(), sourcePath, 0)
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
	var events eventLog
	br := &fakeBuildRunner{}
	p := &livePreview{
		pc:           ProjectConfig{BuildInfoPath: "/tmp/build-info.json"},
		bs:           &build.Settings{},
		runners:      runners{build: br},
		ws:           newTestWatchState(nil),
		streamClient: streamClient{"s", events.emit},
	}

	_, _, err := p.rebuildPreview(context.Background(), p.ws.target, "0")
	if !errors.Is(err, build.ErrRebuildUnsupported) {
		t.Fatalf("expected ErrRebuildUnsupported, got %v", err)
	}
	if got := events.all(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
	if br.buildArgs != nil || br.fetchArgs != nil {
		t.Errorf("build Runner must not be called")
	}
}
