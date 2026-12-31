package preview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

const (
	hogeSource = `import SwiftUI

struct HogeView: View {
    var body: some View {
        Text(title)
    }
    var title: String {
        "a"
    }
}

#Preview {
    HogeView()
}
`
	fugaSource = `import SwiftUI

struct FugaView: View {
    var body: some View {
        Text("fuga")
    }
}

#Preview {
    FugaView()
}

#Preview("Second") {
    FugaView()
}
`
)

// watchFixture is a project with fake tools. It records what the watch loop makes them do.
type watchFixture struct {
	t        *testing.T
	pc       ProjectConfig
	bs       *build.Settings
	dirs     previewDirs
	copier   FileCopier
	cache    *sharedIndexCache
	hogePath string
	fugaPath string
	events   syncBuffer

	mu sync.Mutex
	// buildErr and rejectThunk decide the outcome of builds and of thunk compilations. The
	// latter gets the sources of the thunk and returns swiftc's output ("" = success).
	buildErr    error
	rejectThunk func(thunks string) string
	actions     []string // "build", "launch" and "reload", in order
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	root := t.TempDir()
	pc, bs, copier := setupSimRuntimeStreamTestProject(t, root)
	// Not below root, because socket paths have a small maximum length.
	socketDir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	f := &watchFixture{
		t: t, pc: pc, bs: bs, copier: copier,
		dirs: previewDirs{
			ProjectDirs: build.ProjectDirs{Root: root, Build: filepath.Join(root, "build")},
			Thunk:       filepath.Join(root, "thunk"),
			Staging:     filepath.Join(root, "staging"),
			Socket:      filepath.Join(socketDir, "s.sock"),
		},
		hogePath: writeFixtureFile(t, root, "HogeView.swift", hogeSource),
		fugaPath: writeFixtureFile(t, root, "FugaView.swift", fugaSource),
	}
	view := func(name string, members ...*pb.IndexMemberInfo) *pb.IndexFileData {
		return &pb.IndexFileData{Types: []*pb.IndexTypeInfo{{
			Name: name, Kind: pb.TypeKind_TYPE_KIND_STRUCT, InheritedTypes: []string{"View"}, Members: members,
		}}}
	}
	property := func(name string, line int32) *pb.IndexMemberInfo {
		return &pb.IndexMemberInfo{Name: name, Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: line}
	}
	f.cache = newSharedIndexCache(buildTestCache(map[string]*pb.IndexFileData{
		f.hogePath: view("HogeView", property("body", 4), property("title", 7)),
		f.fugaPath: view("FugaView", property("body", 4)),
	}))
	startFakeSocket(t, f.dirs.Socket, func(string) { f.record("reload") })
	return f
}

func (f *watchFixture) record(action string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action)
}

func (f *watchFixture) set(buildErr error, rejectThunk func(string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buildErr, f.rejectThunk = buildErr, rejectThunk
}

// BuildRunner
func (f *watchFixture) FetchBuildSettings(context.Context, []string) ([]byte, error) { return nil, nil }
func (f *watchFixture) Build(context.Context, []string) ([]byte, error) {
	f.record("build")
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil, f.buildErr
}

// ToolchainRunner
func (f *watchFixture) SDKPath(context.Context, string) (string, error)    { return "/fake/sdk", nil }
func (f *watchFixture) CompileC(context.Context, []string) ([]byte, error) { return nil, nil }
func (f *watchFixture) Codesign(context.Context, string) error             { return nil }
func (f *watchFixture) CompileSwift(_ context.Context, args []string) ([]byte, error) {
	f.mu.Lock()
	reject := f.rejectThunk
	f.mu.Unlock()
	var thunks strings.Builder
	for _, arg := range args {
		if strings.HasSuffix(arg, ".swift") {
			source, err := os.ReadFile(arg)
			if err != nil {
				return nil, err
			}
			thunks.Write(source)
		}
	}
	if reject != nil {
		if output := reject(thunks.String()); output != "" {
			return []byte(output), errors.New("exit status 1")
		}
	}
	return nil, touchOutputFile(args)
}

func (f *watchFixture) launchConfig(justBuilt bool) launchThunkConfig {
	return launchThunkConfig{
		sourceFile: f.hogePath, selector: "0", pc: f.pc, bs: f.bs, dirs: f.dirs, indexCache: f.cache,
		build: f, toolchain: f, justBuilt: justBuilt, onStatus: func(string) {},
	}
}

// watch launches the preview and runs the event loop for it. It returns a function that edits
// a file and waits until the loop has reacted with exactly the wanted actions.
func (f *watchFixture) watch(justBuilt bool) (edit func(path, source string, want ...string), ws *watchState) {
	f.t.Helper()
	thunk, err := compileLaunchThunk(f.t.Context(), f.launchConfig(justBuilt))
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.actions = nil
	f.mu.Unlock()

	ws = newWatchState(thunk, "0", f.cache, 32, 0)
	changes := make(chan string, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(done)
		_ = runEventLoop(ctx, &eventLoopConfig{
			sourceFile: f.hogePath, pc: f.pc, bs: f.bs, dirs: f.dirs, ws: ws, fileChangeCh: changes,
			wctx: watchContext{
				serve: true, streamID: "s", ew: protocol.NewEventWriter(&f.events),
				build: f, toolchain: f, copier: f.copier,
				app: &fakeAppRunner{onLaunch: func() { f.record("launch") }},
			},
		})
	}()
	f.t.Cleanup(func() { cancel(); <-done })

	return func(path, source string, want ...string) {
		f.t.Helper()
		f.mu.Lock()
		f.actions = nil
		f.mu.Unlock()
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			f.t.Fatal(err)
		}
		changes <- path

		taken := func() []string {
			f.mu.Lock()
			defer f.mu.Unlock()
			return slices.Clone(f.actions)
		}
		deadline := time.Now().Add(10 * time.Second)
		for len(taken()) < len(want) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(700 * time.Millisecond) // longer than the debounce delays, to notice extra actions
		if got := taken(); !slices.Equal(got, want) {
			f.t.Fatalf("actions = %v, want %v", got, want)
		}
	}, ws
}

// errorAt is swiftc output with an error at a line of path.
func errorAt(path string, line int) string {
	return fmt.Sprintf("%s:%d:5: error: something is wrong\n", path, line)
}

// rejectTitle fails thunks that replace HogeView.title.
func (f *watchFixture) rejectTitle(thunks string) string {
	if strings.Contains(thunks, "__preview__title") {
		return errorAt(f.hogePath, 8)
	}
	return ""
}

// rejectReplacements fails every thunk except one that only shows the #Preview.
func rejectReplacements(thunks string) string {
	if strings.Contains(thunks, "@_dynamicReplacement") {
		return "error: something is wrong\n"
	}
	return ""
}

// ambiguousTitle is an edited hogeSource. The index has one title, and the new lines in body hide
// which one that is.
var ambiguousTitle = strings.NewReplacer(
	"Text(title)", "\n\nText(title)",
	"    var title", "    #if HOGE\n    var title: String { \"b\" }\n    #else\n    var title",
	"\"a\"\n    }\n", "\"a\"\n    }\n    #endif\n",
).Replace(hogeSource)

func TestCompileLaunchThunk(t *testing.T) {
	errBuild := errors.New("broken project")
	errThunk := func(string) string { return "error: something is wrong\n" }
	tests := []struct {
		name      string
		source    string // of HogeView.swift ("" = as it was built)
		justBuilt bool
		buildInfo bool
		strict    bool
		buildErr  error
		reject    func(f *watchFixture) func(string) string

		wantActions []string
		wantMembers int
		wantStale   bool
		wantErr     string
	}{
		{name: "reused app matches the source", wantMembers: 2},
		{
			name: "reused app may contain another declaration", source: ambiguousTitle,
			wantActions: []string{"build"}, wantMembers: 1,
		},
		{
			name: "ambiguous member without a rebuild", source: ambiguousTitle, buildInfo: true,
			wantMembers: 1,
		},
		{
			name: "strict does not exclude ambiguous members", source: ambiguousTitle, justBuilt: true, strict: true,
			wantErr: "HogeView.title",
		},
		{
			name: "reused app is outdated",
			reject: func(f *watchFixture) func(string) string {
				return func(string) string {
					if f.taken("build") {
						return ""
					}
					return errorAt(f.hogePath, 8)
				}
			},
			wantActions: []string{"build"}, wantMembers: 2,
		},
		{
			name: "failing member is excluded", justBuilt: true,
			reject:      func(f *watchFixture) func(string) string { return f.rejectTitle },
			wantMembers: 1,
		},
		{
			name: "failing member is excluded without a rebuild", buildInfo: true,
			reject:      func(f *watchFixture) func(string) string { return f.rejectTitle },
			wantMembers: 1,
		},
		{
			name: "error without a location", justBuilt: true,
			reject:      func(*watchFixture) func(string) string { return rejectReplacements },
			wantMembers: 0,
		},
		{
			name: "strict does not exclude", justBuilt: true, strict: true,
			reject:  func(f *watchFixture) func(string) string { return f.rejectTitle },
			wantErr: "something is wrong",
		},
		{
			name: "thunk never compiles", justBuilt: true,
			reject:  func(*watchFixture) func(string) string { return errThunk },
			wantErr: "something is wrong",
		},
		{
			name: "source does not build", buildErr: errBuild,
			reject:      func(*watchFixture) func(string) string { return rejectReplacements },
			wantActions: []string{"build"}, wantMembers: 0, wantStale: true,
		},
		{
			name: "source does not build in strict mode", buildErr: errBuild, strict: true,
			reject:      func(*watchFixture) func(string) string { return rejectReplacements },
			wantActions: []string{"build"}, wantErr: "broken project",
		},
		{
			name: "source does not build and has no usable preview", buildErr: errBuild,
			reject:      func(*watchFixture) func(string) string { return errThunk },
			wantActions: []string{"build"}, wantErr: "broken project",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWatchFixture(t)
			if tt.buildInfo {
				f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
			}
			if tt.source != "" {
				writeFixtureFile(t, f.dirs.Root, "HogeView.swift", tt.source)
			}
			var reject func(string) string
			if tt.reject != nil {
				reject = tt.reject(f)
			}
			f.set(tt.buildErr, reject)
			cfg := f.launchConfig(tt.justBuilt)
			cfg.strict = tt.strict

			thunk, err := compileLaunchThunk(t.Context(), cfg)

			if !slices.Equal(f.actions, tt.wantActions) {
				t.Errorf("actions = %v, want %v", f.actions, tt.wantActions)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := len(thunk.target.files[0].Members()); got != tt.wantMembers {
				t.Errorf("replaced members = %d, want %d", got, tt.wantMembers)
			}
			if thunk.appStale != tt.wantStale {
				t.Errorf("appStale = %v, want %v", thunk.appStale, tt.wantStale)
			}
		})
	}
}

// Members that are left out have to be named, or the user cannot know why editing them rebuilds.
func TestCompileLaunchThunk_ReportsAmbiguousMembers(t *testing.T) {
	f := newWatchFixture(t)
	writeFixtureFile(t, f.dirs.Root, "HogeView.swift", ambiguousTitle)
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = stderr
	_, err = compileLaunchThunk(t.Context(), f.launchConfig(true))
	os.Stderr = original
	_ = stderr.Close()
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HogeView.title (HogeView.swift:10)", "HogeView.title (HogeView.swift:12)"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("output does not contain %q:\n%s", want, output)
		}
	}
}

func (f *watchFixture) taken(action string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.actions, action)
}

// The source does not build when the preview is launched. Fixing it has to bring the preview
// up to date, and hot reload has to work from then on.
func TestWatch_RecoversFromBrokenSourceAtLaunch(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.set(errors.New("does not build"), rejectReplacements)
	edit, ws := f.watch(false)

	edit(f.hogePath, strings.Replace(hogeSource, "HogeView()", "HogeView().bold()", 1), "build")
	// The error may be in any file, also one that the preview does not depend on.
	f.set(nil, nil)
	edit(f.fugaPath, fugaSource+"\n", "build", "launch")
	edit(f.hogePath, strings.Replace(hogeSource, `"a"`, `"b"`, 1), "reload")
	if ws.appStale {
		t.Error("the app is up to date again")
	}
}

func TestWatch_RecoversFromFailedRebuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	withState := strings.Replace(hogeSource, "    var body", "    @State var n = 0\n    var body", 1)

	f.set(errors.New("does not build"), nil)
	edit(f.hogePath, withState, "build")
	events := filterEvents(collectEvents(t, &f.events), "s")
	if phase := events[len(events)-1].StreamStatus["phase"]; phase != "running" {
		t.Errorf("last phase = %v, want running because the previous app still is", phase)
	}

	// Only a body changes, but the app still lacks the property from before.
	f.set(nil, nil)
	edit(f.hogePath, strings.Replace(withState, `"a"`, `"b"`, 1), "build", "launch")
	edit(f.hogePath, strings.Replace(withState, `"a"`, `"c"`, 1), "reload")
}

func TestWatch_ExcludedMemberIsRebuilt(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.set(nil, f.rejectTitle)
	edit, _ := f.watch(true)

	newBody := strings.Replace(hogeSource, "Text(title)", "Text(title).bold()", 1)
	edit(f.hogePath, newBody, "reload")
	edit(f.hogePath, strings.Replace(newBody, `"a"`, `"b"`, 1), "build", "launch")
}

// An app that is described by build info cannot be rebuilt. The edits that need it are reported,
// and the members that the app contains can still be hot-reloaded afterwards.
func TestWatch_BuildInfoKeepsHotReloading(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.set(nil, f.rejectTitle)
	edit, _ := f.watch(true)
	var thunk string
	f.set(nil, func(thunks string) string {
		thunk = thunks
		return f.rejectTitle(thunks)
	})

	withMember := strings.Replace(hogeSource, "    var body", "    var other: String { \"other\" }\n    var body", 1)
	edit(f.hogePath, withMember)
	edit(f.hogePath, strings.Replace(withMember, "Text(title)", "Text(title).bold()", 1), "reload")

	if !strings.Contains(thunk, "Text(title).bold()") || strings.Count(thunk, "@_dynamicReplacement") != 1 {
		t.Errorf("the thunk has to replace body and nothing else:\n%s", thunk)
	}
}

func TestWatch_FailedHotReload(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	rejectNew := func(thunks string) string {
		if strings.Contains(thunks, "NewView()") && !f.taken("build") {
			return errorAt(f.hogePath, 5)
		}
		return ""
	}
	f.set(nil, rejectNew)
	usesNew := strings.Replace(hogeSource, "Text(title)", "NewView()", 1)

	// A mistake is only reported, and correcting it hot-reloads.
	edit(f.hogePath, usesNew)
	edit(f.hogePath, strings.Replace(hogeSource, `"a"`, `"b"`, 1), "reload")

	// With a new file around, the edit may be fine and need code that is not built yet.
	edit(filepath.Join(f.dirs.Root, "NewView.swift"), "import SwiftUI\n")
	edit(f.hogePath, usesNew, "build", "launch")
}

func TestSwitchFile_RebuildsForNewFile(t *testing.T) {
	f := newWatchFixture(t)
	_, ws := f.watch(true)
	f.set(nil, func(string) string {
		if f.taken("build") {
			return ""
		}
		return errorAt(f.fugaPath, 5)
	})
	wctx := watchContext{build: f, toolchain: f, copier: f.copier, app: &fakeAppRunner{}}

	if err := switchFile(t.Context(), f.fugaPath, f.pc, f.bs, f.dirs, wctx, ws); err != nil {
		t.Fatal(err)
	}
	if want := []string{f.fugaPath}; !slices.Equal(ws.trackedFiles, want) {
		t.Errorf("trackedFiles = %v, want %v", ws.trackedFiles, want)
	}
	if ws.previewCount != 2 {
		t.Errorf("previewCount = %d, want 2", ws.previewCount)
	}
}

// Nothing in the changed dependency can be replaced, so hot reload would silently not show it.
func TestTryIncrementalReload_NothingReplaceable(t *testing.T) {
	f := newWatchFixture(t)
	_, ws := f.watch(true)
	model := writeFixtureFile(t, f.dirs.Root, "Model.swift", "struct Model { static let title = \"a\" }\n")
	ws.depGraph = analysis.NewDependencyGraph([]string{f.hogePath, model})

	if tryIncrementalReload(t.Context(), []string{model}, f.hogePath, f.pc, f.bs, f.dirs, watchContext{toolchain: f}, ws) {
		t.Error("expected a rebuild to be requested")
	}
}

// The last build contains one of two declarations, and the edit hides which one.
func TestTryIncrementalReload_AmbiguousMember(t *testing.T) {
	f := newWatchFixture(t)
	_, ws := f.watch(true)
	ws.depGraph = analysis.NewDependencyGraph([]string{f.hogePath, f.fugaPath})
	writeFixtureFile(t, f.dirs.Root, "FugaView.swift", `import SwiftUI

struct FugaView: View {
    #if HOGE
    var body: some View { Text("a") }
    #else
    var body: some View { Text("b") }
    #endif
}
`)
	analysis.ResetCache()

	if tryIncrementalReload(t.Context(), []string{f.fugaPath}, f.hogePath, f.pc, f.bs, f.dirs, watchContext{toolchain: f}, ws) {
		t.Error("expected a rebuild to be requested")
	}
}

// The rebuild that follows a failed incremental reload does not report a phase with
// --build-info, so the reload itself must not leave clients in the compiling phase.
func TestTryIncrementalReload_FailureEndsCompilingPhase(t *testing.T) {
	f := newWatchFixture(t)
	_, ws := f.watch(true)
	ws.depGraph = analysis.NewDependencyGraph([]string{f.hogePath, f.fugaPath})
	f.set(nil, func(string) string { return errorAt(f.fugaPath, 5) })
	wctx := watchContext{toolchain: f, serve: true, streamID: "s", ew: protocol.NewEventWriter(&f.events)}

	if tryIncrementalReload(t.Context(), []string{f.fugaPath}, f.hogePath, f.pc, f.bs, f.dirs, wctx, ws) {
		t.Fatal("expected the reload to fail")
	}
	var phases []any
	for _, e := range filterEvents(collectEvents(t, &f.events), "s") {
		phases = append(phases, e.StreamStatus["phase"])
	}
	if want := []any{"compiling_thunk", "running"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %v, want %v", phases, want)
	}
}

func TestCanHotReload(t *testing.T) {
	t.Parallel()
	const source = `import SwiftUI

struct HogeView: View {
    var body: some View {
        Text("a")
    }
    func title() -> String {
        "a"
    }
    static func title() -> String {
        "static"
    }
}

#Preview {
    HogeView()
}
`
	tests := []struct {
		name     string
		module   string
		old, new string
		want     bool
	}{
		{"nothing", "App", "", "", true},
		{"replaced body", "App", `Text("a")`, `Text("b")`, true},
		{"preview body", "App", "HogeView()\n", "HogeView().bold()\n", true},
		{"body that is not replaced", "App", "        \"a\"\n", "        \"b\"\n", false},
		{"static body", "App", "        \"static\"\n", "        \"b\"\n", false},
		{"stored property", "App", "    var body", "    @State var n = 0\n    var body", false},
		{"import", "App", "import SwiftUI\n", "import SwiftUI\nimport MapKit\n", false},
		{"condition", "App", `Text("a")`, "#if HOGE\nText(\"a\")\n#endif", true},
		{"condition in a package", "Library", `Text("a")`, "#if HOGE\nText(\"a\")\n#endif", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFixtureFile(t, t.TempDir(), "HogeView.swift", source)
			body := &pb.IndexMemberInfo{Name: "body", Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: 4}
			file, err := analysis.DependencyFile(path, buildTestCache(map[string]*pb.IndexFileData{
				path: {ModuleName: tt.module, Types: []*pb.IndexTypeInfo{{Name: "HogeView", Members: []*pb.IndexMemberInfo{body}}}},
			}), "App")
			if err != nil {
				t.Fatal(err)
			}
			ws := &watchState{
				trackedFiles: []string{path},
				files:        map[string]analysis.FileThunkData{path: file},
				snapshots:    takeSnapshots([]string{path}),
			}
			if err := os.WriteFile(path, []byte(strings.Replace(source, tt.old, tt.new, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := ws.canHotReload(); got != tt.want {
				t.Errorf("canHotReload() = %v, want %v", got, tt.want)
			}
			ws.appStale = true
			if ws.canHotReload() {
				t.Error("a stale app must be rebuilt")
			}
		})
	}
	if (&watchState{trackedFiles: []string{"/nonexistent.swift"}}).canHotReload() {
		t.Error("an unreadable file must be rebuilt")
	}
}

// Files that every build writes must not keep triggering rebuilds, but an edit during a build
// must not get lost.
func TestRelevantChange_FilesWrittenDuringBuild(t *testing.T) {
	t.Parallel()
	path := writeFixtureFile(t, t.TempDir(), "Generated.swift", "let a = 1\n")
	ws := &watchState{}
	build := func(writes bool) {
		ws.buildCount++
		ws.buildStart = time.Now()
		if writes {
			if err := os.WriteFile(path, fmt.Appendf(nil, "let a = %d\n", ws.buildCount), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ws.buildEnd = time.Now()
	}

	build(true)
	if !ws.relevantChange(path) {
		t.Error("the first write may be an edit")
	}
	build(true)
	for range 2 { // one write can cause several events
		if ws.relevantChange(path) {
			t.Error("a file written by consecutive builds is generated")
		}
	}
	build(false)
	time.Sleep(time.Millisecond)
	if err := os.WriteFile(path, []byte("let a = 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ws.relevantChange(path) {
		t.Error("an edit outside of a build is relevant")
	}
}
