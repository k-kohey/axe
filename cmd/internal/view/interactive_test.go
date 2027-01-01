package view

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// tui drives a browser like a user: with keys, and by reading the screen.
type tui struct {
	t       *testing.T
	browser *browser
	screen  tcell.SimulationScreen
	ended   chan error
}

func startTUI(t *testing.T, lldb *fakeLLDB, setUp ...func(*browser)) *tui {
	t.Helper()
	ui := &tui{t: t, browser: newBrowser(inspect(t, lldb), false), screen: tcell.NewSimulationScreen("UTF-8"), ended: make(chan error, 1)}
	if err := ui.screen.Init(); err != nil {
		t.Fatal(err)
	}
	ui.screen.SetSize(100, 30)
	for _, f := range setUp {
		f(ui.browser)
	}
	ui.browser.app.SetScreen(ui.screen)
	go func() { ui.ended <- ui.browser.run() }()
	t.Cleanup(ui.browser.app.Stop)
	return ui
}

// press sends keys. They are handled when it returns. "<name>" stands for a special key.
func (ui *tui) press(keys ...string) {
	ui.t.Helper()
	for _, key := range keys {
		event := tcell.NewEventKey(tcell.KeyRune, []rune(key)[0], tcell.ModNone)
		switch key {
		case "<enter>":
			event = tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone)
		case "<esc>":
			event = tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone)
		case "<down>":
			event = tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
		case "<left>":
			event = tcell.NewEventKey(tcell.KeyLeft, 0, tcell.ModNone)
		case "<right>":
			event = tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModNone)
		}
		app := ui.browser.app
		app.QueueUpdateDraw(func() {
			ui.browser.pages.InputHandler()(event, func(p tview.Primitive) { app.SetFocus(p) })
		})
	}
}

// text returns what is on the screen.
func (ui *tui) text() string {
	var b strings.Builder
	ui.browser.app.QueueUpdate(func() {
		cells, width, _ := ui.screen.GetContents()
		for i, cell := range cells {
			if i%width == 0 {
				b.WriteByte('\n')
			}
			b.WriteString(string(cell.Runes))
		}
	})
	return b.String()
}

func (ui *tui) waitFor(want string) {
	ui.t.Helper()
	ui.waitUntil(want, func() bool { return strings.Contains(ui.text(), want) })
}

func (ui *tui) waitUntil(what string, done func() bool) {
	ui.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			ui.t.Fatalf("timeout: %s. The screen shows:\n%s", what, ui.text())
		}
		time.Sleep(time.Millisecond)
	}
}

func (ui *tui) expectNot(unwanted string) {
	ui.t.Helper()
	if text := ui.text(); strings.Contains(text, unwanted) {
		ui.t.Errorf("%q is on the screen:\n%s", unwanted, text)
	}
}

func (ui *tui) waitForEnd() {
	ui.t.Helper()
	select {
	case err := <-ui.ended:
		if err != nil {
			ui.t.Error(err)
		}
	case <-time.After(5 * time.Second):
		ui.t.Fatal("the TUI does not end")
	}
}

func TestInteractiveShowsTreeAndDetail(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)})
	ui.waitFor("UIWindow 402x874")
	ui.waitFor("App.Root ★")

	ui.press("<down>", "<down>", "<enter>")
	ui.waitFor("Detail: UILabel")
	ui.waitFor("0x3")
	ui.expectNot("swiftui")
	ui.expectNot("open snapshot")

	ui.press("<esc>")
	ui.waitFor("View Hierarchy")
	ui.press("<enter>")
	ui.waitFor("Detail: UILabel")
	ui.press("q")
	ui.waitForEnd()
}

func TestInteractiveEndsFromTheTree(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)})
	ui.waitFor("UIWindow")
	ui.press("q")
	ui.waitForEnd()
}

func TestInteractiveShowsWhyLoadingFails(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{err: errors.New("no such process [42]")})
	ui.waitFor("no such process [42]")
	ui.press("q")
	ui.waitForEnd()
}

func TestInteractiveEndsWhileLoading(t *testing.T) {
	loaded := make(chan struct{})
	defer close(loaded)
	ui := startTUI(t, &fakeLLDB{onRun: func() { <-loaded }})
	ui.waitFor("Fetching view hierarchy")
	ui.press("q")
	ui.waitForEnd()
}

func TestInteractiveShowsSwiftUITreeOnlyForItsView(t *testing.T) {
	fetching, fetched := make(chan struct{}), make(chan struct{})
	lldb := &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}
	ui := startTUI(t, lldb)
	ui.waitFor("UIWindow")
	lldb.onRun = func() { fetching <- struct{}{}; <-fetched }
	ui.press("<down>", "<enter>")
	ui.waitFor("Detail: App.Root")
	ui.press("s")
	<-fetching
	ui.press("<esc>", "<down>", "<enter>")
	ui.waitFor("Detail: UILabel")
	ui.expectNot("Fetching")
	fetched <- struct{}{}
	ui.waitUntil("the fetch is over", func() (over bool) {
		ui.browser.app.QueueUpdate(func() { over = !ui.browser.swiftFetching })
		return over
	})
	ui.expectNot("SwiftUI Tree")
}

func TestInteractiveFetchesOneSwiftUITreeAtATime(t *testing.T) {
	fetching, fetched := make(chan struct{}, 9), make(chan struct{})
	lldb := &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}
	ui := startTUI(t, lldb)
	ui.waitFor("UIWindow")
	lldb.onRun = func() { fetching <- struct{}{}; <-fetched }
	ui.press("<down>", "<enter>", "s")
	<-fetching
	ui.press("s", "<esc>", "<enter>", "s")
	ui.waitFor("Fetching SwiftUI tree")
	close(fetched)
	ui.waitFor("SwiftUI Tree (compact)")
	if len(fetching) > 0 {
		t.Error("LLDB was started while it was already attached to the app")
	}
}

func TestInteractiveExpandsAndCollapses(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)})
	ui.waitFor("UILabel")
	ui.press("<down>", "<left>")
	ui.waitFor("UIButton")
	ui.expectNot("UILabel")
	ui.press("<right>")
	ui.waitFor("UILabel")
	ui.press("<enter>")
	ui.waitFor("Detail: App.Root")
}

func TestInteractiveShowsThatThereAreNoViews(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: makeBplistMap(nil, nil)})
	ui.waitFor("no views")
}

func TestInteractiveCyclesThroughTheSwiftUITree(t *testing.T) {
	lldb := &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}
	ui := startTUI(t, lldb)
	ui.waitFor("UIWindow")
	ui.press("<down>", "<enter>")
	ui.waitFor("s swiftui ")
	ui.expectNot("SwiftUI Tree")

	ui.press("s")
	ui.waitFor("SwiftUI Tree (compact)")
	ui.waitFor("s swiftui:compact")
	ui.waitFor("name: Text")
	ui.expectNot("Modifier")
	ui.press("s")
	ui.waitFor("SwiftUI Tree (full)")
	ui.waitFor("s swiftui:full")
	ui.waitFor("name: Modifier")
	ui.press("s")
	ui.waitFor("s swiftui ")
	ui.expectNot("SwiftUI Tree")

	// This view has none.
	ui.press("s", "<esc>", "<down>", "<enter>")
	ui.waitFor("Detail: UILabel")
	ui.expectNot("SwiftUI Tree")
	lldb.commands = nil
	ui.press("s")
	ui.expectNot("SwiftUI")
	if lldb.commands != nil {
		t.Errorf("LLDB got %v for a view without SwiftUI", lldb.commands)
	}
}

func TestInteractiveFetchesTheSwiftUITreeOfEachView(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{swiftUI: swiftUITree, hierarchy: makeBplistMap([]map[string]any{
		{"class": "_UIHostingView<A>", "address": "0xa"},
		{"class": "_UIHostingView<B>", "address": "0xb"},
	}, nil)})
	ui.waitFor("_UIHostingView<A>")
	ui.press("<enter>", "s")
	ui.waitFor(`value: "0xa"`)
	ui.press("<esc>", "<down>", "<enter>")
	ui.waitFor("s swiftui ")
	ui.press("s")
	ui.waitFor(`value: "0xb"`)
}

func TestInteractiveReportsAMissingSwiftUITree(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t), swiftUI: `{"error":"no data"}`})
	ui.waitFor("UIWindow")
	ui.press("<down>", "<enter>")
	ui.waitFor("Detail: App.Root")
	ui.press("s")
	ui.waitFor("no data")
	ui.expectNot("SwiftUI Tree")
}

func TestInteractiveOpensTheSnapshot(t *testing.T) {
	opened := make(chan string, 2)
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)}, func(b *browser) {
		b.open = func(path string) error { opened <- path; return nil }
	})
	ui.waitFor("UIWindow")
	ui.press("<enter>")
	ui.waitFor("Detail: UIWindow")
	ui.press("o", "<esc>", "<down>", "<enter>") // the window has no picture
	ui.waitFor("o open snapshot")
	ui.press("o")
	select {
	case path := <-opened:
		if !strings.Contains(path, "0x2") {
			t.Errorf("opened %s", path)
		}
	case <-time.After(5 * time.Second):
		t.Error("nothing was opened")
	}
}

func TestInteractiveShowsTheSnapshotInTerminalsWithImages(t *testing.T) {
	ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)}, func(b *browser) { *b = *newBrowser(b.inspector, true) })
	ui.waitFor("UIWindow")
	ui.press("<enter>")
	ui.waitFor("Detail: UIWindow")
	ui.waitFor("Snapshot ─")
	ui.expectNot("▄")
	ui.press("<esc>", "<down>", "<enter>")
	ui.waitFor("Snapshot (o: open)")
	ui.waitFor("▄") // a part of the picture
}

func TestInteractiveSelectsWhatTheFilterPicks(t *testing.T) {
	for _, tt := range []struct {
		name   string
		picked string
		err    error
		want   string
	}{
		{"view", "0x4", nil, "Detail: UIButton"},
		{"nothing", "", nil, "Detail: UIWindow"},
		{"canceled", "0x4", errors.New("exit status 130"), "Detail: UIWindow"},
		{"unknown address", "0x99", nil, "Detail: UIWindow"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			offered := make(chan []string, 1)
			ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)}, func(b *browser) {
				b.pick = func(lines []string) (string, error) {
					offered <- lines
					return tt.picked, tt.err
				}
			})
			ui.waitFor("UIWindow")
			ui.press("f")
			if lines := <-offered; len(lines) != 4 || lines[0] != "0x1\t  UIWindow 402x874" || lines[3] != "0x4\t    UIButton" {
				t.Errorf("offered %q", lines)
			}
			ui.press("<enter>")
			ui.waitFor(tt.want)
		})
	}
	t.Run("view in a collapsed one", func(t *testing.T) {
		ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)}, func(b *browser) {
			b.pick = func([]string) (string, error) { return "0x3", nil }
		})
		ui.waitFor("UIWindow")
		ui.press("<left>", "f", "<enter>")
		ui.waitFor("Detail: UILabel")
		ui.press("<esc>")
		ui.waitFor("UILabel")
	})
	t.Run("without fzf", func(t *testing.T) {
		ui := startTUI(t, &fakeLLDB{hierarchy: screen(t)})
		ui.waitFor("UIWindow")
		ui.press("f", "<enter>")
		ui.waitFor("Detail: UIWindow")
	})
}

// tview takes "[red]" for a color and hides it.
func TestInteractiveShowsBracketsOfTheApp(t *testing.T) {
	hierarchy := makeBplistMap([]map[string]any{{
		"class": "_TtMangled", "address": "0x2",
		"layer":       map[string]any{"class": "Layer<[B]>", "address": "0x9"},
		"constraints": []any{map[string]any{"firstItem": "0x2", "secondItem": "0x3", "priority": 1000.0, "multiplier": 1.0}},
		"subviews":    []any{map[string]any{"class": "UILabel", "address": "0x3"}},
	}}, map[string]string{"_TtMangled": "UIHostingView<[A]>/UIView"})
	lldb := &fakeLLDB{hierarchy: hierarchy, swiftUI: `[{"type":"SwiftUI.Text","value":"[OK]","size":"(1, 1)"}]`}
	offered := make(chan []string, 1)
	ui := startTUI(t, lldb, func(b *browser) {
		b.inspector.demangle = func([]string) map[string]string { return map[string]string{"_TtMangled": "HostingView<[Int]>"} }
		b.pick = func(lines []string) (string, error) { offered <- lines; return "", nil }
	})
	ui.waitFor("HostingView<[Int]>")
	ui.press("f")
	if lines := <-offered; !strings.Contains(lines[0], "HostingView<[Int]>") {
		t.Errorf("offered to fzf: %q", lines)
	}
	ui.press("<enter>", "s")
	ui.waitFor("Detail: HostingView<[Int]>")
	ui.waitFor("UIHostingView<[A]>/UIView")
	ui.waitFor("Layer<[B]>")
	ui.waitFor("HostingView<[Int]>.notAnAttribute == UILabel.notAnAttribute")
	ui.waitFor("[OK]")
}
