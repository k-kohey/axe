package preview

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
	previewpb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

const (
	piyoSource = `import SwiftUI

struct PiyoView: View {
    let size = 1
    init() {
        print("init")
    }
    var body: some View {
        Text("piyo")
    }
    var name: String {
        "name"
    }
    static func title() -> String {
        "static"
    }
}
`
	staticSource = `import SwiftUI

struct FugaView: View {
    var body: some View {
        Text("fuga")
    }
    static func title() -> String {
        "static"
    }
}

#Preview {
    FugaView()
}
`
)

var errBuild = errors.New("does not build")

// change returns source with old replaced, which has to be part of it.
func change(t *testing.T, source, old, replacement string) string {
	t.Helper()
	changed := strings.Replace(source, old, replacement, 1)
	if changed == source {
		t.Fatalf("source does not contain %q", old)
	}
	return changed
}

// addProperty returns source with a stored property, which only a rebuild can add.
func addProperty(t *testing.T, source, name string) string {
	t.Helper()
	return change(t, source, "    var body", "    @State var "+name+" = 0\n    var body")
}

// addPiyo adds a view that HogeView depends on. Thunks do not replace it until it changes.
func (f *watchFixture) addPiyo(name string) string {
	f.t.Helper()
	path := f.addView(name, strings.ReplaceAll(piyoSource, "PiyoView", name), property("body", 8))
	f.refer(f.hogePath, name)
	return path
}

// rejectView fails thunks that show the preview of a view.
func rejectView(name string) func(string) string {
	return func(thunks string) string {
		if strings.Contains(thunks, name+"()") {
			return "error: something is wrong\n"
		}
		return ""
	}
}

func TestWatch_FailedBuildKeepsHotReload(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, rejectView("FugaView"))

	f.switchTo(f.fugaPath, "build")
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "reload")

	f.expect(func() { f.rebuilds <- struct{}{} }, "build")
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"c"`), "reload")
	if !f.shows(`"c"`) {
		t.Error("the last edit is not shown")
	}
}

func TestWatch_RevertAfterFailedBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")
	edit(f.hogePath, hogeSource)
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "reload")
	edit(f.hogePath, hogeSource, "reload")
	if !f.shows(`"a"`) {
		t.Error("the reverted code is not shown")
	}
}

func TestWatch_SwitchFromBrokenPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")
	f.switchTo(f.fugaPath, "reload")
	edit(f.fugaPath, change(t, fugaSource, `"fuga"`, `"b"`), "reload")
}

func TestWatch_SwitchToPreviewWithBrokenDependency(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.refer(f.fugaPath, "HogeView")
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	broken := addProperty(t, hogeSource, "n")

	edit(f.hogePath, broken, "build")
	f.switchTo(f.fugaPath, "build", "reload")
	if !f.shows("FugaView()") {
		t.Error("the preview of the new file is not shown")
	}

	// The app still lacks the change of the dependency.
	edit(f.fugaPath, change(t, fugaSource, `"fuga"`, `"b"`), "build")
	f.set(nil, nil)
	edit(f.hogePath, change(t, broken, `"a"`, `"b"`), "build", "launch")
	edit(f.fugaPath, fugaSource, "reload")
}

// The app that is shown when a rebuild fails must not contain code from the failed one.
func TestWatch_LastSuccessfulBuildWithoutUnbuiltCode(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	edit(f.fugaPath, change(t, addProperty(t, fugaSource, "n"), `"fuga"`, `"unbuilt"`))

	f.switchTo(f.fugaPath, "build", "reload")
	if f.shows(`"unbuilt"`) || !f.shows("FugaView()") {
		t.Errorf("want nothing but the preview:\n%s", f.thunk)
	}
}

// However often that happens, the previewed file is not one that builds generate.
func TestWatch_PreviewedFileSavedDuringManyBuilds(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	const saves = generatedAfter + 1
	f.duringBuild = func(build int) {
		if build <= saves {
			f.save(f.hogePath, addProperty(t, hogeSource, fmt.Sprintf("n%d", build)))
		}
	}
	var want []string
	for range saves + 1 {
		want = append(want, "build", "launch")
	}

	edit(f.hogePath, addProperty(t, hogeSource, "n0"), want...)
	edit(f.hogePath, change(t, addProperty(t, hogeSource, fmt.Sprintf("n%d", saves)), `"a"`, `"b"`), "reload")
}

// The replacements of the last hot reload stay in the app until others take their place, so
// undoing a change has to replace them, whatever was shown in between.
func TestWatch_UndoBrokenEditAfterChangingPreview(t *testing.T) {
	t.Parallel()
	t.Run("next preview", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		f.source = f.fugaPath
		edit, _ := f.watch(true)
		f.set(errBuild, nil)
		edited := change(t, fugaSource, `"fuga"`, `"b"`)

		edit(f.fugaPath, edited, "reload")
		edit(f.fugaPath, addProperty(t, edited, "n"), "build")
		f.expect(func() { f.nexts <- struct{}{} }, "reload")
		edit(f.fugaPath, fugaSource, "reload")
		if !f.shows(`"fuga"`) {
			t.Error("the app still shows the edit")
		}
	})
	t.Run("switch", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		edit, _ := f.watch(true)
		f.set(errBuild, nil)
		edited := change(t, hogeSource, `"a"`, `"b"`)

		edit(f.hogePath, edited, "reload")
		edit(f.hogePath, addProperty(t, edited, "n"), "build")
		f.switchTo(f.fugaPath, "reload")
		f.switchTo(f.hogePath, "build", "reload")
		edit(f.hogePath, hogeSource, "reload")
		if !f.shows(`"a"`) {
			t.Error("the app still shows the edit")
		}
	})
}

// A failed build can replace the module that thunks are compiled against. Thunks then do not
// compile anymore, although the source fits the running app again.
func TestWatch_ModuleFromFailedBuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		react func(f *watchFixture, edit func(path, source string, want ...string))
	}{
		{"edit", func(f *watchFixture, edit func(string, string, ...string)) {
			edit(f.fugaPath, change(f.t, fugaSource, `"fuga"`, `"b"`), "build", "launch")
		}},
		{"next preview", func(f *watchFixture, _ func(string, string, ...string)) {
			f.expect(func() { f.nexts <- struct{}{} }, "build", "launch")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.source = f.fugaPath
			edit, _ := f.watch(true)
			f.set(errBuild, nil)
			edit(f.fugaPath, addProperty(t, fugaSource, "n"), "build")
			edit(f.fugaPath, fugaSource)
			f.set(nil, func(string) string {
				if f.taken("build") {
					return ""
				}
				return errorAt(f.fugaPath, 5)
			})
			tt.react(f, edit)
		})
	}
}

// writeModuleDuring makes the builds with the given numbers write the module called name.
func (f *watchFixture) writeModuleDuring(name string, builds ...int) {
	f.writeModule(name)
	f.duringBuild = func(build int) {
		if slices.Contains(builds, build) {
			f.writeModule(name)
		}
	}
}

// Often, a thunk also compiles against the module from a failed build. But it then assumes another
// memory layout than the running app has.
func TestWatch_LayoutFromFailedBuild(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"TestModule", "Library"} { // the first one is that of the app
		t.Run(module, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			piyo := f.addPiyo("PiyoView")
			f.index[piyo].ModuleName = module
			f.writeModuleDuring(module, 1, 3)
			edit, _ := f.watch(true)
			f.set(errBuild, nil)

			edit(piyo, addProperty(t, piyoSource, "n"), "build")
			writeFixtureFile(t, f.dirs.Root, "PiyoView.swift", piyoSource) // undone together with the next edit
			edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")     // fails before it writes the module
			edit(f.hogePath, hogeSource)
			f.set(nil, nil)
			edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "build", "launch")
			edit(f.hogePath, hogeSource, "reload")
		})
	}
}

func TestWatch_LayoutFromFailedBuildOfOtherStream(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addPiyo("PiyoView")
	f.index[piyo].ModuleName = "Library"
	f.writeModuleDuring("Library", 1, 2)
	f.watch(true)
	f.newSession()
	f.switches = make(chan *previewpb.Show, 1) // of the second stream
	edit, _ := f.watch(true)
	f.switchTo(f.fugaPath, "reload")
	f.set(errBuild, nil)

	edit(piyo, addProperty(t, piyoSource, "n"), "build") // by the first stream
	edit(piyo, piyoSource)
	f.set(nil, nil)
	f.switchTo(f.hogePath, "build", "launch")
}

// The preview that is shown must stay, instead of one that can crash.
func TestWatch_ChangePreviewWithLayoutFromFailedBuild(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, source string) (f *watchFixture, piyo string, edit func(string, string, ...string)) {
		f = newWatchFixture(t)
		if source != "" {
			f.source = f.fugaPath
		}
		piyo = f.addPiyo("PiyoView")
		f.refer(f.fugaPath, "PiyoView")
		f.index[piyo].ModuleName = "Library"
		f.writeModuleDuring("Library", 1)
		edit, _ = f.watch(true)
		f.set(errBuild, nil)
		edit(piyo, addProperty(t, piyoSource, "n"), "build")
		edit(piyo, piyoSource)
		return f, piyo, edit
	}
	t.Run("next preview", func(t *testing.T) {
		t.Parallel()
		f, piyo, edit := start(t, "FugaView")
		f.expect(func() { f.nexts <- struct{}{} }, "build")
		f.set(nil, nil)
		edit(piyo, piyoSource, "build", "launch")
		if !f.shows(`#Preview("Second")`) {
			t.Error("the next preview is not shown")
		}
	})
	t.Run("switch", func(t *testing.T) {
		t.Parallel()
		f, _, _ := start(t, "")
		f.switchTo(f.fugaPath, "build")
	})
}

// Bodies do not change the memory layout, so they can be edited while the project does not build.
func TestWatch_BodyEditsWhileBuildIsBroken(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"TestModule", "Library"} {
		t.Run(module, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.index[f.hogePath].ModuleName = module
			f.writeModuleDuring(module, 1, 2)
			edit, _ := f.watch(true)
			f.set(errBuild, nil)

			edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")
			edit(f.hogePath, hogeSource)
			edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "build") // brings back the layout of the app
			edit(f.hogePath, change(t, hogeSource, `"a"`, `"c"`), "reload")
			edit(f.hogePath, change(t, hogeSource, `"a"`, `"d"`), "reload")
		})
	}
}

// The thunk that a new app is launched with leaves out files that were edited during the build.
// Which of their members thunks cannot replace is then still to be found.
func TestWatch_FileWithUnreplaceableMemberSavedDuringBuild(t *testing.T) {
	t.Parallel()
	bold := func(t *testing.T, source string) string {
		return change(t, source, "Text(title)", "Text(title).bold()")
	}
	check := func(t *testing.T, f *watchFixture, edit func(string, string, ...string), edited string) {
		t.Helper()
		if !f.shows(".bold()") {
			t.Error("the edit during the build is not shown")
		}
		edit(f.hogePath, change(t, edited, ".bold()", ".italic()"), "reload")
	}
	t.Run("rejected by the compiler", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		f.set(nil, f.rejectTitle)
		edit, _ := f.watch(true)
		next := addProperty(t, hogeSource, "n")
		f.duringBuild = func(build int) {
			if build == 1 {
				f.save(f.hogePath, bold(t, next))
			}
		}
		edit(f.hogePath, next, "build", "launch", "build", "launch")
		check(t, f, edit, bold(t, next))
	})
	t.Run("ambiguous", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		edit, _ := f.watch(true)
		next := addProperty(t, ambiguousTitle, "n")
		f.duringBuild = func(int) { f.save(f.hogePath, bold(t, next)) }
		edit(f.hogePath, next, "build", "launch", "reload")
		check(t, f, edit, bold(t, next))
	})
	t.Run("before the first launch", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		f.set(nil, f.rejectTitle)
		f.duringBuild = func(int) { f.save(f.hogePath, bold(t, hogeSource)) }
		edit, _ := f.watch(false)
		f.waitUntilIdle()
		check(t, f, edit, bold(t, hogeSource))
	})
}

// The compiler rejects the member because of the mistake, not because thunks cannot replace it.
func TestWatch_MistakeSavedDuringBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(nil, func(thunks string) string {
		if strings.Contains(thunks, "typo") {
			return errorAt(f.hogePath, 6)
		}
		return ""
	})
	withProperty := addProperty(t, hogeSource, "n")
	f.duringBuild = func(build int) {
		if build > 1 {
			f.fail(errBuild) // because of the mistake
			return
		}
		f.save(f.hogePath, change(t, withProperty, "Text(title)", "Text(typo)"))
	}

	edit(f.hogePath, withProperty, "build", "launch", "build")
	edit(f.hogePath, change(t, withProperty, "Text(title)", "Text(title).bold()"), "reload")
	if !f.shows("Text(title).bold()") {
		t.Error("the body is not replaced anymore")
	}
}

// What fixes a failed build can be saved in any file, and while that build is still running.
func TestWatch_FixSavedDuringFailedBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	usesNew := addProperty(t, hogeSource, "n")
	f.duringBuild = func(build int) {
		if build > 1 {
			f.set(nil, nil)
			return
		}
		f.save(f.hogePath, usesNew)
		f.save(filepath.Join(f.dirs.Root, "NewView.swift"), "import SwiftUI\n")
	}

	edit(f.hogePath, usesNew, "build", "build", "launch")
}

func TestWatch_BuildInfoShowsWhatItCan(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	piyo := f.addPiyo("PiyoView")
	edit, _ := f.watch(true)
	writeFixtureFile(t, f.dirs.Root, filepath.Base(piyo), change(t, piyoSource, `"piyo"`, `"b"`)) // without an event

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "reload")
	if !f.shows(`"b"`) {
		t.Error("the change of the dependency is not shown")
	}
	f.expectProblem("running", errNeedsRebuild.Error()) // for the other change

	f.refer(f.fugaPath, "PiyoView")
	edit(f.fugaPath, addProperty(t, fugaSource, "n"))
	f.switchTo(f.fugaPath, "reload")
	if !f.shows(`"b"`) || !f.shows(`"fuga"`) {
		t.Error("the new preview does not show all that it can")
	}
}

// Without a rebuild to fall back to, a thunk that is larger than it should be is better than none.
func TestWatch_BuildInfoWithManyChangedFiles(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.maxThunkFiles = 2
	first, second := f.addPiyo("PiyoView"), f.addPiyo("PiyoView2")
	edit, _ := f.watch(true)

	edit(first, change(t, piyoSource, `"piyo"`, `"b"`), "reload")
	edit(second, strings.ReplaceAll(change(t, piyoSource, `"piyo"`, `"c"`), "PiyoView", "PiyoView2"), "reload")
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"d"`), "reload")
	for _, code := range []string{`"b"`, `"c"`, `"d"`} {
		if !f.shows(code) {
			t.Errorf("%s is not shown", code)
		}
	}
}

// The app and a local package can have files with the same name.
func TestWatch_FirstEditOfDependencyWithTheSameFileName(t *testing.T) {
	t.Parallel()
	for name, buildInfo := range map[string]string{"xcodebuild": "", "build info": "build-info.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.pc.BuildInfoPath = buildInfo
			dir := filepath.Join(f.dirs.Root, "HogeUI")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := writeFixtureFile(t, dir, filepath.Base(f.hogePath), piyoSource)
			f.index[path] = &pb.IndexFileData{FilePath: path, ModuleName: "HogeUI", Types: []*pb.IndexTypeInfo{{
				Name: "PiyoView", Kind: pb.TypeKind_TYPE_KIND_STRUCT, Members: []*pb.IndexMemberInfo{property("body", 8)},
			}}}
			f.typeMap["PiyoView"] = []string{path}
			f.refer(f.hogePath, "PiyoView")
			edit, _ := f.watch(true)

			edit(path, change(t, piyoSource, `"piyo"`, `"b"`), "reload")
			edit(f.hogePath, change(t, hogeSource, `"a"`, `"c"`), "reload")
			for _, code := range []string{`"b"`, `"c"`, "import HogeUI"} {
				if !f.shows(code) {
					t.Errorf("the thunk lacks %s", code)
				}
			}
		})
	}
}

// The code of a view can be spread over several files.
func TestWatch_ExtensionInAnotherFile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	const source = `import SwiftUI

extension HogeView {
    var header: some View {
        Text("header")
    }
}
`
	path := writeFixtureFile(t, f.dirs.Root, "HogeView+Header.swift", source)
	f.index[path] = &pb.IndexFileData{FilePath: path, Types: []*pb.IndexTypeInfo{{
		Name: "HogeView", Members: []*pb.IndexMemberInfo{property("header", 4)},
	}}}
	f.index[f.hogePath].RelatedFiles = []string{path}
	edit, _ := f.watch(true)

	edit(path, change(t, source, `"header"`, `"b"`), "reload")
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"c"`), "reload")
	for _, code := range []string{`"b"`, `"c"`} {
		if !f.shows(code) {
			t.Errorf("the thunk lacks %s", code)
		}
	}
	edit(path, change(t, source, "    var header", "    var footer: Int { 1 }\n    var header"), "build", "launch")
}

// Files that every build writes must not keep triggering rebuilds, but an edit during a build must
// not get lost.
func TestBuildLog(t *testing.T) {
	t.Parallel()
	path := writeFixtureFile(t, t.TempDir(), "Generated.swift", "let a = 0\n")
	log := &buildLog{}
	number := 0
	build := func(writes bool) {
		var files []string
		if number%2 == 0 { // the other builds are of a stream that does not depend on the file
			files = append(files, path)
		}
		code := log.begin(readBaseline(files))
		if writes {
			number++
			writeFixtureFile(t, filepath.Dir(path), "Generated.swift", fmt.Sprintf("let a = %d\n", number))
			if log.savedSinceBuild(path) {
				t.Error("a file that changes during a build may have been written by it")
			}
		}
		log.finish(code, nil)
		if log.savedSinceBuild(path) {
			t.Error("the file was not saved after the build")
		}
	}

	for range generatedAfter - 1 {
		build(true)
		if log.generated(path) {
			t.Error("the user may have edited the file during each build")
		}
	}
	build(true)
	if !log.generated(path) {
		t.Error("a file written by many consecutive builds is generated")
	}

	time.Sleep(time.Millisecond)
	writeFixtureFile(t, filepath.Dir(path), "Generated.swift", "let a = -1\n")
	if log.generated(path) || !log.savedSinceBuild(path) {
		t.Error("an edit outside of a build is the user's")
	}
	build(true)
	if log.generated(path) {
		t.Error("the user edits the file, so the change during the build can be another edit")
	}
	for range generatedAfter - 1 {
		build(true)
	}
	if !log.generated(path) {
		t.Error("many consecutive builds have written the file again")
	}
	build(false)
	if log.generated(path) {
		t.Error("builds do not write the file anymore")
	}
}

// Another stream can depend on the file. It would show old code if it took the edits for generated.
func TestBuildLog_PreviewedFile(t *testing.T) {
	t.Parallel()
	path := writeFixtureFile(t, t.TempDir(), "HogeView.swift", hogeSource)
	log := &buildLog{}
	log.preview(path, []string{path})
	for n := range generatedAfter {
		code := log.begin(&baseline{})
		writeFixtureFile(t, filepath.Dir(path), "HogeView.swift", addProperty(t, hogeSource, fmt.Sprintf("n%d", n)))
		log.finish(code, nil)
		if code.content(path) == nil {
			t.Error("builds have to know the code of all previews")
		}
	}
	if log.generated(path) {
		t.Error("the user edits the previewed file")
	}
}

// The app counts as built from the code at the start of a build, whether it has finished or not.
func TestBuildLog_AppCode(t *testing.T) {
	t.Parallel()
	log := &buildLog{}
	check := func(name string, written, want time.Time) {
		t.Helper()
		if got := log.appCode(written); !got.start.Equal(want) || !got.appBuilt.Equal(want) {
			t.Errorf("%s: app built from the code of %v and %v, want %v", name, got.start, got.appBuilt, want)
		}
	}
	earlier := time.Now()
	check("app of an earlier session", earlier, earlier)

	time.Sleep(time.Millisecond)
	failed := log.begin(&baseline{})
	later := failed.start.Add(time.Second)
	check("changed by the running build", later, failed.start)
	check("not changed by the running build", earlier, earlier)
	log.finish(failed, errBuild)
	check("changed by the failed build", later, failed.start)
	log.begin(&baseline{})
	check("changed by one of two builds", later, failed.start)

	succeeded := log.begin(&baseline{})
	log.finish(succeeded, nil)
	if log.appCode(log.end) != succeeded || log.appCode(earlier) != succeeded {
		t.Error("streams have to share the code of the build, or its modules seem to be from another one")
	}
	later = log.end.Add(time.Second)
	check("changed by another process", later, later)
	failed = log.begin(&baseline{})
	check("changed by the build after a successful one", later, succeeded.start)
	log.finish(failed, errBuild)
	check("changed by the failed build after a successful one", later, succeeded.start)
	if log.appCode(succeeded.start) != succeeded {
		t.Error("the failed build has not changed the app")
	}
	check("app was deleted", time.Time{}, time.Time{})
}

func TestBuildLog_Compiled(t *testing.T) {
	t.Parallel()
	log := &buildLog{}
	build := func(err error) (code *baseline, written time.Time) {
		code = log.begin(&baseline{})
		time.Sleep(time.Millisecond)
		written = time.Now()
		time.Sleep(time.Millisecond)
		log.finish(code, err)
		return code, written
	}
	before := time.Now()
	check := func(name string, written time.Time, want *baseline) {
		t.Helper()
		if got := log.compiled(written); got != want {
			t.Errorf("%s: compiled() = %p, want %p", name, got, want)
		}
	}

	check("no build", before, nil)
	first, duringFirst := build(errBuild)
	second, duringSecond := build(errBuild)
	check("module from an earlier session", before, nil)
	check("written by the first build", duringFirst, first)
	check("written by the second build", duringSecond, second)
	check("unknown time", time.Time{}, second)

	third, duringThird := build(nil)
	check("not written because it was up to date", duringFirst, third)
	check("written by the successful build", duringThird, third)
	fourth, duringFourth := build(errBuild)
	check("not written by the failed build", duringThird, third)
	check("written by the failed build", duringFourth, fourth)
}

func TestModuleWriteTime(t *testing.T) {
	t.Parallel()
	bs := &build.Settings{BuiltProductsDir: t.TempDir()}
	if got := moduleWriteTime(bs, "Hoge"); !got.IsZero() {
		t.Errorf("missing module: %v, want the zero time", got)
	}
	for _, dir := range []string{"Hoge.swiftmodule", "Hoge.framework/Modules/Hoge.swiftmodule"} {
		start := time.Now()
		time.Sleep(time.Millisecond)
		path := filepath.Join(bs.BuiltProductsDir, dir)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, path, "arm64.swiftmodule", "")
		if got := moduleWriteTime(bs, "Hoge"); !got.After(start) {
			t.Errorf("%s: %v, want a time after %v", dir, got, start)
		}
	}
}

func TestWatch_GeneratedFile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addPiyo("PiyoView")
	edit, _ := f.watch(true)
	f.duringBuild = func(build int) {
		f.save(piyo, addProperty(t, piyoSource, fmt.Sprintf("n%d", build)))
	}
	threeBuilds := []string{"build", "launch", "build", "launch", "build", "launch"}

	edit(f.hogePath, addProperty(t, hogeSource, "n"), threeBuilds...)
	edit(f.hogePath, change(t, addProperty(t, hogeSource, "n"), `"a"`, `"b"`), "reload")

	// Only what the build writes is ignored.
	f.duringBuild = nil
	edit(piyo, addProperty(t, piyoSource, "edited"), "build", "launch")
}

// Generated files must not use up the limit of files to hot-reload.
func TestWatch_ManyGeneratedFiles(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.maxThunkFiles = 2
	names := []string{"PiyoView", "PiyoView2", "PiyoView3"}
	var paths []string
	for _, name := range names {
		paths = append(paths, f.addPiyo(name))
	}
	edit, _ := f.watch(true)
	f.duringBuild = func(build int) {
		for i, path := range paths {
			source := strings.ReplaceAll(piyoSource, "PiyoView", names[i])
			f.save(path, change(t, source, `"piyo"`, fmt.Sprintf(`"%d"`, build)))
		}
	}

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build", "launch", "build", "launch", "build", "launch")
	edit(f.hogePath, change(t, addProperty(t, hogeSource, "n"), `"a"`, `"b"`), "reload")
}

// Every build writes a file of each preview. The streams react to the writes of each other, so
// the builds only stop when they know of each other's.
func TestWatch_GeneratedFilesInTwoStreams(t *testing.T) {
	t.Parallel()
	for _, buildErr := range []error{nil, errBuild} {
		t.Run(fmt.Sprint("build error ", buildErr), func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			first, second := f.addPiyo("PiyoView"), f.addView("PiyoView2", piyoSource)
			f.refer(f.fugaPath, "PiyoView2")
			f.refer(f.fugaPath, "HogeView")
			f.watch(true)
			f.newSession()
			f.source = f.fugaPath
			f.watch(true)
			f.set(buildErr, nil)
			f.duringBuild = func(build int) {
				for _, path := range []string{first, second} {
					f.save(path, addProperty(t, piyoSource, fmt.Sprintf("n%d", build)))
				}
				time.Sleep(time.Second) // the other loop has time to react while the build is running
			}

			f.save(f.hogePath, addProperty(t, hogeSource, "n"))
			builds, last := 0, time.Now()
			for time.Since(last) < 4*time.Second {
				time.Sleep(100 * time.Millisecond)
				f.mu.Lock()
				if f.builds > builds {
					builds, last = f.builds, time.Now()
				}
				f.mu.Unlock()
				if builds > 10 {
					t.Fatal("the builds do not stop")
				}
			}
			if builds < 2 {
				t.Errorf("builds = %d, want at least one for each stream", builds)
			}
		})
	}
}

func TestWatch_GeneratedFileWithSameContent(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addPiyo("PiyoView")
	edit, _ := f.watch(true)
	f.duringBuild = func(int) { f.save(piyo, piyoSource) }

	broken := addProperty(t, hogeSource, "n")
	edit(f.hogePath, broken, "build", "launch")
	f.set(errBuild, nil)
	edit(f.hogePath, addProperty(t, broken, "m"), "build")
}

// The reason for a failed build can be outside of the source files, so saving one again retries it.
func TestWatch_SavingAgainRetriesFailedBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	broken := addProperty(t, hogeSource, "n")

	edit(f.hogePath, broken, "build")
	f.set(nil, nil)
	edit(f.hogePath, broken, "build", "launch")
}

func TestWatch_FirstEditOfDependency(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, old, new string
		want           []string
	}{
		{"replaced body", `"piyo"`, `"b"`, []string{"reload"}},
		{"static body", `"static"`, `"b"`, []string{"build", "launch"}},
		{"initializer", `"init"`, `"b"`, []string{"build", "launch"}},
		{"stored default", "size = 1", "size = 2", []string{"build", "launch"}},
		{"member that is not in the last build", `"name"`, `"b"`, []string{"build", "launch"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			piyo := f.addPiyo("PiyoView")
			edit, _ := f.watch(true)
			edit(piyo, change(t, piyoSource, tt.old, tt.new), tt.want...)
		})
	}
}

func TestWatch_SwitchToChangedFile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.addView("FugaView", staticSource, property("body", 4))
	edit, _ := f.watch(true)

	edit(f.fugaPath, change(t, staticSource, `"static"`, `"b"`))
	f.switchTo(f.fugaPath, "build", "launch")
}

func TestWatch_NextPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.source = f.fugaPath
	f.watch(true)
	writeFixtureFile(t, f.dirs.Root, "FugaView.swift", change(t, fugaSource, `"fuga"`, `"b"`)) // the event gets dropped

	f.expect(func() { f.nexts <- struct{}{} }, "reload")
	if !f.shows(`"b"`) {
		t.Error("the next preview does not show the current code")
	}
}

// Loaded replacements stay in the app when another file is previewed.
func TestWatch_SwitchBackAfterRevert(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addPiyo("PiyoView")
	edit, _ := f.watch(true)

	edit(piyo, change(t, piyoSource, `"piyo"`, `"b"`), "reload")
	f.switchTo(f.fugaPath, "reload")
	edit(piyo, piyoSource)
	f.switchTo(f.hogePath, "reload")
	if !f.shows(`"piyo"`) {
		t.Error("the app shows code that is not in the source anymore")
	}
}

func TestWatch_ReusedApp(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.appBuiltNow()
	newView := writeFixtureFile(t, f.dirs.Root, "NewView.swift", "import SwiftUI\n")
	edit, _ := f.watch(false)
	missing := errorAt(f.hogePath, 5)
	f.set(nil, func(thunks string) string {
		if strings.Contains(thunks, "NewView()") && !f.taken("build") {
			return missing
		}
		return ""
	})
	usesNew := change(t, hogeSource, "Text(title)", "NewView()")

	edit(f.hogePath, usesNew, "build", "launch")

	// The file is built now, so the next error is a mistake that a rebuild would not fix.
	f.set(errBuild, func(string) string { return missing })
	edit(f.hogePath, change(t, usesNew, "NewView()", "NewView().typo"))
	edit(newView, "import SwiftUI\nimport MapKit\n", "build")
}

// The app was built before this session, and lacks what was saved in between.
func TestWatch_ReusedAppLacksEditOfOtherPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.appBuiltNow()
	time.Sleep(10 * time.Millisecond)
	writeFixtureFile(t, f.dirs.Root, "FugaView.swift", addProperty(t, fugaSource, "n"))
	f.watch(false)
	f.switchTo(f.fugaPath, "build", "launch")
}

// Another stream builds the app that this one starts with. An edit during that build may have come
// too late for the compiler, no matter whether this stream was already waiting for the app.
func TestCompileLaunchThunk_EditDuringBuildOfOtherStream(t *testing.T) {
	t.Parallel()
	save := func(f *watchFixture, source string) {
		writeFixtureFile(f.t, f.dirs.Root, "FugaView.swift", source)
		time.Sleep(time.Millisecond)
	}
	edited := func(f *watchFixture) { save(f, addProperty(f.t, fugaSource, "n")) }
	undone := func(f *watchFixture) { save(f, fugaSource) }
	// known makes the log read the file when a build starts, as if another stream depended on it.
	known := func(f *watchFixture) { f.log.preview(f.hogePath, []string{f.hogePath, f.fugaPath}) }
	tests := []struct {
		name  string
		build func(f *watchFixture)
		want  []string
	}{
		{"no edit", func(f *watchFixture) { f.buildApp(func() {}) }, nil},
		{"edit before the build", func(f *watchFixture) { edited(f); f.buildApp(func() {}) }, nil},
		{"edit during the build", func(f *watchFixture) { f.buildApp(func() { edited(f) }) }, []string{"build"}},
		{"generated code is the same again", func(f *watchFixture) {
			known(f)
			f.buildApp(func() { undone(f) })
		}, nil},
		{"edit during the build that was undone later", func(f *watchFixture) {
			known(f)
			f.buildApp(func() { edited(f) })
			undone(f)
		}, []string{"build"}},
		{"edit that was undone after a build of it had failed", func(f *watchFixture) {
			known(f)
			f.buildApp(func() {})
			edited(f)
			f.fail(errBuild)
			f.buildApp(func() {})
			f.fail(nil)
			undone(f)
		}, []string{"build"}},
		{"edit that was undone while a build of it was failing", func(f *watchFixture) {
			known(f)
			f.buildApp(func() {})
			edited(f)
			f.fail(errBuild)
			f.buildApp(func() { undone(f) })
			f.fail(nil)
		}, []string{"build"}},
		{"edit that was undone after another process had built it", func(f *watchFixture) {
			known(f)
			f.buildApp(func() {})
			edited(f)
			f.appBuiltNow()
			time.Sleep(time.Millisecond)
			undone(f)
		}, []string{"build"}},
		{"edit that another process has built", func(f *watchFixture) {
			known(f)
			f.buildApp(func() {})
			edited(f)
			f.appBuiltNow()
		}, nil},
		{"edit during a build that failed after it had changed the app", func(f *watchFixture) {
			f.appBuiltNow()
			f.fail(errBuild)
			f.buildApp(func() { edited(f) })
			f.fail(nil)
		}, []string{"build"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWatchFixture(t)
			f.refer(f.hogePath, "FugaView")
			tt.build(f)
			if _, err := compileLaunchThunk(t.Context(), f.launchConfig(false)); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.actions, tt.want) {
				t.Errorf("actions = %v, want %v", f.actions, tt.want)
			}
		})
	}
}

// The first build takes long, so the previewed file is likely to be edited meanwhile.
func TestWatch_EditDuringFirstBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.log.expect(f.hogePath)
	f.buildApp(func() { writeFixtureFile(t, f.dirs.Root, "HogeView.swift", change(t, hogeSource, `"a"`, `"b"`)) })
	f.expect(func() { f.watch(true) }, "reload")
	if !f.shows(`"b"`) {
		t.Error("the edit is not shown")
	}
}

// A file that builds write looks like one that was edited during the first build. After one more, it
// is known to have the same code each time.
func TestWatch_GeneratedDependencyOfOtherStream(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.refer(f.hogePath, "FugaView")
	generate := func() { writeFixtureFile(t, f.dirs.Root, "FugaView.swift", fugaSource) }
	f.buildApp(generate)
	f.duringBuild = func(int) { generate() }
	f.expect(func() {
		f.watch(false)
		if f.launchBuilds != 1 {
			t.Errorf("%d builds before the launch, want 1", f.launchBuilds)
		}
	})
}

// The preview starts to use a file that it did not depend on when another stream built the app.
func TestWatch_OtherFileSavedDuringBuildOfOtherStream(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.buildApp(func() { writeFixtureFile(t, f.dirs.Root, "NewView.swift", "import SwiftUI\n") })
	edit, _ := f.watch(false)
	f.set(nil, func(thunks string) string {
		if strings.Contains(thunks, "NewView()") && !f.taken("build") {
			return errorAt(f.hogePath, 5)
		}
		return ""
	})
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "NewView()"), "build", "launch")
}

// A folder that is moved into the project has files that look older than the app.
func TestWatch_FolderMovedIntoProject(t *testing.T) {
	t.Parallel()
	usesNewView := change(t, hogeSource, "Text(title)", "NewView()")
	for name, test := range map[string]func(f *watchFixture, edit func(path, source string, want ...string), move func(noticed time.Time)){
		"before it is used": func(f *watchFixture, edit func(path, source string, want ...string), move func(noticed time.Time)) {
			f.expect(func() { move(time.Now()) })
			edit(f.hogePath, usesNewView, "build", "launch")
		},
		"after it is used": func(f *watchFixture, edit func(path, source string, want ...string), move func(noticed time.Time)) {
			noticed := time.Now() // while the loop is busy with the edit
			edit(f.hogePath, usesNewView)
			f.expect(func() { move(noticed) }, "build", "launch")
		},
		"with unknown dependencies": func(f *watchFixture, _ func(path, source string, want ...string), move func(noticed time.Time)) {
			f.expect(func() { move(time.Now()) }, "build", "launch") // the preview may use it
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			if name == "with unknown dependencies" {
				f.cache.Set(nil)
			}
			newView := writeFixtureFile(t, t.TempDir(), "NewView.swift", "import SwiftUI\n")
			hourAgo := time.Now().Add(-time.Hour)
			if err := os.Chtimes(newView, hourAgo, hourAgo); err != nil {
				t.Fatal(err)
			}
			f.appBuiltNow()
			edit, _ := f.watch(false)
			f.set(nil, func(thunks string) string {
				if strings.Contains(thunks, "NewView()") && !f.taken("build") {
					return errorAt(f.hogePath, 5)
				}
				return ""
			})

			test(f, edit, func(noticed time.Time) {
				folder := filepath.Join(f.dirs.Root, "New")
				if err := os.Rename(filepath.Dir(newView), folder); err != nil {
					t.Fatal(err)
				}
				f.changes[0] <- watch.Change{Path: filepath.Join(folder, "NewView.swift"), At: noticed}
			})
		})
	}
}

// A change can wait for the loop until the app has been built from it. Such a file looks older than
// the app, like a moved one, but must not cost another build: neither the same one again if it has
// failed, nor one for a later mistake elsewhere.
func TestWatch_ChangeReceivedAfterItsBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	rejectUntilBuild := func(string) string {
		if !f.taken("build") { // while the thunk is compiled, so before the build
			for _, name := range []string{"Other.swift", "Other2.swift"} { // the loop looks at only one of them
				f.save(filepath.Join(f.dirs.Root, name), "import SwiftUI\n")
			}
			return errorAt(f.hogePath, 5)
		}
		return ""
	}
	f.set(errBuild, rejectUntilBuild)
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "NewView()"), "build")
	f.set(nil, rejectUntilBuild)
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "NewView().bold()"), "build", "launch")

	f.set(nil, func(string) string { return errorAt(f.hogePath, 5) })
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "Text(typo)"))
}

// appBuiltNow makes the app look like it was built after all current source files were saved.
func (f *watchFixture) appBuiltNow() {
	f.t.Helper()
	now := time.Now()
	app := filepath.Join(f.bs.BuiltProductsDir, f.bs.ModuleName+".app", "Info.plist")
	if err := os.Chtimes(app, now, now); err != nil {
		f.t.Fatal(err)
	}
}

func TestWatch_ReusedAppReportsMistakes(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.appBuiltNow()
	edit, _ := f.watch(false)
	f.set(nil, func(string) string { return errorAt(f.hogePath, 5) })
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "Text(typo)"))
}

func TestWatch_EditDuringBuildOfSwitch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		dependent bool // edit a dependency instead of the new file itself
		old, new  string
		want      []string
	}{
		{"body", false, `"fuga"`, `"b"`, []string{"build", "launch", "reload"}},
		{"static body", false, `"static"`, `"b"`, []string{"build", "launch", "build", "launch"}},
		{"static body of a dependency", true, `"static"`, `"b"`, []string{"build", "launch", "build", "launch"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.addView("FugaView", staticSource, property("body", 4))
			piyo := f.addView("PiyoView", piyoSource, property("body", 8))
			f.refer(f.fugaPath, "PiyoView")
			f.watch(true)
			f.set(nil, func(thunks string) string {
				if strings.Contains(thunks, "FugaView") && !f.taken("build") {
					return errorAt(f.fugaPath, 5)
				}
				return ""
			})
			path, source := f.fugaPath, staticSource
			if tt.dependent {
				path, source = piyo, piyoSource
			}
			f.duringBuild = func(build int) {
				if build == 1 {
					f.save(path, change(t, source, tt.old, tt.new))
				}
			}
			f.switchTo(f.fugaPath, tt.want...)
		})
	}
}

// The watcher and the Index Store can spell the path of the previewed file in another way.
func TestWatch_FileBehindSymlink(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.appBuiltNow()
	f.refer(f.hogePath, "HogeView") // in its #Preview
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.dirs.Root, link); err != nil {
		t.Fatal(err)
	}
	f.source = filepath.Join(link, "HogeView.swift")
	edit, _ := f.watch(true)

	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "reload")
	f.set(nil, func(string) string { return errorAt(f.hogePath, 5) })
	edit(f.hogePath, change(t, hogeSource, "Text(title)", "Text(typo)"))
}

// The watcher drops events while a build is running.
func TestWatch_FilesSavedDuringBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addPiyo("PiyoView")
	edit, _ := f.watch(true)
	withProperty := addProperty(t, hogeSource, "n")
	f.duringBuild = func(int) { // without any event
		writeFixtureFile(t, f.dirs.Root, "HogeView.swift", change(t, withProperty, `"a"`, `"hoge2"`))
		writeFixtureFile(t, f.dirs.Root, filepath.Base(piyo), change(t, piyoSource, `"piyo"`, `"piyo2"`))
	}

	edit(f.hogePath, withProperty, "build", "launch", "reload")
	for _, code := range []string{`"hoge2"`, `"piyo2"`} {
		if !f.shows(code) {
			t.Errorf("%s is not shown", code)
		}
	}
}

// The thunk for a new build has the bodies from after the build. When they are reverted before the
// app is launched with it, the source is the same as in the build, but the app is not.
func TestWatch_RevertWhileRelaunching(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	withProperty := addProperty(t, hogeSource, "n")
	f.duringBuild = func(int) { f.save(f.hogePath, change(t, withProperty, `"a"`, `"b"`)) }
	f.app.onLaunch = func() {
		writeFixtureFile(t, f.dirs.Root, "HogeView.swift", withProperty) // the event gets dropped
		f.record("launch")
	}

	edit(f.hogePath, withProperty, "build", "launch", "reload")
	if !f.shows(`"a"`) {
		t.Error("the app shows code that is not in the source anymore")
	}
}

func TestWatch_IncrementalReloadIncludesAllChanges(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	first, second := f.addPiyo("PiyoView"), f.addPiyo("PiyoView2")
	edit, _ := f.watch(true)
	writeFixtureFile(t, f.dirs.Root, filepath.Base(second),
		strings.ReplaceAll(change(t, piyoSource, `"piyo"`, `"second"`), "PiyoView", "PiyoView2"))

	edit(first, change(t, piyoSource, `"piyo"`, `"first"`), "reload")
	for _, code := range []string{`"first"`, `"second"`} {
		if !f.shows(code) {
			t.Errorf("%s is not shown", code)
		}
	}
}

// Nothing in the dependency can be replaced, so hot reload would silently not show the change.
func TestWatch_DependencyWithNothingToReplace(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	model := f.addView("Model", "struct Model { static let title = \"a\" }\n")
	f.refer(f.hogePath, "Model")
	edit, _ := f.watch(true)
	edit(model, "struct Model { static let title = \"b\" }\n", "build", "launch")
}

// The last build contains one of two declarations, and the edit hides which one.
func TestWatch_AmbiguousMemberOfDependency(t *testing.T) {
	t.Parallel()
	const source = `import SwiftUI

struct PiyoView: View {
    var name: String {
        "name"
    }
    #if HOGE
    var body: some View { Text("a") }
    #else
    var body: some View { Text("b") }
    #endif
}
`
	movedDown := change(t, source, `"name"`, "\n\"name\"")
	for name, edits := range map[string][]string{
		"changed":        {change(t, movedDown, `"b"`, `"c"`)},
		"changed later":  {movedDown, change(t, movedDown, `"b"`, `"c"`)},
		"never replaced": {movedDown, change(t, movedDown, `"name"`, `"b"`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			piyo := f.addView("PiyoView", source, property("name", 4), property("body", 10))
			f.refer(f.hogePath, "PiyoView")
			edit, _ := f.watch(true)
			for _, edited := range edits {
				if strings.Contains(edited, `"c"`) {
					edit(piyo, edited, "build", "launch")
				} else {
					edit(piyo, edited, "reload")
				}
			}
		})
	}
}

// Without the Index Store, every file may be a dependency.
func TestWatch_UnknownDependencies(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	edit, _ := f.watch(true)
	changed := change(t, fugaSource, `"fuga"`, `"b"`)

	edit(f.fugaPath, changed, "build", "launch")
	edit(f.fugaPath, changed)
}

func TestWatch_IncrementalReloadIsLimited(t *testing.T) {
	t.Parallel()
	t.Run("number of files", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		f.maxThunkFiles = 2
		first, second := f.addPiyo("PiyoView"), f.addPiyo("PiyoView2")
		edit, _ := f.watch(true)
		edit(first, change(t, piyoSource, `"piyo"`, `"b"`), "reload")
		edit(second, strings.ReplaceAll(change(t, piyoSource, `"piyo"`, `"b"`), "PiyoView", "PiyoView2"), "build", "launch")
	})
	// Bodies can start to use other types, which the dependency graph does not know.
	t.Run("number of reloads", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		var paths, sources []string
		for i := range defaultStaleThreshold + 1 {
			name := fmt.Sprintf("PiyoView%d", i)
			paths = append(paths, f.addPiyo(name))
			sources = append(sources, strings.ReplaceAll(change(t, piyoSource, `"piyo"`, `"b"`), "PiyoView", name))
		}
		edit, _ := f.watch(true)
		for i := range defaultStaleThreshold {
			edit(paths[i], sources[i], "reload")
		}
		edit(paths[defaultStaleThreshold], sources[defaultStaleThreshold], "build", "launch")
	})
}

// The cause can be outside of the source, like a server that does not run, so saving any file has to
// try again.
func TestWatch_FailedPreviewIsRetried(t *testing.T) {
	t.Parallel()
	for _, reply := range []string{"PREVIEW_ERR:not available\n", ""} {
		t.Run(fmt.Sprintf("reply %q", reply), func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			edit, _ := f.watch(true)
			withProperty := addProperty(t, hogeSource, "n")

			f.setMountReply(reply)
			edit(f.hogePath, withProperty, "build", "launch")
			f.setMountReply("OK\n")
			edit(f.fugaPath, fugaSource, "reload")
			edit(f.hogePath, withProperty)

			f.setMountReply("PREVIEW_ERR:not available\n")
			edited := change(t, withProperty, `"a"`, `"b"`)
			edit(f.hogePath, edited, "reload")
			f.setMountReply("OK\n")
			edit(f.hogePath, edited, "reload")
			edit(f.hogePath, edited)
		})
	}
}

// New network rules restart the app with the last thunk only, so it loses what earlier ones replaced.
func TestWatch_RelaunchForRules(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.source = f.fugaPath
	piyo := f.addPiyo("PiyoView")
	f.refer(f.fugaPath, "PiyoView")
	edit, _ := f.watch(true)
	relaunch := func() { f.rules <- nil }
	edited := change(t, piyoSource, `"piyo"`, `"b"`)

	f.setMountReply("PREVIEW_ERR:not available\n")
	f.expect(relaunch, "launch") // and not again before a file is saved
	f.setMountReply("OK\n")
	edit(f.hogePath, hogeSource, "reload")

	edit(piyo, edited, "reload")
	f.expect(relaunch, "launch")
	edit(f.hogePath, hogeSource) // the preview is up to date

	f.set(errBuild, nil)
	edit(piyo, addProperty(t, edited, "n"), "build")
	f.expect(func() { f.nexts <- struct{}{} }, "reload") // without PiyoView
	f.expect(relaunch, "launch")
	edit(piyo, edited, "reload")
}

// No app runs after a failed launch, so saving any file has to try again.
func TestWatch_FailedLaunchIsRetried(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	broken := addProperty(t, hogeSource, "n")

	f.app.installErr = errors.New("no space left")
	edit(f.hogePath, broken, "build")
	f.app.installErr = nil
	edit(f.hogePath, broken, "build", "launch")
	edit(f.hogePath, change(t, broken, `"a"`, `"b"`), "reload")

	f.app.launchErr = errors.New("the simulator is busy")
	f.expect(func() { f.rules <- nil }, "launch", "launch")
	f.app.launchErr = nil
	edit(f.fugaPath, fugaSource, "reload")
}

func TestWatch_TellsClientsWhenCodeDoesNotCompile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	broken := addProperty(t, hogeSource, "n")

	f.set(errBuild, nil)
	edit(f.hogePath, broken, "build")
	f.expectPhase("build_failed")
	edit(f.hogePath, hogeSource) // nothing to do, but the preview is current again
	f.expectPhase("running")

	edit(f.hogePath, broken, "build")
	f.expectPhase("build_failed")
	f.set(nil, nil)
	edit(f.hogePath, broken, "build", "launch")
	f.expectPhase("running")

	f.set(nil, func(string) string { return errorAt(f.hogePath, 6) })
	mistake := change(t, broken, `"a"`, `"b"`)
	edit(f.hogePath, mistake)
	f.expectPhase("build_failed")
	f.set(nil, nil)
	edit(f.hogePath, mistake, "reload")
	f.expectPhase("running")
}

func TestWatch_TellsClientsWhenSwitchShowsOldCode(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.refer(f.fugaPath, "HogeView")
	edit, _ := f.watch(true)
	f.set(errBuild, nil)

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")
	f.switchTo(f.fugaPath, "build", "reload")
	f.expectPhase("build_failed")
	edit(f.hogePath, hogeSource)
	f.expectPhase("running")
}

func TestWatch_TellsClientsWhenAnAddedPreviewIsUndone(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	count := func() int32 {
		events := f.events.all()
		for _, e := range slices.Backward(events) {
			if started := e.GetStreamStarted(); started != nil {
				return int32(len(started.GetPreviewTitles()))
			}
		}
		return -1
	}

	edit(f.hogePath, addProperty(t, hogeSource, "n")+"#Preview { HogeView().blur(3) }\n", "build")
	if got := count(); got != 2 {
		t.Errorf("after adding a preview, there are %v, want 2", got)
	}
	edit(f.hogePath, hogeSource)
	f.expectPhase("running")
	if got := count(); got != 1 {
		t.Errorf("after undoing that, there are %v, want 1", got)
	}
}

func TestWatch_TellsClientsWhenNextPreviewShowsOldCode(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.source = f.fugaPath
	edit, _ := f.watch(true)
	f.set(errBuild, nil)

	edit(f.fugaPath, addProperty(t, fugaSource, "n"), "build")
	f.expect(func() { f.nexts <- struct{}{} }, "reload")
	f.expectPhase("build_failed")
}

// The user asks for a build, and something that the preview does not depend on is broken. The preview is
// as current as before, but that does not answer the user.
func TestWatch_FailedRebuildOfUneditedCode(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(errBuild, nil)
	rebuild := func() { f.rebuilds <- struct{}{} }

	f.expect(rebuild, "build")
	f.expectProblem("build_failed", errBuild.Error())
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`), "reload") // the next result counts
	f.expectProblem("running", "")

	// Undoing an edit does end its failure, even if the user has asked for the build.
	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build")
	f.expect(rebuild, "build")
	f.expectProblem("build_failed", errBuild.Error())
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`))
	f.expectProblem("running", "")

	f.expect(rebuild, "build")
	f.set(nil, nil)
	f.expect(rebuild, "build", "launch")
	f.expectProblem("running", "")
}

// The preview comes from the last successful build. The cause of that stays the thing to fix.
func TestWatch_NextPreviewKeepsTheErrorOfTheFirstBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.source = f.fugaPath
	f.appBuiltNow()
	writeFixtureFile(t, f.dirs.Root, filepath.Base(f.fugaPath), addProperty(t, fugaSource, "n"))
	f.set(errBuild, nil)
	f.watch(false)
	f.expect(func() { f.nexts <- struct{}{} }, "reload")
	f.expectProblem("build_failed", errBuild.Error())
}

// With --build-info, the preview can lack a change for good. The user has to know why.
func TestWatch_BuildInfoTellsThatAChangeIsMissing(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = "build-info.json"
	edit, _ := f.watch(true)

	f.set(nil, func(string) string { return errorAt(f.hogePath, 6) })
	edit(f.hogePath, change(t, hogeSource, `"a"`, `"b"`))
	f.expectProblem("build_failed", "something is wrong")
	f.set(nil, nil)
	edit(f.hogePath, addProperty(t, hogeSource, "n"))
	f.expectProblem("running", errNeedsRebuild.Error())

	writeFixtureFile(t, f.dirs.Root, filepath.Base(f.fugaPath), addProperty(t, fugaSource, "n")) // without an event
	f.switchTo(f.fugaPath, "reload")
	f.expectProblem("running", errNeedsRebuild.Error())

	edit(f.fugaPath, change(t, addProperty(t, fugaSource, "n"), `"fuga"`, `"b"`), "reload")
	f.expectProblem("running", "")
	f.expect(func() { f.rebuilds <- struct{}{} })
	f.expectProblem("running", build.ErrRebuildUnsupported.Error())
}

// A member that only the thunk cannot express is not a mistake of the user.
func TestWatch_ExcludedMemberIsNoFailedBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.set(nil, f.rejectTitle)

	edit(f.hogePath, addProperty(t, hogeSource, "n"), "build", "launch")
	f.expectPhase("running")
}

// With --build-info nothing is rebuilt, so the previews of a file change with a hot reload.
func TestWatch_BuildInfoNextPreviewFollowsTheFile(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = "build-info.json"
	edit, _ := f.watch(false)
	const added = "#Preview { Text(\"added\") }\n"

	edit(f.hogePath, hogeSource+added) // the shown preview is still the same
	f.expect(func() { f.nexts <- struct{}{} }, "reload")
	if !f.shows(`"added"`) {
		t.Error("the added preview is not shown")
	}
	edit(f.hogePath, hogeSource, "reload")
	if f.shows(`"added"`) || !f.shows("HogeView()") {
		t.Error("the first preview is not shown after the other one was removed")
	}
}

func TestWatch_NextPreviewAfterSwitch(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	writeFixtureFile(t, f.dirs.Root, "FugaView.swift", strings.Replace(fugaSource, "#Preview(\"Second\") {", "#Preview(\"Second\") {\n    Text(\"second\")", 1))
	f.watch(true)
	f.switchTo(f.fugaPath, "reload")
	f.expect(func() { f.nexts <- struct{}{} }, "reload") // HogeView.swift has only one
	if !f.shows(`Text("second")`) {
		t.Error("the second preview is not shown")
	}
}

// A relaunch starts the code that the app had, so it does not bring a preview that did not compile.
func TestWatch_RelaunchWithoutTheChosenPreview(t *testing.T) {
	t.Parallel()
	const second = "#Preview { Text(\"second\") }\n"
	broken := strings.Replace(hogeSource, `"a"`, `"broken"`, 1)
	rejectBroken := func(f *watchFixture) {
		f.set(errBuild, func(thunks string) string {
			if strings.Contains(thunks, `"broken"`) {
				return errorAt(f.hogePath, 8)
			}
			return ""
		})
	}
	relaunch := func(f *watchFixture) {
		t.Helper()
		f.expect(func() { f.rules <- nil }, "launch")
		f.expectPhase("build_failed")
	}

	t.Run("removed with --build-info", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		f.pc.BuildInfoPath = "build-info.json"
		edit, _ := f.watch(false)
		rejectBroken(f)
		edit(f.hogePath, hogeSource+second)
		f.expect(func() { f.nexts <- struct{}{} }, "reload")

		edit(f.hogePath, broken)
		relaunch(f)
		edit(f.hogePath, hogeSource, "reload")
		f.expectPhase("running")
		if f.shows(`"second"`) {
			t.Error("the removed preview is shown")
		}
	})
	t.Run("next one", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		writeFixtureFile(t, f.dirs.Root, "HogeView.swift", hogeSource+strings.Replace(second, "second", "broken", 1))
		f.watch(true)
		rejectBroken(f)
		f.expect(func() { f.nexts <- struct{}{} })
		relaunch(f)
	})
	t.Run("built but not launched", func(t *testing.T) {
		t.Parallel()
		f := newWatchFixture(t)
		edit, p := f.watch(true)
		edit(f.hogePath, hogeSource+second, "build", "launch")
		f.expect(func() { f.nexts <- struct{}{} }, "reload")
		f.app.launchErr = errors.New("the simulator is busy")
		edit(f.hogePath, hogeSource, "build", "launch")
		f.stop()

		f.app.launchErr = nil
		if err := p.relaunchOnRequest(t.Context()); err != nil {
			t.Errorf("relaunch = %v, although the app has the chosen preview now", err)
		}
	})
}

// Code that compiles, but that the parser does not understand, makes previews and hot reload disappear without an
// error. While the user edits, it is most likely a mistake, which the compiler explains.
// Not parallel, because it replaces the default logger.
func TestAdopt_WarnsAboutUnreadCodeInTheApp(t *testing.T) {
	const valid, unreadable = "struct A {\n}\n", "struct A {\n}\n}\n"
	tests := []struct {
		name, built, current string
		want                 bool
	}{
		{"read", valid, valid, false},
		{"not read", unreadable, unreadable, true},
		{"edited since the build", valid, unreadable, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			source, dependency := filepath.Join(dir, "A.swift"), filepath.Join(dir, "B.swift")
			paths := []string{source, dependency}
			writeFixtureFile(t, dir, "A.swift", "#Preview { A() }\n")
			writeFixtureFile(t, dir, "B.swift", tt.built)
			ws := newTestWatchState(nil)
			ws.built = readBaseline(paths)
			writeFixtureFile(t, dir, "B.swift", tt.current)
			analysis.ResetCache()
			var log bytes.Buffer
			original := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(original)

			// The dependency is not among the files of the target, because nothing in it can be replaced.
			ws.adopt(&previewTarget{
				sourceFile: source, files: []analysis.FileThunkData{{AbsPath: source}}, code: readBaseline(paths),
			}, "0")

			if got := strings.Contains(log.String(), dependency) && strings.Contains(log.String(), "line=3"); got != tt.want {
				t.Errorf("warns about line 3 of the file: %v, want %v. Log:\n%s", got, tt.want, log.String())
			}
			if strings.Contains(log.String(), source) {
				t.Errorf("warns about the other file:\n%s", log.String())
			}
		})
	}
}
