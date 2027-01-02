package preview

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// write changes a file, which the watcher has yet to report.
func (f *watchFixture) write(path, source string) {
	f.t.Helper()
	writeFixtureFile(f.t, filepath.Dir(path), filepath.Base(path), source)
}

// remove deletes a file, which the watcher has yet to report.
func (f *watchFixture) remove(path string) {
	f.t.Helper()
	if err := os.Remove(path); err != nil {
		f.t.Fatal(err)
	}
}

// check asks the loop whether the app shows the current code. It returns why not, and checks what the loop
// has done until then.
func (f *watchFixture) check(number int64, want ...string) (problem string) {
	f.t.Helper()
	f.expect(func() { f.checks <- number }, want...)
	return f.answer(number).GetProblem()
}

func (f *watchFixture) answer(number int64) *pb.Checked {
	f.t.Helper()
	var answer *pb.Checked
	waitForCondition(f.t, time.Minute, func() bool {
		for _, e := range f.events.of("s") {
			if e.GetChecked().GetNumber() == number {
				answer = e.GetChecked()
			}
		}
		return answer != nil
	})
	return answer
}

func TestCheck(t *testing.T) {
	t.Parallel()
	faded := change(t, hogeSource, "Text(title)", "Text(title).opacity(0.5)")
	usesNew := change(t, hogeSource, "Text(title)", "NewView()")
	for name, test := range map[string]func(t *testing.T, f *watchFixture){
		"nothing has changed": func(t *testing.T, f *watchFixture) {
			if problem := f.check(1); problem != "" {
				t.Errorf("problem = %q", problem)
			}
		},
		"an edit": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, faded)
			if problem := f.check(1, "reload"); problem != "" || !f.shows("opacity(0.5)") {
				t.Errorf("problem = %q, shows the edit = %v", problem, f.shows("opacity(0.5)"))
			}
			f.expect(func() { f.save(f.hogePath, faded) }) // the watcher reports it only now
		},
		"an edit that needs a rebuild": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, addProperty(t, hogeSource, "n"))
			if problem := f.check(1, "build", "launch"); problem != "" {
				t.Errorf("problem = %q", problem)
			}
		},
		"an edit whose rebuild waits for others": func(t *testing.T, f *watchFixture) {
			f.expect(func() {
				f.save(f.hogePath, addProperty(t, hogeSource, "n"))
				time.Sleep(watch.TrackedDebounceDelay * 2)
				f.checks <- 1
			}, "build", "launch")
			if problem := f.answer(1).GetProblem(); problem != "" {
				t.Errorf("problem = %q", problem)
			}
		},
		"a mistake": func(t *testing.T, f *watchFixture) {
			f.set(nil, func(thunks string) string {
				if strings.Contains(thunks, "typo") {
					return errorAt(f.hogePath, 5)
				}
				return ""
			})
			f.write(f.hogePath, change(t, hogeSource, "Text(title)", "Text(typo)"))
			for _, number := range []int64{1, 2} { // the second time without another try
				phases := len(f.phases())
				if problem := f.check(number); !strings.Contains(problem, "HogeView.swift:5") {
					t.Errorf("problem %d = %q, want the error of the compiler", number, problem)
				}
				if got := len(f.phases()) - phases; number == 2 && got != 0 {
					t.Errorf("the same code was tried again: %q", f.phases())
				}
			}
			f.write(f.hogePath, hogeSource)
			if problem := f.check(3); problem != "" {
				t.Errorf("problem after undoing it = %q", problem)
			}
		},
		"a mistake that an edit elsewhere corrects": func(t *testing.T, f *watchFixture) {
			f.set(nil, func(thunks string) string {
				if strings.Contains(thunks, "NewView()") && !f.taken("build") {
					return errorAt(f.hogePath, 5)
				}
				return ""
			})
			f.write(f.hogePath, usesNew)
			if problem := f.check(1); problem == "" {
				t.Error("no problem without the new view")
			}
			f.write(filepath.Join(f.dirs.Root, "NewView.swift"), "import SwiftUI\n")
			if problem := f.check(2, "build", "launch"); problem != "" {
				t.Errorf("problem with the new view = %q", problem)
			}
		},
		// The preview may use the other file only since the hot reload.
		"edits of the preview and of another file": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, faded)
			f.write(f.fugaPath, addProperty(t, fugaSource, "n"))
			f.fail(errBuild)
			for number, actions := range [][]string{{"reload", "build"}, nil} {
				if problem := f.check(int64(number+1), actions...); !strings.Contains(problem, errBuild.Error()) {
					t.Errorf("problem %d = %q, want the error of the build", number+1, problem)
				}
			}
			f.fail(nil)
			f.write(f.fugaPath, addProperty(t, fugaSource, "m"))
			if problem := f.check(3, "build", "launch"); problem != "" {
				t.Errorf("problem after the build = %q", problem)
			}
			if problem := f.check(4); problem != "" {
				t.Errorf("problem when asked again = %q", problem)
			}
		},
		"an edit of a file that the preview does not use": func(t *testing.T, f *watchFixture) {
			f.write(f.fugaPath, addProperty(t, fugaSource, "n"))
			if problem := f.check(1); problem != "" {
				t.Errorf("problem = %q", problem)
			}
		},
		"another file that is deleted": func(t *testing.T, f *watchFixture) {
			f.remove(f.fugaPath)
			if problem := f.check(1); problem != "" {
				t.Errorf("problem = %q", problem)
			}
		},
		"a file that the preview uses since an edit, and that is deleted": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, change(t, hogeSource, "Text(title)", "FugaView()"))
			if problem := f.check(1, "reload"); problem != "" {
				t.Errorf("problem after the edit = %q", problem)
			}
			f.remove(f.fugaPath)
			f.fail(errBuild)
			for number, actions := range [][]string{{"build"}, nil} {
				if problem := f.check(int64(number+2), actions...); !strings.Contains(problem, errBuild.Error()) {
					t.Errorf("problem %d = %q, want the error of the build", number+2, problem)
				}
			}
			f.fail(nil)
			f.write(f.hogePath, faded) // may still use it, as far as axe can tell
			if problem := f.check(4, "reload", "build", "launch"); problem != "" {
				t.Errorf("problem without the file = %q", problem)
			}
			if problem := f.check(5); problem != "" {
				t.Errorf("problem when asked again = %q", problem)
			}
		},
		"a switch after an edit to a file that does not use it": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, faded)
			if problem := f.check(1, "reload"); problem != "" {
				t.Errorf("problem after the edit = %q", problem)
			}
			f.switchTo(f.fugaPath, "reload")
			if problem := f.check(2); problem != "" {
				t.Errorf("problem after the switch = %q", problem)
			}
			// The app still has the edit of the first file.
			f.write(f.hogePath, change(t, hogeSource, "Text(title)", "Text(title).opacity(0.9)"))
			f.write(f.fugaPath, change(t, fugaSource, `Text("fuga")`, "HogeView()"))
			if problem := f.check(3, "reload", "build", "launch"); problem != "" {
				t.Errorf("problem after using the first file = %q", problem)
			}
		},
		"an edit that is undone after a switch": func(t *testing.T, f *watchFixture) {
			f.write(f.hogePath, faded)
			if problem := f.check(1, "reload"); problem != "" {
				t.Errorf("problem after the edit = %q", problem)
			}
			f.switchTo(f.fugaPath, "reload")
			f.write(f.hogePath, hogeSource)
			f.write(f.fugaPath, change(t, fugaSource, `Text("fuga")`, "HogeView()"))
			if problem := f.check(2, "reload", "launch"); problem != "" {
				t.Errorf("problem after using the first file = %q", problem)
			}
		},
		"a file with a mistake that is deleted": func(t *testing.T, f *watchFixture) {
			broken := filepath.Join(f.dirs.Root, "Broken.swift")
			f.write(broken, "struct Broken {\n")
			f.write(f.hogePath, addProperty(t, hogeSource, "n"))
			f.fail(errBuild)
			for number, actions := range [][]string{{"build"}, nil} {
				if problem := f.check(int64(number+1), actions...); !strings.Contains(problem, errBuild.Error()) {
					t.Errorf("problem %d = %q, want the error of the build", number+1, problem)
				}
			}
			f.fail(nil)
			f.remove(broken)
			if problem := f.check(3, "build", "launch"); problem != "" {
				t.Errorf("problem without the file = %q", problem)
			}
		},
		"a file with a mistake that is deleted after a rebuild": func(t *testing.T, f *watchFixture) {
			broken := filepath.Join(f.dirs.Root, "Broken.swift")
			f.write(broken, "struct Broken {\n")
			f.fail(errBuild)
			f.expect(func() { f.rebuilds <- struct{}{} }, "build")
			if problem := f.check(1); !strings.Contains(problem, errBuild.Error()) {
				t.Errorf("problem = %q, want the error of the build", problem)
			}
			f.fail(nil)
			f.remove(broken)
			if problem := f.check(2, "build", "launch"); problem != "" {
				t.Errorf("problem without the file = %q", problem)
			}
		},
		"an app that is gone": func(t *testing.T, f *watchFixture) {
			f.mu.Lock()
			f.crashed = true
			f.mu.Unlock()
			if problem := f.check(1); !strings.Contains(problem, "did not survive") {
				t.Errorf("problem = %q, want that the app is gone", problem)
			}
			f.expectProblem("running", "did not survive")
			f.expect(func() { f.rebuilds <- struct{}{} }, "build", "launch")
			if problem := f.check(2); problem != "" {
				t.Errorf("problem after starting it again = %q", problem)
			}
		},
		"an edit while the app is asked": func(t *testing.T, f *watchFixture) {
			f.mu.Lock()
			f.onPing = func() { f.write(f.hogePath, faded) }
			f.mu.Unlock()
			if problem := f.check(1, "reload"); problem != "" || !f.shows("opacity(0.5)") {
				t.Errorf("problem = %q, shows the edit = %v", problem, f.shows("opacity(0.5)"))
			}
		},
		"a switch to another file": func(t *testing.T, f *watchFixture) {
			f.expect(func() {
				f.checks <- 1
				f.switches <- &pb.Show{File: f.fugaPath}
				f.checks <- 2
			}, "reload")
			if problem := f.answer(2).GetProblem(); problem != "" || !f.shows("FugaView()") {
				t.Errorf("problem = %q, shows the file = %v", problem, f.shows("FugaView()"))
			}
			events := f.events.all()
			if last := events[len(events)-1]; last.GetChecked().GetNumber() != 2 {
				t.Errorf("last event = %v, want the answer after the switch", last)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.watch(true)
			test(t, f)
		})
	}
}

func TestCheck_SwitchToFileThatUsesDeletedOne(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addView("PiyoView", piyoSource, property("body", 8))
	f.refer(f.fugaPath, "PiyoView")
	f.watch(true)
	f.remove(piyo)
	if problem := f.check(1); problem != "" {
		t.Errorf("problem of a preview that does not use it = %q", problem)
	}
	f.switchTo(f.fugaPath, "build", "launch")
	if problem := f.check(2); problem != "" {
		t.Errorf("problem after the switch = %q", problem)
	}
}

// Without the Index Store, the preview may depend on any file.
func TestCheck_UnknownDependencies(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	_, p := f.watch(true)
	if p.ws.target.depGraph != nil {
		t.Fatal("the dependencies are known")
	}
	if problem := f.check(1); problem != "" {
		t.Errorf("problem before the edit = %q", problem)
	}
	edited := addProperty(t, fugaSource, "n")
	f.write(f.fugaPath, edited)
	if problem := f.check(2, "build", "launch"); problem != "" {
		t.Errorf("problem = %q", problem)
	}
	f.expect(func() { f.save(f.fugaPath, edited) }) // the watcher reports it only now

	// This passes for an edit at first.
	f.duringBuild = func(int) {
		f.write(filepath.Join(f.dirs.Root, "Generated.swift"), fmt.Sprintf("let generated = %d\n", time.Now().UnixNano()))
	}
	f.write(f.fugaPath, addProperty(t, fugaSource, "m"))
	if problem := f.check(3, slices.Repeat([]string{"build", "launch"}, generatedAfter+1)...); problem != "" {
		t.Errorf("problem with a generated file = %q", problem)
	}
	f.write(f.fugaPath, addProperty(t, fugaSource, "o"))
	if problem := f.check(4, "build", "launch"); problem != "" {
		t.Errorf("problem after the next edit = %q", problem)
	}
}

func TestCheck_UnknownDependencyDeleted(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	f.watch(true)
	f.remove(f.fugaPath)
	if problem := f.check(1, "build", "launch"); problem != "" {
		t.Errorf("problem = %q", problem)
	}
	if problem := f.check(2); problem != "" {
		t.Errorf("problem when asked again = %q", problem)
	}
}

// Streams share the code of the last build, but each one has its own app.
func TestCheck_UnknownDependencyDeletedForTwoStreams(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	f.watch(true)
	first := f.checks
	f.newSession()
	f.checks = make(chan int64, 1)
	f.watch(true)
	second := f.checks
	f.waitUntilIdle() // otherwise, they can notice it at their start
	f.remove(f.fugaPath)
	for i, checks := range []chan int64{first, second} {
		f.checks = checks
		if problem := f.check(int64(i+1), "build", "launch"); problem != "" {
			t.Errorf("problem of stream %d = %q", i+1, problem)
		}
	}
}

func TestCheck_UnknownDependencyDeletedBeforeSwitch(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	piyo := f.addView("PiyoView", "import SwiftUI\nstruct PiyoView: View {\n    var body: some View { Text(\"piyo\") }\n}\n#Preview { PiyoView() }\n")
	f.cache.Set(nil)
	f.watch(true)
	f.waitUntilIdle()
	f.remove(f.fugaPath)
	f.switchTo(piyo, "reload", "build", "launch")
	if problem := f.check(1); problem != "" {
		t.Errorf("problem = %q", problem)
	}
}

// The watcher does not report that the file was deleted, only the last edit before that.
func TestCheck_UnknownDependencyDeletedAfterEdit(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	f.watch(true)
	f.remove(f.fugaPath)
	f.changes[0] <- watch.Change{Path: f.fugaPath, At: time.Now()}
	for number := range int64(2) {
		f.checks <- number + 1
		if problem := f.answer(number + 1).GetProblem(); problem != "" {
			t.Errorf("problem %d = %q", number+1, problem)
		}
	}
}

func TestCheck_UnknownDependencySavedDuringFirstBuild(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.cache.Set(nil)
	f.buildApp(func() { f.write(f.fugaPath, addProperty(t, fugaSource, "n")) })
	f.watch(true)
	if problem := f.check(1, "build", "launch"); problem != "" {
		t.Errorf("problem = %q", problem)
	}
}

func TestCheck_BuildInfoAfterUndo(t *testing.T) {
	t.Parallel()
	type step struct {
		code    string
		actions []string
		want    string
	}
	lacks := errNeedsRebuild.Error()
	faded := change(t, hogeSource, "Text(title)", "Text(title).opacity(0.5)")
	for name, steps := range map[string][]step{
		"of everything": {
			{addProperty(t, hogeSource, "n"), nil, lacks},
			{addProperty(t, faded, "n"), []string{"reload"}, lacks},
			{hogeSource, []string{"reload"}, ""}, // without the opacity
			{hogeSource, nil, ""},
			{addProperty(t, hogeSource, "n"), nil, lacks},
		},
		"of what needs the rebuild": {
			{faded, []string{"reload"}, ""},
			{addProperty(t, faded, "n"), nil, lacks},
			{faded, []string{"reload"}, ""},
			{hogeSource, []string{"reload"}, ""},
		},
		// The title of the first step is not in the thunk of the last one.
		"of a removal": {
			{change(t, hogeSource, `"a"`, `"b"`), []string{"reload"}, ""},
			{change(t, hogeSource, "    var title: String {\n        \"a\"\n    }\n", ""), nil, lacks},
			{hogeSource, []string{"launch"}, ""},
		},
		"of a new name": {
			{strings.ReplaceAll(hogeSource, "HogeView", "PiyoView"), nil, lacks},
			{hogeSource, []string{"launch"}, ""},
			{faded, []string{"reload"}, ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
			f.appBuiltNow() // after all files were written
			f.watch(true)
			for i, step := range steps {
				f.write(f.hogePath, step.code)
				if problem := f.check(int64(i+1), step.actions...); problem != step.want {
					t.Errorf("problem %d = %q, want %q", i+1, problem, step.want)
				}
				if step.want == "" && f.shows("opacity") != (step.code == faded) {
					t.Errorf("step %d: wrong code:\n%s", i+1, f.thunk)
				}
			}
		})
	}
}

// Thunks need not replace such a file, and it may be one that they cannot replace.
func TestCheck_BuildInfoAfterUndoInDependency(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	piyo := f.addPiyo("PiyoView")
	f.appBuiltNow()
	f.watch(true)
	f.set(nil, func(thunks string) string {
		if strings.Contains(thunks, "extension PiyoView") {
			return errorAt(piyo, 5)
		}
		return ""
	})
	f.write(piyo, addProperty(t, piyoSource, "n"))
	if problem := f.check(1); problem != errNeedsRebuild.Error() {
		t.Errorf("problem after the edit = %q", problem)
	}
	f.write(piyo, piyoSource)
	if problem := f.check(2, "launch"); problem != "" {
		t.Errorf("problem after the undo = %q", problem)
	}
}

// The switch comes before the watcher reports the undo.
func TestCheck_BuildInfoSwitchAfterUndo(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.refer(f.fugaPath, "HogeView")
	f.appBuiltNow() // after all files were written
	f.watch(true)
	f.write(f.hogePath, addProperty(t, hogeSource, "n"))
	if problem := f.check(1); problem != errNeedsRebuild.Error() {
		t.Errorf("problem after the edit = %q", problem)
	}
	f.write(f.hogePath, hogeSource)
	f.switchTo(f.fugaPath, "reload", "launch")
	if problem := f.check(2); problem != "" {
		t.Errorf("problem after the switch = %q", problem)
	}
}

// An app that another build system has to build cannot catch up by itself.
func TestCheck_BuildInfo(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(t *testing.T, f *watchFixture) (actions []string){
		"a change that hot reload cannot show": func(t *testing.T, f *watchFixture) []string {
			f.write(f.hogePath, addProperty(t, hogeSource, "n"))
			return nil
		},
		"another file that the preview may use": func(t *testing.T, f *watchFixture) []string {
			f.write(f.hogePath, change(t, hogeSource, "Text(title)", "Text(title).opacity(0.5)"))
			f.write(f.fugaPath, addProperty(t, fugaSource, "n"))
			return []string{"reload"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWatchFixture(t)
			f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
			f.watch(true)
			if problem := f.check(1); problem != "" {
				t.Errorf("problem before the edit = %q", problem)
			}
			for number, actions := range [][]string{edit(t, f), nil} {
				if problem := f.check(int64(number+2), actions...); problem != errNeedsRebuild.Error() {
					t.Errorf("problem %d = %q, want %q", number+2, problem, errNeedsRebuild)
				}
			}
		})
	}
}

// The thunk for another preview leaves out what does not compile. The user has to learn about it all the same.
func TestCheck_BuildInfoMistakeInOtherPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.refer(f.fugaPath, "HogeView")
	f.appBuiltNow()
	f.set(nil, func(thunks string) string {
		if strings.Contains(thunks, "typo") {
			return errorAt(f.hogePath, 5)
		}
		return ""
	})
	f.watch(true)
	expectMistake := func(number int64) {
		t.Helper()
		if problem := f.check(number); !strings.Contains(problem, "something is wrong") {
			t.Errorf("problem %d = %q, want that of the compiler", number, problem)
		}
	}
	f.write(f.hogePath, change(t, hogeSource, "Text(title)", "Text(typo)"))
	expectMistake(1)
	f.switchTo(f.fugaPath, "reload")
	expectMistake(2)
	f.switchTo(f.hogePath, "launch")
	expectMistake(3)
	f.write(f.hogePath, hogeSource)
	if problem := f.check(4, "launch"); problem != "" {
		t.Errorf("problem after the undo = %q", problem)
	}
}

// The thunk of the last switch does not have the title that an earlier one has replaced.
func TestCheck_BuildInfoMemberRemovedDuringOtherPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.appBuiltNow()
	f.watch(true)
	f.write(f.hogePath, change(t, hogeSource, `"a"`, `"b"`))
	if problem := f.check(1, "reload"); problem != "" {
		t.Errorf("problem after the edit = %q", problem)
	}
	f.switchTo(f.fugaPath, "reload")
	f.write(f.hogePath, change(t, hogeSource, "    var title: String {\n        \"a\"\n    }\n", ""))
	f.switchTo(f.hogePath, "reload")
	if problem := f.check(2); problem != errNeedsRebuild.Error() {
		t.Errorf("problem after the removal = %q", problem)
	}
	f.write(f.hogePath, hogeSource)
	if problem := f.check(3, "launch"); problem != "" {
		t.Errorf("problem after the undo = %q", problem)
	}
}

// A change that hot reload cannot show matters only to previews that use it.
func TestCheck_BuildInfoChangeOfOtherPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.appBuiltNow()
	f.watch(true)
	f.write(f.hogePath, addProperty(t, hogeSource, "n"))
	if problem := f.check(1); problem != errNeedsRebuild.Error() {
		t.Errorf("problem after the edit = %q", problem)
	}
	f.switchTo(f.fugaPath, "reload")
	if problem := f.check(2); problem != "" {
		t.Errorf("problem of the other preview = %q", problem)
	}
	usesHoge := change(t, fugaSource, `Text("fuga")`, "HogeView()")
	f.write(f.fugaPath, usesHoge)
	if problem := f.check(3, "reload"); problem != errNeedsRebuild.Error() {
		t.Errorf("problem after using the changed file = %q", problem)
	}
	f.write(f.hogePath, hogeSource)
	if problem := f.check(4, "launch"); problem != "" {
		t.Errorf("problem after the undo = %q", problem)
	}
}

func TestCheck_BuildInfoBodyUndoneDuringOtherPreview(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
	f.appBuiltNow()
	f.watch(true)
	f.write(f.hogePath, change(t, hogeSource, "Text(title)", "Text(title).opacity(0.5)"))
	if problem := f.check(1, "reload"); problem != "" {
		t.Errorf("problem after the edit = %q", problem)
	}
	f.switchTo(f.fugaPath, "reload")
	f.write(f.hogePath, hogeSource)
	f.write(f.fugaPath, change(t, fugaSource, `Text("fuga")`, "HogeView()"))
	if problem := f.check(2, "reload", "launch"); problem != "" {
		t.Errorf("problem after the undo = %q", problem)
	}
}

// axe takes another way to launch the app if it cannot use the app as it is, which then ends at the attempt to build.
func TestCheck_BuildInfoChangesOfUsedFile(t *testing.T) {
	t.Parallel()
	for start, prepare := range map[string]func(f *watchFixture){
		"all members can be replaced":     func(*watchFixture) {},
		"one member cannot be replaced":   func(f *watchFixture) { f.set(nil, f.rejectTitle) },
		"the previewed file has no index": func(f *watchFixture) { f.cache.Set(nil) },
	} {
		for name, test := range map[string]struct{ before, after func(f *watchFixture) }{
			"deleted": {func(*watchFixture) {}, func(f *watchFixture) { f.remove(f.fugaPath) }},
			"saved after the build": {func(f *watchFixture) {
				f.write(f.fugaPath, change(t, fugaSource, `Text("fuga")`, `Text("piyo")`))
			}, func(*watchFixture) {}},
		} {
			t.Run(start+", "+name, func(t *testing.T) {
				t.Parallel()
				f := newWatchFixture(t)
				f.pc.BuildInfoPath = filepath.Join(f.dirs.Root, "build-info.json")
				f.appBuiltNow()
				test.before(f)
				prepare(f)
				f.watch(false)
				f.write(f.hogePath, change(t, hogeSource, "    HogeView()\n", "    HogeView()\n    FugaView()\n"))
				f.check(1, "reload")
				test.after(f)
				if problem := f.check(2); problem != errNeedsRebuild.Error() {
					t.Errorf("problem = %q, want %q", problem, errNeedsRebuild)
				}
			})
		}
	}
}
