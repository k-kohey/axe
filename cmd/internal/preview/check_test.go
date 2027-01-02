package preview

import (
	"path/filepath"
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
		"a switch to another file": func(t *testing.T, f *watchFixture) {
			f.expect(func() {
				f.checks <- 1
				f.switches <- f.fugaPath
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
