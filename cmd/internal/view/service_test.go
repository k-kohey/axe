package view

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeLLDB stands for LLDB with the scripts of axe and the app that they inspect.
type fakeLLDB struct {
	hierarchy map[string]any // what fetch_hierarchy writes, nothing if nil
	frontmost string         // what fetch_frontmost_view writes, nothing if ""
	swiftUI   string         // what fetch_swiftui_tree writes, nothing if ""

	output string
	err    error
	// onRun is called before each run.
	onRun func()

	// The arguments of the last run.
	pid      int
	commands []string
}

func (l *fakeLLDB) run(t *testing.T, pid int, lines []string) (string, error) {
	t.Helper()
	if l.onRun != nil {
		l.onRun()
	}
	l.pid = pid
	l.commands = nil
	scripts := map[string]bool{}
	for _, line := range lines {
		if script, ok := strings.CutPrefix(line, "command script import "); ok {
			if _, err := os.Stat(script); err != nil {
				t.Errorf("script: %v", err)
			}
			scripts[strings.TrimSuffix(filepath.Base(script), ".py")] = true
			continue
		}
		name, args, _ := strings.Cut(line, " ")
		if !scripts[name] {
			t.Errorf("%s is used before its script is imported", name)
		}
		l.commands = append(l.commands, name)
		if l.err != nil {
			continue
		}
		switch name {
		case "fetch_hierarchy":
			if l.hierarchy != nil {
				writeFile(t, args, mustMarshalBplistMap(t, l.hierarchy))
			}
		case "fetch_frontmost_view":
			if l.frontmost != "" {
				writeFile(t, args, []byte(l.frontmost))
			}
		case "fetch_swiftui_tree":
			address, path, _ := strings.Cut(args, " ")
			if l.swiftUI != "" {
				writeFile(t, path, []byte(strings.ReplaceAll(l.swiftUI, "ADDRESS", address)))
			}
		}
	}
	return l.output, l.err
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Error(err)
	}
}

// inspect returns an inspector of the app that lldb stands for. Its temporary files are in a
// directory of the test.
func inspect(t *testing.T, lldb *fakeLLDB) *inspector {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	return &inspector{
		app:         "App",
		device:      "UDID",
		findProcess: func(name, device string) (int, error) { return 42, nil },
		runLLDB: func(pid int, lines []string) (string, error) {
			running.Add(1)
			defer running.Done()
			return lldb.run(t, pid, lines)
		},
		demangle: func([]string) map[string]string { return map[string]string{"_TtMangled": "App.Root"} },
	}
}

// screen is a window with a SwiftUI view and a picture of it.
func screen(t *testing.T) map[string]any {
	t.Helper()
	return makeBplistMap([]map[string]any{{
		"class": "UIWindow", "address": "0x1", "frame": []any{0.0, 0.0, 402.0, 874.0},
		"subviews": []any{
			map[string]any{
				"class": "_TtMangled", "address": "0x2", "imageData": pngData(t),
				"subviews": []any{map[string]any{"class": "UILabel", "address": "0x3"}},
			},
			map[string]any{"class": "UIButton", "address": "0x4", "imageData": []byte("no PNG")},
		},
	}}, map[string]string{"_TtMangled": "_TtMangled/_UIHostingView/UIView"})
}

func pngData(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// outline writes each view as class@address(subviews).
func outline(views []UIKitView) string {
	var parts []string
	for _, v := range views {
		part := v.Class + "@" + v.Address
		if len(v.Subviews) > 0 {
			part += "(" + outline(v.Subviews) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

func TestTree(t *testing.T) {
	const everything = "UIWindow@0x1(App.Root@0x2(UILabel@0x3) UIButton@0x4)"
	for _, tt := range []struct {
		name         string
		depth        int
		frontmost    bool
		frontmostIs  string
		want         string
		wantCommands []string
	}{
		{"everything", 0, false, "", everything, []string{"fetch_hierarchy"}},
		{"one level below the window", 1, false, "", "UIWindow@0x1(App.Root@0x2 UIButton@0x4)", []string{"fetch_hierarchy"}},
		{"frontmost", 0, true, "0x2\n", "App.Root@0x2(UILabel@0x3)", []string{"fetch_hierarchy", "fetch_frontmost_view"}},
		{"frontmost is not in the tree", 0, true, "0x99", everything, []string{"fetch_hierarchy", "fetch_frontmost_view"}},
		{"frontmost is unknown", 0, true, "", everything, []string{"fetch_hierarchy", "fetch_frontmost_view"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lldb := &fakeLLDB{hierarchy: screen(t), frontmost: tt.frontmostIs}
			tree, err := inspect(t, lldb).tree(tt.depth, tt.frontmost)
			if err != nil {
				t.Fatal(err)
			}
			if got := outline(tree.Views); got != tt.want {
				t.Errorf("tree = %s, want %s", got, tt.want)
			}
			if lldb.pid != 42 || !reflect.DeepEqual(lldb.commands, tt.wantCommands) {
				t.Errorf("LLDB got pid %d and %v, want %v", lldb.pid, lldb.commands, tt.wantCommands)
			}
			expectTempFiles(t)
		})
	}
}

func TestDetail(t *testing.T) {
	t.Run("view", func(t *testing.T) {
		lldb := &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}
		detail, err := inspect(t, lldb).detail("0x4", "compact")
		if err != nil {
			t.Fatal(err)
		}
		// UIButton has no SwiftUI tree, and its picture is broken.
		if got := detail.UIKit; got.Class != "UIButton" || got.Snapshot != "" || detail.SwiftUI != nil {
			t.Errorf("detail = %+v", detail)
		}
		if want := []string{"fetch_hierarchy"}; !reflect.DeepEqual(lldb.commands, want) {
			t.Errorf("LLDB got %v last, want %v", lldb.commands, want)
		}
		expectTempFiles(t)
	})
	t.Run("picture", func(t *testing.T) {
		detail, err := inspect(t, &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}).detail("0x2", "none")
		if err != nil {
			t.Fatal(err)
		}
		if detail.UIKit.Class != "App.Root" || detail.SwiftUI != nil {
			t.Errorf("detail = %+v", detail)
		}
		// The user opens the file after axe has ended.
		if got, err := os.ReadFile(detail.UIKit.Snapshot); err != nil || !bytes.Equal(got, pngData(t)) {
			t.Errorf("snapshot = %q, %v", got, err)
		}
		expectTempFiles(t, detail.UIKit.Snapshot)
	})
	t.Run("unknown address", func(t *testing.T) {
		if detail, err := inspect(t, &fakeLLDB{hierarchy: screen(t)}).detail("0x99", "none"); err == nil {
			t.Errorf("detail = %+v", detail)
		}
	})
	for mode, want := range map[string]string{
		"compact": "VStack(Text)",
		"full":    "VStack(Modifier(Text))",
	} {
		t.Run("SwiftUI "+mode, func(t *testing.T) {
			lldb := &fakeLLDB{hierarchy: screen(t), swiftUI: swiftUITree}
			detail, err := inspect(t, lldb).detail("0x2", mode)
			if err != nil || detail.SwiftUI == nil {
				t.Fatalf("detail = %+v, %v", detail, err)
			}
			if got := swiftUIOutline(detail.SwiftUI.Tree); got != want || detail.SwiftUI.Tree[0].Value != "0x2" {
				t.Errorf("tree = %s of %s, want %s of 0x2", got, detail.SwiftUI.Tree[0].Value, want)
			}
		})
	}
	// The detail is useful without the SwiftUI tree, which not every view has.
	for name, tree := range map[string]string{
		"missing": "", "empty": "[]", "error": `{"error":"no data"}`, "broken": "[",
	} {
		t.Run("SwiftUI "+name, func(t *testing.T) {
			detail, err := inspect(t, &fakeLLDB{hierarchy: screen(t), swiftUI: tree}).detail("0x2", "full")
			if err != nil || detail.UIKit.Address != "0x2" || detail.SwiftUI != nil {
				t.Errorf("detail = %+v, %v", detail, err)
			}
		})
	}
}

const swiftUITree = `[{"type":"SwiftUI.VStack","value":"ADDRESS","size":"(1, 1)","children":[
	{"type":"App.Modifier","children":[{"type":"SwiftUI.Text","size":"(1, 1)"}]}]}]`

func swiftUIOutline(nodes []SwiftUINode) string {
	var parts []string
	for _, n := range nodes {
		part := n.Name
		if len(n.Children) > 0 {
			part += "(" + swiftUIOutline(n.Children) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

func TestFailuresOfInspection(t *testing.T) {
	broken := errors.New("broken")
	for _, tt := range []struct {
		name  string
		lldb  fakeLLDB
		setUp func(*inspector)
		want  error // nil if any error will do
	}{
		{"app does not run", fakeLLDB{}, func(i *inspector) {
			i.findProcess = func(string, string) (int, error) { return 0, broken }
		}, broken},
		{"LLDB fails", fakeLLDB{err: broken}, nil, broken},
		{"LLDB writes nothing", fakeLLDB{}, nil, os.ErrNotExist},
	} {
		for name, call := range map[string]func(*inspector) error{
			"tree":      func(i *inspector) error { _, err := i.tree(0, false); return err },
			"frontmost": func(i *inspector) error { _, err := i.tree(0, true); return err },
			"detail":    func(i *inspector) error { _, err := i.detail("0x1", "none"); return err },
			"SwiftUI":   func(i *inspector) error { _, err := i.fetchSwiftUI("0x1"); return err },
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				i := inspect(t, &tt.lldb)
				if tt.setUp != nil {
					tt.setUp(i)
				}
				if err := call(i); !errors.Is(err, tt.want) {
					t.Errorf("error = %v, want %v", err, tt.want)
				}
				expectTempFiles(t)
			})
		}
	}
}

func TestFailuresOfLLDBSayWhy(t *testing.T) {
	failed := errors.New("exit status 1")
	for _, tt := range []struct{ name, output, want string }{
		{"attach", "(lldb) process attach --pid 42\nerror: attach failed: not allowed\n", "attach failed: not allowed"},
		{"SwiftUI without its variable", "error: SWIFTUI_VIEW_DEBUG_NOT_SET: The target process\n", "export SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG=287"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := inspect(t, &fakeLLDB{output: tt.output, err: failed}).fetchSwiftUI("0x1")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %s", err, tt.want)
			}
		})
	}
}

// The address becomes part of LLDB commands and of file names.
func TestFetchSwiftUIRejectsWrongAddresses(t *testing.T) {
	lldb := &fakeLLDB{swiftUI: "[]"}
	i := inspect(t, lldb)
	if _, err := i.fetchSwiftUI("0xAbC123"); err != nil {
		t.Error(err)
	}
	lldb.commands = nil
	for _, address := range []string{"", "0x", "7f8b4c000", "0xZZZZ", "0x1234; quit", "0x1 /tmp/other", "0x12/../../etc"} {
		if _, err := i.fetchSwiftUI(address); err == nil || lldb.commands != nil {
			t.Errorf("%q: error = %v, LLDB got %v", address, err, lldb.commands)
		}
	}
}

func TestSnapshotNeedsAnAddress(t *testing.T) {
	i := inspect(t, &fakeLLDB{})
	detail := i.detailOf(rawViewNode{Class: "UIView", Address: "0x1/../../evil", ImageData: pngData(t)}, nil, nil)
	if detail.Class != "UIView" || detail.Snapshot != "" {
		t.Errorf("detail = %+v", detail)
	}
	expectTempFiles(t)
}

// expectTempFiles checks that nothing else is left in the temporary directory.
func expectTempFiles(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	err := filepath.WalkDir(os.TempDir(), func(path string, entry os.DirEntry, err error) error {
		if err == nil && (!entry.IsDir() || path != os.TempDir() && len(want) == 0) {
			got = append(got, path)
		}
		return err
	})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("temporary files = %v, %v, want %v", got, err, want)
	}
}

func TestFetchSwiftUIReportsTheErrorOfTheScript(t *testing.T) {
	_, err := inspect(t, &fakeLLDB{swiftUI: `{"error":"no data"}`}).fetchSwiftUI("0x1")
	if err == nil || !strings.Contains(err.Error(), "no data") {
		t.Errorf("error = %v", err)
	}
}
