package view

import (
	"bytes"
	"io"
	"testing"
)

func TestTreeYAML(t *testing.T) {
	lldb := &fakeLLDB{hierarchy: makeBplistMap([]map[string]any{{
		"class": "UIWindow", "address": "0x1", "frame": []any{0.0, 1.5, 402.0, 874.0}, "hidden": true,
		"subviews": []any{
			map[string]any{"class": "_UIHostingView<Root>", "address": "0x2", "frame": []any{1.0}},
		},
	}}, nil)}
	tree, err := inspect(t, lldb).tree(0, false)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := PresentTreeYAML(&out, tree); err != nil {
		t.Fatal(err)
	}
	expectText(t, out.String(), `views:
    - class: UIWindow
      address: "0x1"
      frame:
        x: 0
        "y": 1.5
        width: 402
        height: 874
      subviews:
        - class: _UIHostingView<Root>
          address: "0x2"
          isHostingView: true
`)
}

func TestDetailYAML(t *testing.T) {
	lldb := &fakeLLDB{
		hierarchy: makeBplistMap([]map[string]any{{
			"class": "_TtMangled", "address": "0x2",
			"frame": []any{1.0, 2.0, 3.0, 4.0}, "bounds": []any{5.0, 6.0, 7.0, 8.0}, "position": []any{9.0, 10.0},
			"hidden": false, "hasAmbiguousLayout": true, "layoutMargins": []any{11.0, 12.0, 13.0, 14.0},
			"layer": map[string]any{"class": "_TtMangled", "address": "0x3"},
			"constraints": []any{
				map[string]any{
					"class": "NSContentSizeLayoutConstraint", "address": "0x4",
					"firstItem": "0x2", "firstAttribute": 7, "relation": 1, "secondItem": "0x5", "secondAttribute": 8,
					"multiplier": 2.0, "constant": -15.5, "priority": 250.0,
				},
				map[string]any{}, // everything that UIKit has not reported
			},
			"subviews": []any{map[string]any{}, map[string]any{}},
		}}, map[string]string{"_TtMangled": "_TtMangled/_UIHostingView/UIView"}),
		swiftUI: `[{"type":"App.Root","size":"(16, 17)","position":"(18, 19)","transform":"scale","value":"hi","children":[{"type":"Text"}]}]`,
	}
	detail, err := inspect(t, lldb).detail("0x2", "full")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := PresentDetailYAML(&out, detail); err != nil {
		t.Fatal(err)
	}
	expectText(t, out.String(), `uikit:
    class: App.Root
    address: "0x2"
    inheritance: App.Root/_UIHostingView/UIView
    frame:
        x: 1
        "y": 2
        width: 3
        height: 4
    bounds:
        x: 5
        "y": 6
        width: 7
        height: 8
    position:
        x: 9
        "y": 10
    hidden: false
    layoutMargins:
        top: 11
        left: 12
        bottom: 13
        right: 14
    hasAmbiguousLayout: true
    layer:
        class: App.Root
        address: "0x3"
    constraints:
        - class: NSContentSizeLayoutConstraint
          address: "0x4"
          firstItem: "0x2"
          firstAttribute: width
          relation: '>='
          secondItem: "0x5"
          secondAttribute: height
          multiplier: 2
          constant: -15.5
          priority: 250
        - class: NSLayoutConstraint
          address: '?'
          firstItem: '?'
          firstAttribute: notAnAttribute
          relation: ==
          secondItem: '?'
          secondAttribute: notAnAttribute
          multiplier: 0
          constant: 0
          priority: 0
    subviewCount: 2
    isHostingView: true
swiftui:
    tree:
        - name: Root
          type: App.Root
          position:
            x: 18
            "y": 19
          size:
            width: 16
            height: 17
          value: hi
          transform: scale
          children:
            - name: Text
`)
}

// What UIKit does not report is left out, except for the number of subviews.
func TestDetailYAMLOfAnEmptyView(t *testing.T) {
	lldb := &fakeLLDB{hierarchy: makeBplistMap([]map[string]any{{
		"class": "UIView", "address": "0x1", "layer": map[string]any{},
		"frame": []any{1.0, 2.0, 3.0}, "bounds": []any{}, "position": []any{1.0}, "layoutMargins": []any{1.0, 2.0, 3.0},
	}}, map[string]string{"UIView": ""})}
	detail, err := inspect(t, lldb).detail("0x1", "full")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := PresentDetailYAML(&out, detail); err != nil {
		t.Fatal(err)
	}
	expectText(t, out.String(), `uikit:
    class: UIView
    address: "0x1"
    layer:
        class: CALayer
        address: '?'
    subviewCount: 0
`)
}

func TestYAMLReportsFailedWrites(t *testing.T) {
	_, closed := io.Pipe()
	_ = closed.Close()
	if err := PresentTreeYAML(closed, TreeOutput{}); err == nil {
		t.Error("no error for the tree")
	}
	if err := PresentDetailYAML(closed, DetailOutput{}); err == nil {
		t.Error("no error for the detail")
	}
}

func expectText(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
