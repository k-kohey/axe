package preview

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestWatch_FileSavedDuringTwoBuilds(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	edit, _ := f.watch(true)
	f.duringBuild = func(build int) {
		if build < 3 {
			f.save(f.hogePath, addProperty(t, hogeSource, fmt.Sprintf("n%d", build)))
		}
	}

	edit(f.hogePath, addProperty(t, hogeSource, "n0"), "build", "launch", "build", "launch", "build", "launch")
	edit(f.hogePath, change(t, addProperty(t, hogeSource, "n2"), `"a"`, `"b"`), "reload")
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
		log.finish(code)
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
	if !log.generated(path) {
		t.Error("the build has overwritten the edit")
	}
	build(false)
	if log.generated(path) {
		t.Error("builds do not write the file anymore")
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
	f := newWatchFixture(t)
	piyo := f.addView("PiyoView", source, property("name", 4), property("body", 10))
	f.refer(f.hogePath, "PiyoView")
	edit, _ := f.watch(true)
	edit(piyo, change(t, change(t, source, `"name"`, "\n\"name\""), `"b"`, `"c"`), "build", "launch")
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
}
