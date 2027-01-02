package preview

import (
	"context"
	"fmt"
	"github.com/k-kohey/axe/internal/preview/build"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// --- Fake ToolchainRunner (for parent tests that need nop toolchain) ---

type fakeToolchainRunner struct {
	sdkPathResult string
	sdkPathErr    error

	compileSwiftErr error
	compileCErr     error
	codesignErr     error

	compileSwiftArgs []string
	compileCArgs     []string
	codesignPath     string
	callOrder        []string
}

func (f *fakeToolchainRunner) SDKPath(_ context.Context, _ string) (string, error) {
	f.callOrder = append(f.callOrder, "SDKPath")
	if f.sdkPathErr != nil {
		return "", f.sdkPathErr
	}
	return f.sdkPathResult, nil
}

func (f *fakeToolchainRunner) CompileSwift(_ context.Context, args []string) ([]byte, error) {
	f.callOrder = append(f.callOrder, "CompileSwift")
	f.compileSwiftArgs = args
	return nil, f.compileSwiftErr
}

func (f *fakeToolchainRunner) CompileC(_ context.Context, args []string) ([]byte, error) {
	f.callOrder = append(f.callOrder, "CompileC")
	f.compileCArgs = args
	return nil, f.compileCErr
}

func (f *fakeToolchainRunner) Codesign(_ context.Context, path string) error {
	f.callOrder = append(f.callOrder, "Codesign")
	f.codesignPath = path
	return f.codesignErr
}

// buildTestCache creates an IndexStoreCache for test files.
func buildTestCache(entries map[string]*pb.IndexFileData) *analysis.IndexStoreCache {
	return analysis.NewIndexStoreCache(entries, map[string][]string{})
}

func TestModuleNameForSourceUsesIndexStoreModule(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "FeatureView.swift")
	cache := buildTestCache(map[string]*pb.IndexFileData{
		sourcePath: {FilePath: sourcePath, ModuleName: "FeatureUI"},
	})

	if got := moduleNameForSource(sourcePath, "App", cache); got != "FeatureUI" {
		t.Fatalf("moduleNameForSource = %q, want FeatureUI", got)
	}
}

func TestModuleNameForSourceFallsBack(t *testing.T) {
	t.Parallel()
	if got := moduleNameForSource("/missing.swift", "App", buildTestCache(map[string]*pb.IndexFileData{})); got != "App" {
		t.Fatalf("moduleNameForSource fallback = %q, want App", got)
	}
}

func TestThunkJobUsesSourceModule(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "FeatureView.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct FeatureView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    FeatureView()
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	analysis.ResetCache()

	cache := buildTestCache(map[string]*pb.IndexFileData{
		sourcePath: {FilePath: sourcePath, ModuleName: "FeatureUI"},
	})
	files := []analysis.FileThunkData{{
		FileName:   filepath.Base(sourcePath),
		AbsPath:    sourcePath,
		ModuleName: "FeatureUI",
	}}
	bs := &build.Settings{
		ModuleName:       "HostApp",
		BuiltProductsDir: filepath.Join(dir, "Products"),
		DeploymentTarget: "17.0",
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: filepath.Join(dir, "build")},
		Thunk:       filepath.Join(dir, "thunk"),
	}
	tc := &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}

	job := thunkJob{sourceFile: sourcePath, selector: "0", cache: cache, bs: bs, dirs: dirs, toolchain: tc}
	if _, err := job.compile(context.Background(), files); err != nil {
		t.Fatal(err)
	}

	args := strings.Join(tc.compileSwiftArgs, " ")
	if !strings.Contains(args, "-module-name FeatureUI_PreviewReplacement_FeatureView_0") {
		t.Fatalf("compile args should use source module, got:\n%s", args)
	}

	mainPath := filepath.Join(dirs.Thunk, "thunk_0__main.swift")
	mainContent, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainContent), `@_private(sourceFile: "FeatureView.swift") import FeatureUI`) {
		t.Fatalf("main thunk should privately import source module, got:\n%s", string(mainContent))
	}
}

func TestResolveTarget_SourceWithoutViewOrPreview(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	sourcePath := filepath.Join(dir, "NoView.swift")
	if err := os.WriteFile(sourcePath, []byte(`import Foundation

struct Model {
    var name: String
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	analysis.ResetCache()

	// Cache with no View type.
	cache := buildTestCache(map[string]*pb.IndexFileData{
		sourcePath: {
			Types: []*pb.IndexTypeInfo{
				{Name: "Model", Kind: pb.TypeKind_TYPE_KIND_STRUCT, AccessLevel: "internal"},
			},
		},
	})

	job := thunkJob{sourceFile: sourcePath, cache: cache, bs: &build.Settings{}}
	_, err := job.resolveTarget(context.Background(), 0)
	if err == nil {
		t.Fatal("expected error for a file that has nothing to preview")
	}
	// The cause is reported, so that a broken setup does not look like a problem of the file.
	if _, cause := analysis.SourceFile(sourcePath, cache, ""); !strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("error %q does not include the cause %q", err, cause)
	}
}

func TestUpdatePreviews_UpdatesState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	sourcePath := filepath.Join(dir, "V.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    V()
}

#Preview("Dark") {
    V()
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	ws := &watchState{
		target:          &previewTarget{sourceFile: sourcePath},
		previewIndex:    5, // out of range for 2 previews
		previewSelector: "5",
	}

	ws.updatePreviews()

	if len(ws.previewTitles) != 2 {
		t.Errorf("previews = %d, want 2", len(ws.previewTitles))
	}
	// previewIndex was 5, which is >= 2, so it should reset to 0.
	if ws.previewIndex != 0 {
		t.Errorf("previewIndex = %d, want 0 (reset because out of range)", ws.previewIndex)
	}
	if ws.previewSelector != "0" {
		t.Errorf("previewSelector = %q, want \"0\"", ws.previewSelector)
	}
}

func TestUpdatePreviews_NoResetWhenInRange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	sourcePath := filepath.Join(dir, "V.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    V()
}

#Preview("Dark") {
    V()
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	ws := &watchState{
		target:          &previewTarget{sourceFile: sourcePath},
		previewIndex:    1,
		previewSelector: "1",
		previewTitles:   make([]string, 1),
	}

	ws.updatePreviews()

	if len(ws.previewTitles) != 2 {
		t.Errorf("previews = %d, want 2", len(ws.previewTitles))
	}
	// previewIndex 1 is valid for 2 previews, should not reset.
	if ws.previewIndex != 1 {
		t.Errorf("previewIndex = %d, want 1 (still valid)", ws.previewIndex)
	}
}

// writePreviews writes a source file that has a preview for each of titles.
func writePreviews(t *testing.T, path string, titles ...string) {
	t.Helper()
	source := []byte("import SwiftUI\n")
	for _, title := range titles {
		source = fmt.Appendf(source, "#Preview(%q) { Text(\"\") }\n", title)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		t.Fatal(err)
	}
}

// An edit can move the preview that is shown, and its name can look like an index.
func TestUpdatePreviews_KeepsThePreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, selector string
		before         []string   // titles
		start          int        // index
		saves          [][]string // titles after each
		want           int
		wantSelector   string
	}{
		{"number as the title", "2024", []string{"A", "2024"}, 1, [][]string{{"A", "2024"}}, 1, "2024"},
		{"preview before it removed", "C", []string{"A", "B", "C"}, 2, [][]string{{"B", "C"}}, 1, "C"},
		{"preview before it added", "B", []string{"A", "B"}, 1, [][]string{{"New", "A", "B"}}, 2, "B"},
		{"gone during an edit", "B", []string{"A", "B", "C"}, 1, [][]string{{"A", "C"}, {"A", "C", "B"}}, 2, "B"},
		{"last one gone during an edit", "B", []string{"A", "B"}, 1, [][]string{{"A"}, {"A", "B"}}, 1, "B"},
		{"number as the title, gone during an edit", "2024", []string{"A", "2024"}, 1, [][]string{{"A"}, {"2024", "A"}}, 0, "2024"},
		{"index", "1", []string{"A", "B"}, 1, [][]string{{"New", "A", "B"}}, 1, "1"},
		{"index that is gone", "1", []string{"A", "B"}, 1, [][]string{{"A"}}, 0, "0"},
		{"index that is gone from the start", "1", []string{"A"}, 1, [][]string{{"A"}}, 0, "0"},
		{"default", "", []string{"A", "B"}, 0, [][]string{{"New", "A", "B"}}, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "V.swift")
			writePreviews(t, path, tt.before...)
			ws := newTestWatchState(nil)
			ws.adopt(&previewTarget{sourceFile: path, code: readBaseline([]string{path})}, tt.selector)
			if ws.previewIndex != tt.start {
				t.Errorf("starts with preview %d, want %d", ws.previewIndex, tt.start)
			}

			for _, titles := range tt.saves {
				writePreviews(t, path, titles...)
				ws.updatePreviews()
			}

			if ws.previewIndex != tt.want || ws.previewSelector != tt.wantSelector {
				t.Errorf("preview = %d, %q, want %d, %q", ws.previewIndex, ws.previewSelector, tt.want, tt.wantSelector)
			}
		})
	}
}

// Enter can come before the watcher has reported an edit.
func TestHandleNextPreviewCmd_AfterAnEdit(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "V.swift")
	writePreviews(t, path, "A", "B")
	p := newTestPreview(newTestStream("edited"))
	p.ws.adopt(&previewTarget{sourceFile: path, code: readBaseline([]string{path})}, "A")
	writePreviews(t, path, "New", "A", "B")

	p.handleNextPreviewCmd(t.Context())

	if p.ws.previewIndex != 2 || len(p.ws.previewTitles) != 3 {
		t.Errorf("shows preview %d of %d, want the one after A, which is 2 of 3", p.ws.previewIndex, len(p.ws.previewTitles))
	}
}

func TestUpdatePreviews_UnparseableFile(t *testing.T) {
	t.Parallel()
	ws := &watchState{
		target:          &previewTarget{sourceFile: "/nonexistent/file.swift"},
		previewIndex:    1,
		previewSelector: "1",
		previewTitles:   make([]string, 3),
	}

	// Non-existent file → parsePreviewBlocks returns error → state unchanged.
	ws.updatePreviews()

	if len(ws.previewTitles) != 3 {
		t.Errorf("previews = %d, want 3 (unchanged)", len(ws.previewTitles))
	}
	if ws.previewIndex != 1 {
		t.Errorf("previewIndex = %d, want 1 (unchanged)", ws.previewIndex)
	}
	if ws.previewSelector != "1" {
		t.Errorf("previewSelector = %q, want \"1\" (unchanged)", ws.previewSelector)
	}
}

func TestUpdatePreviews_FileWithNoPreviewBlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// File with no #Preview blocks → len(blocks) == 0 → state unchanged.
	sourcePath := filepath.Join(dir, "V.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct V: View {
    var body: some View {
        Text("Hello")
    }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	ws := &watchState{
		target:          &previewTarget{sourceFile: sourcePath},
		previewIndex:    1,
		previewSelector: "1",
		previewTitles:   make([]string, 3),
	}

	ws.updatePreviews()

	if len(ws.previewTitles) != 0 {
		t.Errorf("previews = %d, want 0", len(ws.previewTitles))
	}
	if ws.previewIndex != 1 {
		t.Errorf("previewIndex = %d, want 1 (unchanged)", ws.previewIndex)
	}
}

func TestResolveTarget_SourceAndDependency(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	sourcePath := filepath.Join(dir, "MainView.swift")
	if err := os.WriteFile(sourcePath, []byte(`import SwiftUI

struct MainView: View {
    var body: some View {
        Text("Hello")
    }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	depPath := filepath.Join(dir, "HelperView.swift")
	if err := os.WriteFile(depPath, []byte(`import SwiftUI

struct HelperView: View {
    var body: some View {
        Text("Helper")
    }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	analysis.ResetCache()

	cache := analysis.NewIndexStoreCache(map[string]*pb.IndexFileData{
		sourcePath: {
			ReferencedTypeNames: []string{"HelperView"},
			Types: []*pb.IndexTypeInfo{
				{
					Name: "MainView", Kind: pb.TypeKind_TYPE_KIND_STRUCT, AccessLevel: "internal",
					InheritedTypes: []string{"View"},
					Members: []*pb.IndexMemberInfo{
						{Name: "body", Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: 4},
					},
				},
			},
		},
		depPath: {
			Types: []*pb.IndexTypeInfo{
				{
					Name: "HelperView", Kind: pb.TypeKind_TYPE_KIND_STRUCT, AccessLevel: "internal",
					InheritedTypes: []string{"View"},
					Members: []*pb.IndexMemberInfo{
						{Name: "body", Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: 4},
					},
				},
			},
		},
	}, map[string][]string{"HelperView": {depPath}})

	job := thunkJob{sourceFile: sourcePath, cache: cache, bs: &build.Settings{}}
	target, err := job.resolveTarget(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := target.paths(), []string{sourcePath, depPath}; !slices.Equal(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if got, want := target.depGraph.Files(), []string{depPath, sourcePath}; !slices.Equal(got, want) {
		t.Errorf("files of the graph = %v, want %v", got, want)
	}
}

// Hot reload cannot show changes of such dependencies, so they must not count as tracked.
func TestResolveTarget_LeavesOutDependenciesWithNothingToReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sourcePath := writeFixtureFile(t, dir, "V.swift", buildInfoFixtureV)
	modelPath := writeFixtureFile(t, dir, "Model.swift", "struct Model {\n    var name: String\n}\n")
	analysis.ResetCache()
	member := func(name string, isComputed bool, line int32) []*pb.IndexMemberInfo {
		return []*pb.IndexMemberInfo{{Name: name, Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: isComputed, Line: line}}
	}
	cache := analysis.NewIndexStoreCache(map[string]*pb.IndexFileData{
		sourcePath: {
			ReferencedTypeNames: []string{"Model", "Deleted"},
			Types:               []*pb.IndexTypeInfo{{Name: "V", InheritedTypes: []string{"View"}, Members: member("body", true, 4)}},
		},
		modelPath: {Types: []*pb.IndexTypeInfo{{Name: "Model", Members: member("name", false, 2)}}},
	}, map[string][]string{"Model": {modelPath}, "Deleted": {filepath.Join(dir, "Deleted.swift")}})

	job := thunkJob{sourceFile: sourcePath, cache: cache, bs: &build.Settings{}}
	target, err := job.resolveTarget(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := target.paths(), []string{sourcePath}; !slices.Equal(got, want) {
		t.Errorf("paths = %v, want %v", got, want)
	}
	if !target.depGraph.Contains(modelPath) {
		t.Error("the dependency has to stay in the graph, or its changes would be ignored")
	}
}

func TestCompileMainOnlyPipelineUsesBuildInfoModuleWithoutIndexStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sourcePath := writeFixtureFile(t, dir, "FeatureView.swift", `import SwiftUI

struct FeatureView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    FeatureView()
}
`)

	bs := &build.Settings{
		ModuleName:       "HostApp",
		SourceModules:    map[string]string{sourcePath: "FeatureUI"},
		BuiltProductsDir: filepath.Join(dir, "Products"),
		DeploymentTarget: "17.0",
	}
	// ProjectDirs.IndexStorePath() points under a directory that does not exist.
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: filepath.Join(dir, "build")},
		Thunk:       filepath.Join(dir, "thunk"),
	}
	tc := &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}

	preview, err := analysis.FindPreview(sourcePath, "0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compileMainOnlyPipeline(context.Background(), sourcePath, bs, dirs, preview, 0, tc); err != nil {
		t.Fatal(err)
	}

	mainContent, err := os.ReadFile(filepath.Join(dirs.Thunk, "thunk_0__main.swift"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainContent), `@_private(sourceFile: "FeatureView.swift") import FeatureUI`) {
		t.Fatalf("main-only thunk should import the BuildInfo source module, got:\n%s", string(mainContent))
	}
	if strings.Contains(string(mainContent), "import HostApp") {
		t.Fatalf("main-only thunk must not import the host app, got:\n%s", string(mainContent))
	}
}
