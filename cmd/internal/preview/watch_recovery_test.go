package preview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
	previewpb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/remote"
	"github.com/k-kohey/axe/internal/preview/watch"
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
	app      *fakeAppRunner
	cache    *sharedIndexCache
	log      *buildLog
	hogePath string
	fugaPath string
	source   string // the previewed file, hogePath by default
	events   eventLog

	maxThunkFiles int

	index   map[string]*pb.IndexFileData // of the last build
	typeMap map[string][]string

	// Sources of events for the loops that watch starts.
	changes  []chan watch.Change // one for each loop
	idle     []chan error        // one for each loop
	switches chan *previewpb.Show
	nexts    chan struct{}
	rebuilds chan struct{}
	checks   chan int64
	rules    chan *nethook.Rules
	stop     func() // stops the last loop, so that its state can be examined

	mu sync.Mutex
	// buildErr and rejectThunk decide the outcome of builds and of thunk compilations. The
	// latter gets the sources of the thunk and returns swiftc's output ("" = success).
	buildErr     error
	rejectThunk  func(thunks string) string
	duringBuild  func(build int) // called while a build is running, with its number
	builds       int
	launchBuilds int      // builds that compileLaunchThunk needed for the last loop
	thunk        string   // sources of the last thunk that compiled
	mountReply   string   // of the loader when it has to show a preview ("" = the app crashes)
	mounting     bool     // the app was launched, and has not been told to show its preview yet
	crashed      bool     // the app no longer answers
	onPing       func()   // called once, when axe asks whether the app answers
	actions      []string // "build", "launch" and "reload", in order
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pc, bs, copier := setupSimRuntimeStreamTestProject(t, root)

	f := &watchFixture{
		t: t, pc: pc, bs: bs, copier: copier,
		app:           &fakeAppRunner{},
		cache:         newSharedIndexCache(nil),
		log:           &buildLog{},
		index:         make(map[string]*pb.IndexFileData),
		typeMap:       make(map[string][]string),
		maxThunkFiles: 32,
		mountReply:    "OK\n",
		switches:      make(chan *previewpb.Show, 1), nexts: make(chan struct{}, 1), rebuilds: make(chan struct{}, 1), checks: make(chan int64, 1), rules: make(chan *nethook.Rules, 1),
		dirs: previewDirs{
			ProjectDirs: build.ProjectDirs{Root: root, Build: filepath.Join(root, "build")},
		},
	}
	f.log.swiftFiles = func() []string {
		files, err := watch.WalkSwiftFiles(root)
		if err != nil {
			t.Error(err)
		}
		return files
	}
	f.writeModule(bs.ModuleName)
	f.newSession()
	f.app.onLaunch = func() { f.record("launch") }
	f.hogePath = f.addView("HogeView", hogeSource, property("body", 4), property("title", 7))
	f.fugaPath = f.addView("FugaView", fugaSource, property("body", 4))
	f.source = f.hogePath
	return f
}

// newSession gives the next loop its own directories, like every stream has them.
func (f *watchFixture) newSession() {
	f.t.Helper()
	// Not below the root of the project, because socket paths have a small maximum length.
	session, err := os.MkdirTemp("", "axe")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = os.RemoveAll(session) })
	f.dirs.Thunk = filepath.Join(session, "thunk")
	f.dirs.Loader = filepath.Join(session, "loader")
	f.dirs.Staging = filepath.Join(session, "staging")
	f.dirs.Socket = filepath.Join(session, "s.sock")
	f.dirs.Storehook = filepath.Join(session, "storehook")
	f.dirs.Remote = remote.SocketPath(session, "remote")
	f.dirs.Storage = filepath.Join(session, "remote.app")
	startFakeSocketCustom(f.t, f.dirs.Socket, func(conn net.Conn) {
		request := bufio.NewScanner(conn)
		if !request.Scan() {
			return // only checks whether the loader is ready
		}
		f.mu.Lock()
		if request.Text() == "PING" {
			onPing := f.onPing
			f.onPing = nil
			if onPing != nil {
				onPing()
			}
			if !f.crashed {
				_, _ = fmt.Fprintln(conn, "OK")
			}
			f.mu.Unlock()
			return
		}
		afterLaunch, reply := f.mounting, f.mountReply
		f.mounting = false
		f.mu.Unlock()
		if !afterLaunch {
			f.record("reload")
		}
		_, _ = fmt.Fprint(conn, reply)
	})
}

// writeModule does what a build does when it has compiled a module.
func (f *watchFixture) writeModule(name string) {
	f.t.Helper()
	dir := filepath.Join(f.bs.BuiltProductsDir, name+".swiftmodule")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	writeFixtureFile(f.t, dir, "arm64.swiftmodule", "")
}

func property(name string, line int32) *pb.IndexMemberInfo {
	return &pb.IndexMemberInfo{Name: name, Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: line}
}

// addView adds the file of a view to the project and to the last build.
func (f *watchFixture) addView(name, source string, members ...*pb.IndexMemberInfo) string {
	f.t.Helper()
	path := writeFixtureFile(f.t, f.dirs.Root, name+".swift", source)
	f.index[path] = &pb.IndexFileData{FilePath: path, Types: []*pb.IndexTypeInfo{{
		Name: name, Kind: pb.TypeKind_TYPE_KIND_STRUCT, InheritedTypes: []string{"View"}, Members: members,
	}}}
	f.typeMap[name] = []string{path}
	f.cache.Set(analysis.NewIndexStoreCache(f.index, f.typeMap))
	return path
}

// refer makes the file at path depend on the view called name.
func (f *watchFixture) refer(path, name string) {
	f.index[path].ReferencedTypeNames = append(f.index[path].ReferencedTypeNames, name)
}

func (f *watchFixture) record(action string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action)
	f.mounting = action == "launch" && f.app.launchErr == nil
	f.crashed = f.crashed && action != "launch"
}

func (f *watchFixture) setMountReply(reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mountReply = reply
}

func (f *watchFixture) set(buildErr error, rejectThunk func(string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buildErr, f.rejectThunk = buildErr, rejectThunk
}

// fail makes builds fail from now on, also the one that is running.
func (f *watchFixture) fail(buildErr error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buildErr = buildErr
}

// BuildRunner
func (f *watchFixture) FetchBuildSettings(context.Context, []string) ([]byte, error) { return nil, nil }
func (f *watchFixture) Build(context.Context, []string) ([]byte, error) {
	f.record("build")
	f.mu.Lock()
	f.builds++
	build, duringBuild := f.builds, f.duringBuild
	f.mu.Unlock()
	if duringBuild != nil {
		duringBuild(build)
	}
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
	f.mu.Lock()
	f.thunk = thunks.String()
	f.mu.Unlock()
	return nil, touchOutputFile(args)
}

func (f *watchFixture) launchConfig(justBuilt bool) launchConfig {
	if justBuilt && f.log.succeeded == nil {
		f.log.expect(f.source)
		f.log.finish(f.log.begin(&baseline{}), nil)
	}
	return launchConfig{
		opts: Options{PC: f.pc}, runners: runners{build: f, toolchain: f},
		sourceFile: f.source, selector: "0", bs: f.bs, dirs: f.dirs, indexCache: f.cache,
		builds: f.log, justBuilt: justBuilt,
	}
}

// buildApp builds the app like the first stream of a session does. Meanwhile, duringBuild is called.
func (f *watchFixture) buildApp(duringBuild func()) {
	f.t.Helper()
	f.duringBuild = func(int) {
		duringBuild()
		time.Sleep(time.Millisecond)
		f.appBuiltNow()
	}
	err := build.Run(f.t.Context(), f.pc, f.dirs.ProjectDirs, f.log.runner(f))
	f.duringBuild = nil
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = nil
	f.builds = 0
	if err != nil && f.buildErr == nil {
		f.t.Fatal(err)
	}
}

// watch launches the preview and runs the event loop for it. It returns a function that edits
// a file and waits until the loop has reacted with exactly the wanted actions.
func (f *watchFixture) watch(justBuilt bool) (edit func(path, source string, want ...string), p *livePreview) {
	f.t.Helper()
	thunk, err := compileLaunchThunk(f.t.Context(), f.launchConfig(justBuilt))
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.actions = nil
	f.launchBuilds, f.builds = f.builds, 0
	f.mu.Unlock()

	p = &livePreview{
		pc: f.pc, bs: f.bs.Clone(), dirs: f.dirs, app: f.app,
		runners:      runners{build: f, toolchain: f, copier: f.copier, sources: &errSourceLister{err: errors.New("not a git repository")}},
		ws:           newWatchState(thunk, nil, "0", f.cache, f.log, f.maxThunkFiles, 0),
		streamClient: streamClient{"s", f.events.emit},
	}
	changes := make(chan watch.Change, fileChangeBuffer)
	f.changes = append(f.changes, changes)
	idle := make(chan error)
	f.idle = append(f.idle, idle)
	cfg := &eventLoopConfig{
		fileChangeCh: changes, showCh: f.switches, nextPreviewCh: f.nexts, forceRebuildCh: f.rebuilds, checkCh: f.checks, rulesCh: f.rules, runtimeErrCh: idle,
	}
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(done)
		_ = p.runEventLoop(ctx, cfg)
	}()
	f.stop = func() { cancel(); <-done }
	f.t.Cleanup(f.stop)

	return func(path, source string, want ...string) {
		f.t.Helper()
		f.expect(func() { f.save(path, source) }, want...)
	}, p
}

// save writes a file and reports it to the loops like the watcher does, which drops events that a
// loop has no room for.
func (f *watchFixture) save(path, source string) {
	writeFixtureFile(f.t, filepath.Dir(path), filepath.Base(path), source)
	for _, changes := range f.changes {
		select {
		case changes <- watch.Change{Path: path, At: time.Now()}:
		default:
		}
	}
}

// expect calls trigger and waits until the loop has reacted with exactly the wanted actions.
func (f *watchFixture) expect(trigger func(), want ...string) {
	f.t.Helper()
	f.mu.Lock()
	f.actions = nil
	f.mu.Unlock()
	trigger()

	taken := func() []string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.actions)
	}
	deadline := time.Now().Add(time.Minute)
	for len(taken()) < len(want) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f.waitUntilIdle()
	if got := taken(); !slices.Equal(got, want) {
		f.t.Fatalf("actions = %v, want %v", got, want)
	}
}

// waitUntilIdle returns when the loops have had nothing to do for longer than the debounce delays.
func (f *watchFixture) waitUntilIdle() {
	f.t.Helper()
	const interval = 100 * time.Millisecond
	for _, ch := range f.idle {
		for idle := time.Duration(0); idle < 700*time.Millisecond; idle += interval {
			start := time.Now()
			select {
			case ch <- nil: // ignored, but received only when the loop is not busy
			case <-time.After(time.Minute):
				f.t.Fatal("the loop is stuck")
			}
			if time.Since(start) > interval/2 {
				idle = 0
			}
			time.Sleep(interval)
		}
	}
}

func (f *watchFixture) switchTo(path string, want ...string) {
	f.t.Helper()
	f.expect(func() { f.switches <- &previewpb.Show{File: path} }, want...)
}

// expectProblem checks the last status: its phase, and what it tells the user.
func (f *watchFixture) expectProblem(phase, diagnostic string) {
	f.t.Helper()
	statuses := f.events.statuses("s")
	last := statuses[len(statuses)-1]
	if got := last.GetDiagnostic(); last.GetPhase() != phase || (diagnostic == "") != (got == "") || !strings.Contains(got, diagnostic) {
		f.t.Errorf("last status = %v, want %s with %q", last, phase, diagnostic)
	}
}

// phases returns all phases that were sent to the client.
func (f *watchFixture) phases() []string { return f.events.phases("s") }

func (f *watchFixture) expectPhase(want string) {
	f.t.Helper()
	if phases := f.phases(); len(phases) == 0 || phases[len(phases)-1] != want {
		f.t.Errorf("phases = %v, want the last to be %s", phases, want)
	}
}

// shows reports whether the last thunk that compiled contains code.
func (f *watchFixture) shows(code string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(f.thunk, code)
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
	t.Parallel()
	errBuild := errors.New("broken project")
	errThunk := func(string) string { return "error: something is wrong\n" }
	tests := []struct {
		name      string
		source    string // of HogeView.swift when the app was built ("" = hogeSource)
		edited    string // of HogeView.swift after that ("" = no edit)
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
			name: "reused app lacks an edit that thunks do not contain", edited: addProperty(t, hogeSource, "n"),
			wantActions: []string{"build"}, wantMembers: 2,
		},
		{
			name: "edit that thunks do not contain is broken", edited: addProperty(t, hogeSource, "n"), buildErr: errBuild,
			wantActions: []string{"build"}, wantMembers: 0, wantStale: true,
		},
		{
			name: "edit without a rebuild", edited: addProperty(t, hogeSource, "n"), buildInfo: true,
			wantMembers: 2,
		},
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
			f.appBuiltNow()
			if tt.edited != "" {
				writeFixtureFile(t, f.dirs.Root, "HogeView.swift", tt.edited)
			}
			var reject func(string) string
			if tt.reject != nil {
				reject = tt.reject(f)
			}
			f.set(tt.buildErr, reject)
			cfg := f.launchConfig(tt.justBuilt)
			cfg.opts.Strict = tt.strict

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
			if got := len(thunk.target.files[0].Positions()); got != tt.wantMembers {
				t.Errorf("replaced members = %d, want %d", got, tt.wantMembers)
			}
			if stale := thunk.buildErr != nil; stale != tt.wantStale {
				t.Errorf("the app is from an earlier build: %v (%v), want %v", stale, thunk.buildErr, tt.wantStale)
			}
		})
	}
}

// The app shows a dependency as it was built, until an edit brings it into a thunk.
func TestCompileLaunchThunk_ReusedAppLacksEditOfDependency(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.refer(f.hogePath, "FugaView")
	f.appBuiltNow()
	writeFixtureFile(t, f.dirs.Root, "FugaView.swift", addProperty(t, fugaSource, "n"))

	if _, err := compileLaunchThunk(t.Context(), f.launchConfig(false)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"build"}; !slices.Equal(f.actions, want) {
		t.Errorf("actions = %v, want %v", f.actions, want)
	}
}

// Members that are left out have to be named, or the user cannot know why editing them rebuilds.
// Not parallel, because it replaces os.Stderr.
func TestCompileLaunchThunk_ReportsAmbiguousMembers(t *testing.T) {
	f := newWatchFixture(t)
	writeFixtureFile(t, f.dirs.Root, "HogeView.swift", ambiguousTitle)
	output := captureStderr(t, func() {
		if _, err := compileLaunchThunk(t.Context(), f.launchConfig(true)); err != nil {
			t.Error(err)
		}
	})
	for _, want := range []string{"HogeView.title (HogeView.swift:10)", "HogeView.title (HogeView.swift:12)"} {
		if !strings.Contains(output, want) {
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
	edit, _ := f.watch(false)

	edit(f.hogePath, strings.Replace(hogeSource, "HogeView()", "HogeView().bold()", 1), "build")
	// The error may be in any file, also one that the preview does not depend on.
	f.set(nil, nil)
	edit(f.fugaPath, fugaSource+"\n", "build", "launch")
	edit(f.hogePath, strings.Replace(hogeSource, `"a"`, `"b"`, 1), "reload")
}

func TestWatch_RecoversFromFailedRebuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	withState := strings.Replace(hogeSource, "    var body", "    @State var n = 0\n    var body", 1)

	f.set(errors.New("does not build"), nil)
	edit(f.hogePath, withState, "build")
	f.expectPhase("build_failed")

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
	t.Parallel()
	f := newWatchFixture(t)
	_, p := f.watch(true)
	f.set(nil, func(string) string {
		if f.taken("build") {
			return ""
		}
		return errorAt(f.fugaPath, 5)
	})

	f.switchTo(f.fugaPath, "build", "launch")
	f.stop()

	if got, want := p.ws.target.paths(), []string{f.fugaPath}; !slices.Equal(got, want) {
		t.Errorf("replaced files = %v, want %v", got, want)
	}
	if len(p.ws.previewTitles) != 2 {
		t.Errorf("previews = %d, want 2", len(p.ws.previewTitles))
	}
}

// The installed app then only fits the thunk of the new file, but the preview is still the old one.
func TestSwitchFile_RebuiltAppDoesNotStart(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	_, p := f.watch(true)
	f.set(nil, func(string) string {
		if f.taken("build") {
			return ""
		}
		return errorAt(f.fugaPath, 5)
	})
	f.app.launchErr = errors.New("no app today")

	f.switchTo(f.fugaPath, "build", "launch")
	f.stop()

	f.app.launchErr = nil
	if err := p.relaunchOnRequest(t.Context()); err == nil {
		t.Error("the relaunch claims to show the preview, but the app shows that of the other file")
	}
}

// The rebuild that follows a failed hot reload does not report a phase with --build-info, so
// the reload itself must not leave clients in the compiling phase.
func TestShowCurrentCode_PostponesRebuilds(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	_, p := f.watch(true)
	f.stop()
	writeFixtureFile(t, filepath.Dir(f.hogePath), filepath.Base(f.hogePath), strings.Replace(hogeSource, "var title", "let added = 1\n    var title", 1))

	p.showCurrentCode(t.Context(), func() bool { return true })
	if f.taken("build") || p.ws.upToDate() {
		t.Error("the postponed rebuild took place or was forgotten")
	}
	p.showCurrentCode(t.Context(), func() bool { return false })
	if !f.taken("build") || !p.ws.upToDate() {
		t.Error("the app was not rebuilt")
	}
}

func TestReload_FailureEndsCompilingPhase(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	thunk, err := compileLaunchThunk(t.Context(), f.launchConfig(true))
	if err != nil {
		t.Fatal(err)
	}
	ws := newWatchState(thunk, nil, "0", f.cache, f.log, 32, 0)
	f.set(nil, func(string) string { return errorAt(f.hogePath, 5) })
	p := &livePreview{
		bs: f.bs, dirs: f.dirs, runners: runners{toolchain: f}, ws: ws,
		streamClient: streamClient{"s", f.events.emit},
	}
	job := p.newJob(f.hogePath, "0")

	if err := p.reload(t.Context(), job, ws.plan(job, ws.target, ws.seen, false)); err == nil {
		t.Fatal("expected the reload to fail")
	}
	if phases, want := f.phases(), []string{"compiling_thunk", "build_failed"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %v, want %v", phases, want)
	}
}

func TestPlan_RebuildIsNeeded(t *testing.T) {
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
		{"nothing", "App", "", "", false},
		{"replaced body", "App", `Text("a")`, `Text("b")`, false},
		{"preview body", "App", "HogeView()\n", "HogeView().bold()\n", false},
		{"body that is not replaced", "App", "        \"a\"\n", "        \"b\"\n", true},
		{"static body", "App", "        \"static\"\n", "        \"b\"\n", true},
		{"stored property", "App", "    var body", "    @State var n = 0\n    var body", true},
		{"import", "App", "import SwiftUI\n", "import SwiftUI\nimport MapKit\n", true},
		{"condition", "App", `Text("a")`, "#if HOGE\nText(\"a\")\n#endif", false},
		{"condition in a package", "Library", `Text("a")`, "#if HOGE\nText(\"a\")\n#endif", true},
		{"everything is gone", "App", source, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFixtureFile(t, t.TempDir(), "HogeView.swift", source)
			body := &pb.IndexMemberInfo{Name: "body", Kind: pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, IsComputed: true, Line: 4}
			job := thunkJob{sourceFile: path, bs: &build.Settings{SwiftFlagsModule: "App"}, cache: buildTestCache(map[string]*pb.IndexFileData{
				path: {ModuleName: tt.module, Types: []*pb.IndexTypeInfo{{Name: "HogeView", Members: []*pb.IndexMemberInfo{body}}}},
			})}
			target, err := job.resolveTarget(t.Context(), 0)
			if err != nil {
				t.Fatal(err)
			}
			ws := newWatchState(&launchThunk{target: target, code: readBaseline([]string{path})}, nil, "0", nil, &buildLog{}, 0, 0)

			writeFixtureFile(t, filepath.Dir(path), "HogeView.swift", strings.Replace(source, tt.old, tt.new, 1))

			if missing := ws.plan(job, target, ws.readCode(target), false).missing; (missing != nil) != tt.want {
				t.Errorf("missing = %v, want it to be set: %v", missing, tt.want)
			}
		})
	}
}

// rejectedSource has two members that do not compile in a thunk, whatever their code is.
const rejectedSource = `import SwiftUI

struct PiyoView: View {
    var body: some View {
        Text(title)
    }
    var title: String { "piyo" }
    static var rejected: String { "a" }
    static func alsoRejected() -> String { "a" }
}

#Preview {
    PiyoView()
}
`

// addRejected adds rejectedSource. The compiler does not report the second member before the first
// one is gone.
func (f *watchFixture) addRejected() string {
	method := &pb.IndexMemberInfo{Name: "alsoRejected()", Kind: pb.MemberKind_MEMBER_KIND_STATIC_METHOD, Line: 9}
	static := &pb.IndexMemberInfo{Name: "rejected", Kind: pb.MemberKind_MEMBER_KIND_STATIC_PROPERTY, Line: 8}
	path := f.addView("PiyoView", rejectedSource, property("body", 4), property("title", 7), static, method)
	f.set(nil, func(thunks string) string {
		switch {
		case strings.Contains(thunks, "typo"):
			return errorAt(path, 7)
		case strings.Contains(thunks, "__preview__rejected"):
			return errorAt(path, 8)
		case strings.Contains(thunks, "__preview__alsoRejected"):
			return errorAt(path, 9)
		}
		return ""
	})
	return path
}

// Members that the edit does not touch cannot be its mistake. The app has their code already.
func TestWatch_DependencyWithUnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addRejected()
	f.refer(f.hogePath, "PiyoView")
	edit, _ := f.watch(true)

	edited := change(t, rejectedSource, `"piyo"`, `"b"`)
	edit(piyo, edited, "reload")
	edited = change(t, edited, "Text(title)", "Text(title).bold()")
	edit(piyo, edited, "reload")
	if !f.shows(`"b"`) || !f.shows(".bold()") {
		t.Error("the edits are not shown")
	}
	edit(piyo, change(t, edited, `rejected: String { "a" }`, `rejected: String { "b" }`), "build", "launch")
}

func TestWatch_FirstEditIsOfUnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addRejected()
	f.refer(f.hogePath, "PiyoView")
	edit, _ := f.watch(true)

	edit(piyo, change(t, rejectedSource, `rejected: String { "a" }`, `rejected: String { "b" }`), "build", "launch")
}

func TestWatch_StrictReportsUnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addRejected()
	f.refer(f.hogePath, "PiyoView")
	edit, p := f.watch(true)
	p.strict = true

	edit(piyo, change(t, rejectedSource, `"piyo"`, `"b"`), "build", "launch")
}

func TestSwitchFile_UnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addRejected()
	edit, _ := f.watch(true)

	f.switchTo(piyo, "reload")
	edit(piyo, change(t, rejectedSource, `"piyo"`, `"b"`), "reload")
	edit(piyo, change(t, rejectedSource, `alsoRejected() -> String { "a" }`, `alsoRejected() -> String { "b" }`), "build", "launch")
}

// Only for an app that this process has built, a member that does not compile says nothing about
// the rest of the app.
func TestCompileLaunchThunk_ReusedAppWithUnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.source = f.addRejected()
	f.appBuiltNow()
	for _, want := range [][]string{{"build"}, {"build"}} {
		thunk, err := compileLaunchThunk(t.Context(), f.launchConfig(false))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.actions, want) {
			t.Errorf("actions = %v, want %v", f.actions, want)
		}
		if got, want := memberNames(thunk.target.files[0]), []string{"body", "title"}; !slices.Equal(got, want) {
			t.Errorf("replaced members = %v, want %v", got, want)
		}
	}
}

// An app that is described by build info cannot be rebuilt, so this is the only way to see the edit.
func TestWatch_BuildInfoWithUnreplaceableMember(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	piyo := f.addRejected()
	f.refer(f.hogePath, "PiyoView")
	edit, _ := f.watch(true)

	edit(piyo, change(t, rejectedSource, `"piyo"`, `"b"`), "reload")
	if !f.shows(`"b"`) {
		t.Error("the edit is not shown")
	}
	edit(piyo, change(t, rejectedSource, `"piyo"`, `typo`)) // a mistake is still reported
}

// The client shows why the preview is not up to date, as long as that is so.
func TestWatch_TellsWhatIsWrong(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	withState := strings.Replace(hogeSource, "    var body", "    @State var n = 0\n    var body", 1)

	f.set(errors.New("the output of xcodebuild"), nil)
	edit(f.hogePath, withState, "build")
	f.expectProblem("build_failed", "the output of xcodebuild")
	edit(f.hogePath, hogeSource)
	f.expectProblem("running", "")

	f.set(nil, func(string) string { return errorAt(f.hogePath, 5) })
	edit(f.hogePath, strings.Replace(hogeSource, `"a"`, `"b"`, 1), "build")
	f.expectProblem("build_failed", "HogeView.swift:5")
}

// The user can only fix the error of the build. That the other preview lacks its changes is a result of it.
func TestWatch_NextPreviewKeepsTheErrorOfTheBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	twoPreviews := hogeSource + "\n#Preview {\n    HogeView().bold()\n}\n"
	writeFixtureFile(t, filepath.Dir(f.hogePath), filepath.Base(f.hogePath), twoPreviews)
	edit, _ := f.watch(true)

	f.set(errors.New("the output of xcodebuild"), nil)
	edit(f.hogePath, strings.Replace(twoPreviews, "    var body", "    @State var n = 0\n    var body", 1), "build")
	f.expect(func() { f.nexts <- struct{}{} }, "reload")
	f.expectProblem("build_failed", "the output of xcodebuild")
}

func TestWatch_TellsThatTheAppDoesNotStart(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.app.launchErr = errors.New("no app today")
	edit(f.hogePath, strings.Replace(hogeSource, "    var body", "    @State var n = 0\n    var body", 1), "build", "launch")
	f.expectProblem("running", "no app today")
}

func TestLimitDiagnostic(t *testing.T) {
	t.Parallel()
	warnings := strings.Repeat("Hoge.swift:1: warning: unused\n", maxDiagnostic/20)
	const failure = "Hoge.swift:2:3: error: no such module\n"
	if got := limitDiagnostic(failure); got != failure {
		t.Errorf("a short text became %q", got)
	}
	if got := limitDiagnostic(warnings + failure); got != failure {
		t.Errorf("text = %.80q (%d bytes), want only the error", got, len(got))
	}
	got := limitDiagnostic(failure + strings.Repeat("あ", maxDiagnostic))
	if len(got) > maxDiagnostic+100 || !strings.HasPrefix(got, failure) || !utf8.ValidString(got) {
		t.Errorf("text = %.80q (%d bytes, valid: %v), want the start", got, len(got), utf8.ValidString(got))
	}
	if got := limitDiagnostic(warnings); len(got) > maxDiagnostic+100 {
		t.Errorf("%d bytes without an error", len(got))
	}
}
