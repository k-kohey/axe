package view

import (
	"fmt"
	"io"
	"log/slog"
	"math"
	"os/exec"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"gopkg.in/yaml.v3"
)

// swiftUIMode represents the SwiftUI tree display mode.
type swiftUIMode int

const (
	swiftUIOff swiftUIMode = iota
	swiftUICompact
	swiftUIFull
)

func RunInteractive(appName string, device string) error {
	// Suppress all logs during TUI to avoid corrupting the terminal output.
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
		Level: slog.Level(math.MaxInt),
	})))
	defer slog.SetDefault(prev)

	b := newBrowser(newInspector(appName, device), supportsInlineImage())
	if _, err := exec.LookPath("fzf"); err == nil {
		b.pick = runFzfFilter
	}
	b.open = func(path string) error { return exec.Command("open", path).Start() }
	return b.run()
}

// browser is the TUI. It first shows that it is loading, then the tree of views, and for a
// selected view the detail. Only the event loop of app may use its fields.
type browser struct {
	inspector *inspector
	pick      func(lines []string) (address string, err error) // nil if there is no fzf
	open      func(path string) error

	app          *tview.Application
	pages        *tview.Pages
	loadingView  *tview.TextView
	treeView     *tview.TreeView
	detailView   *tview.TextView
	detailFooter *tview.TextView
	snapshotView *tview.Image // nil if the terminal cannot show images

	classmap  map[string]string
	demangled map[string]string
	classes   map[string]string // by address

	// What the detail page shows.
	current       UIKitView
	swiftMode     swiftUIMode
	swiftJSON     []byte // nil before it was fetched
	swiftFetching bool   // also true while LLDB is busy with a view that was left
}

func newBrowser(i *inspector, showImages bool) *browser {
	b := &browser{
		inspector:    i,
		app:          tview.NewApplication(),
		pages:        tview.NewPages(),
		loadingView:  tview.NewTextView().SetDynamicColors(true),
		treeView:     tview.NewTreeView(),
		detailView:   tview.NewTextView().SetDynamicColors(true).SetScrollable(true),
		detailFooter: tview.NewTextView(),
	}
	b.loadingView.SetInputCapture(b.handleLoadingKey)
	b.treeView.SetBorder(true).SetTitle(" View Hierarchy ")
	b.treeView.SetInputCapture(b.handleTreeKey)
	b.detailView.SetBorder(true)
	b.detailView.SetInputCapture(b.handleDetailKey)

	treeFooter := tview.NewTextView().
		SetText(" ↑↓ navigate  → expand  ← collapse  Enter detail  f filter  q quit")
	treePage := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(b.treeView, 0, 1, true).
		AddItem(treeFooter, 1, 0, false)

	detailContent := tview.NewFlex().AddItem(b.detailView, 0, 7, true)
	if showImages {
		b.snapshotView = tview.NewImage()
		b.snapshotView.SetBorder(true)
		detailContent.AddItem(b.snapshotView, 0, 3, false)
	}
	detailPage := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(detailContent, 0, 1, true).
		AddItem(b.detailFooter, 1, 0, false)

	b.pages.AddPage("loading", b.loadingView, true, true)
	b.pages.AddPage("tree", treePage, true, false)
	b.pages.AddPage("detail", detailPage, true, false)
	b.app.SetRoot(b.pages, true)
	return b
}

func (b *browser) run() error {
	go b.load()
	return b.app.Run()
}

// spin shows an animation until stop is called, and nothing after that.
func (b *browser) spin(show func(frame rune)) (stop func()) {
	done := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			b.app.QueueUpdateDraw(func() {
				select {
				case <-done:
				default:
					show(spinChars[i%len(spinChars)])
				}
			})
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	return func() { close(done) }
}

func (b *browser) load() {
	stop := b.spin(func(frame rune) {
		b.loadingView.SetText(fmt.Sprintf("\n   %c Fetching view hierarchy...", frame))
	})
	data, err := b.inspector.fetchHierarchy()
	if err != nil {
		stop()
		b.app.QueueUpdateDraw(func() {
			b.loadingView.SetText("\n   Error: " + tview.Escape(err.Error()))
		})
		return
	}
	demangled := b.inspector.demangle(collectClassNames(data))
	stop()
	b.app.QueueUpdateDraw(func() { b.showTree(data, demangled) })
}

func (b *browser) handleLoadingKey(event *tcell.EventKey) *tcell.EventKey {
	if event.Rune() == 'q' {
		b.app.Stop()
		return nil
	}
	return event
}

func (b *browser) showTree(data *rawBplistData, demangled map[string]string) {
	if len(data.Views) == 0 {
		b.loadingView.SetText("\n   The app has no views.")
		return
	}
	b.classmap = data.Classmap
	b.demangled = demangled
	b.classes = buildAddressClassMap(data.Views, demangled)

	root := tview.NewTreeNode("Root").SetSelectable(false)
	for _, child := range buildTreeNodes(data.Views, data.Classmap, demangled) {
		root.AddChild(child)
	}
	b.treeView.SetRoot(root).SetCurrentNode(root.GetChildren()[0])
	b.pages.SwitchToPage("tree")
}

func (b *browser) handleTreeKey(event *tcell.EventKey) *tcell.EventKey {
	switch event.Key() {
	case tcell.KeyEnter:
		node := b.treeView.GetCurrentNode()
		if node == nil {
			return event
		}
		view, ok := node.GetReference().(*rawViewNode)
		if !ok {
			return event
		}
		b.showDetail(*view)
		return nil
	case tcell.KeyRight, tcell.KeyLeft:
		if node := b.treeView.GetCurrentNode(); node != nil {
			node.SetExpanded(event.Key() == tcell.KeyRight)
		}
		return nil
	case tcell.KeyRune:
		switch event.Rune() {
		case 'q':
			b.app.Stop()
			return nil
		case 'f':
			b.filter()
			return nil
		}
	default:
	}
	return event
}

// filter lets the user search for a view with fzf and selects it in the tree.
func (b *browser) filter() {
	if b.pick == nil {
		return
	}
	root := b.treeView.GetRoot()
	lines := flattenTreeNodes(root, 0)
	b.app.Suspend(func() {
		address, err := b.pick(lines)
		if err != nil || address == "" {
			return
		}
		if target := findTreeNodeByAddress(root, address); target != nil {
			for _, node := range b.treeView.GetPath(target) {
				node.SetExpanded(true)
			}
			b.treeView.SetCurrentNode(target)
		}
	})
}

func (b *browser) showDetail(view rawViewNode) {
	b.current = b.inspector.detailOf(view, b.classmap, b.demangled)
	b.swiftMode = swiftUIOff
	b.swiftJSON = nil

	b.updateDetail()
	b.detailView.SetTitle(fmt.Sprintf(" Detail: %s ", tview.Escape(b.current.Class)))
	b.detailView.ScrollToBeginning()
	b.pages.SwitchToPage("detail")
}

// updateDetail shows the current view and, depending on the mode, its SwiftUI tree.
func (b *browser) updateDetail() {
	b.detailView.SetText(renderDetailText(b.current, b.classes) + b.renderSwiftUI())
	b.updateDetailFooter()
	if b.snapshotView == nil {
		return
	}
	if b.current.Snapshot != "" {
		b.snapshotView.SetImage(loadSnapshotImage(b.current.Snapshot))
		b.snapshotView.SetTitle(" Snapshot (o: open) ")
	} else {
		b.snapshotView.SetImage(nil)
		b.snapshotView.SetTitle(" Snapshot ")
	}
}

func (b *browser) renderSwiftUI() string {
	if b.swiftMode == swiftUIOff {
		return ""
	}
	label := "full"
	if b.swiftMode == swiftUICompact {
		label = "compact"
	}
	nodes, err := ParseSwiftUIJSON(b.swiftJSON, b.swiftMode == swiftUICompact)
	if err != nil || len(nodes) == 0 {
		return ""
	}
	text, err := yaml.Marshal(SwiftUIOutput{Tree: nodes})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("\n[cyan]SwiftUI Tree (%s):[white]\n", label) + highlightYAML(string(text))
}

func (b *browser) updateDetailFooter() {
	parts := []string{" Esc back", " j/k scroll"}
	if b.current.IsHostingView {
		switch b.swiftMode {
		case swiftUIOff:
			parts = append(parts, " s swiftui")
		case swiftUICompact:
			parts = append(parts, " s swiftui:compact")
		case swiftUIFull:
			parts = append(parts, " s swiftui:full")
		}
	}
	if b.current.Snapshot != "" {
		parts = append(parts, " o open snapshot")
	}
	parts = append(parts, " q quit")
	b.detailFooter.SetText(strings.Join(parts, " "))
}

func (b *browser) handleDetailKey(event *tcell.EventKey) *tcell.EventKey {
	switch event.Key() {
	case tcell.KeyEscape:
		b.pages.SwitchToPage("tree")
		return nil
	case tcell.KeyRune:
		switch event.Rune() {
		case 'q':
			b.app.Stop()
			return nil
		case 's':
			b.cycleSwiftUI()
			return nil
		case 'o':
			if b.current.Snapshot != "" {
				if err := b.open(b.current.Snapshot); err != nil {
					slog.Debug("Failed to open snapshot", "path", b.current.Snapshot, "err", err)
				}
			}
			return nil
		}
	default:
	}
	return event
}

// cycleSwiftUI goes from no SwiftUI tree to a compact one, a full one, and back.
func (b *browser) cycleSwiftUI() {
	if !b.current.IsHostingView || b.swiftFetching {
		return
	}
	if b.swiftJSON == nil {
		b.fetchSwiftUI()
		return
	}
	switch b.swiftMode {
	case swiftUIOff:
		b.swiftMode = swiftUICompact
	case swiftUICompact:
		b.swiftMode = swiftUIFull
	case swiftUIFull:
		b.swiftMode = swiftUIOff
	}
	b.updateDetail()
}

func (b *browser) fetchSwiftUI() {
	b.swiftFetching = true
	address := b.current.Address
	stop := b.spin(func(frame rune) {
		if b.current.Address == address {
			b.detailFooter.SetText(fmt.Sprintf(" %c Fetching SwiftUI tree...", frame))
		}
	})
	go func() {
		data, err := b.inspector.fetchSwiftUI(address)
		stop()
		b.app.QueueUpdateDraw(func() {
			b.swiftFetching = false
			if b.current.Address != address {
				return // The user has gone on to another view.
			}
			if err != nil {
				b.detailFooter.SetText(fmt.Sprintf(" Error: %v", err))
				time.AfterFunc(3*time.Second, func() {
					b.app.QueueUpdateDraw(b.updateDetailFooter)
				})
				return
			}
			b.swiftJSON = data
			b.swiftMode = swiftUICompact
			b.updateDetail()
		})
	}()
}
