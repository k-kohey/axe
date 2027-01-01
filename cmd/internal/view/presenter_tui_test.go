package view

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildTreeNodeLabel(t *testing.T) {
	tests := []struct {
		name     string
		node     rawViewNode
		classmap map[string]string
		want     string
	}{
		{
			name: "class with frame",
			node: rawViewNode{
				Class: "UIWindow",
				Frame: []float64{0, 0, 440, 956},
			},
			classmap: nil,
			want:     "UIWindow [gray]440x956[-]",
		},
		{
			name: "class without frame",
			node: rawViewNode{
				Class: "UIView",
			},
			classmap: nil,
			want:     "UIView",
		},
		{
			name: "hosting view with frame",
			node: rawViewNode{
				Class: "_UIHostingView",
				Frame: []float64{0, 0, 440, 956},
			},
			classmap: nil,
			want:     "_UIHostingView ★ [gray]440x956[-]",
		},
		{
			name: "hosting view via classmap",
			node: rawViewNode{
				Class: "SomeClass",
				Frame: []float64{0, 0, 320, 480},
			},
			classmap: map[string]string{
				"SomeClass": "UIView/_UIHostingView",
			},
			want: "SomeClass ★ [gray]320x480[-]",
		},
		{
			name: "incomplete frame",
			node: rawViewNode{
				Class: "UILabel",
				Frame: []float64{10, 20},
			},
			classmap: nil,
			want:     "UILabel",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildTreeNodeLabel(tt.node, tt.classmap, nil)
			if got != tt.want {
				t.Errorf("buildTreeNodeLabel() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderDetailText(t *testing.T) {
	yes, no, two := true, false, 2
	constraint := Constraint{FirstItem: "0x1", FirstAttribute: "width", Relation: "==", SecondItem: "0x2", SecondAttribute: "width", Multiplier: 1, Priority: 1000}
	detail := UIKitView{
		Class:              "MyView",
		Address:            "0x1",
		Inheritance:        "MyView/UIView",
		Frame:              &Rect{X: 1, Y: 2, Width: 3, Height: 4},
		Bounds:             &Rect{X: 5, Y: 6, Width: 7, Height: 8},
		Position:           &Point{X: 9, Y: 10},
		Hidden:             &no,
		LayoutMargins:      &Insets{Top: 11, Left: 12, Bottom: 13, Right: 14},
		HasAmbiguousLayout: &yes,
		Layer:              &LayerInfo{Class: "CALayer", Address: "0x3"},
		IsHostingView:      true,
		Snapshot:           "/tmp/a.png",
		SubviewCount:       &two,
		Constraints:        []Constraint{constraint, constraint},
	}
	expectText(t, renderDetailText(detail, map[string]string{"0x1": "MyView", "0x2": "UIWindow"}), `[yellow]Class:[-]        MyView
[yellow]Address:[-]      0x1
[yellow]Inheritance:[-]  MyView/UIView
[yellow]Frame:[-]        (1, 2) 3x4
[yellow]Bounds:[-]       (5, 6) 7x8
[yellow]Position:[-]     (9, 10)
[yellow]Hidden:[-]       false
[yellow]LayoutMargins:[-] top=11 left=12 bottom=13 right=14
[yellow]AmbiguousLayout:[-] true
[yellow]Layer:[-]        CALayer (0x3)
[yellow]HostingView:[-]  true
[yellow]Snapshot:[-]     /tmp/a.png
[yellow]Subviews:[-]     2
[yellow]Constraints:[-]  2
  [cyan]MyView[-].width == [green]UIWindow[-].width
  [cyan]MyView[-].width == [green]UIWindow[-].width
`)

	expectText(t, renderDetailText(UIKitView{Class: "UIView", Address: "0x1"}, nil), `[yellow]Class:[-]        UIView
[yellow]Address:[-]      0x1
`)
}

func TestFormatConstraint(t *testing.T) {
	addrMap := map[string]string{
		"0x104b1dd50": "UIView",
		"0x104b2acc0": "UILayoutContainerView",
		"0x104b47830": "UINavigationBar",
	}

	tests := []struct {
		name string
		c    Constraint
		want string
	}{
		{
			name: "constant constraint (secondItem=0x0, notAnAttribute)",
			c: Constraint{
				FirstItem:       "0x104b1dd50",
				FirstAttribute:  "leftMargin",
				Relation:        "==",
				SecondItem:      "0x0",
				SecondAttribute: "notAnAttribute",
				Multiplier:      1.0,
				Constant:        0.0,
				Priority:        1000,
			},
			want: "  [cyan]UIView[-].leftMargin == 0",
		},
		{
			name: "normal constraint with multiplier=1, constant=0, priority=1000 (all omitted)",
			c: Constraint{
				FirstItem:       "0x104b2acc0",
				FirstAttribute:  "width",
				Relation:        "==",
				SecondItem:      "0x104b1dd50",
				SecondAttribute: "leadingMargin",
				Multiplier:      1.0,
				Constant:        0.0,
				Priority:        1000,
			},
			want: "  [cyan]UILayoutContainerView[-].width == [green]UIView[-].leadingMargin",
		},
		{
			name: "constant constraint with non-required priority",
			c: Constraint{
				FirstItem:       "0x104b47830",
				FirstAttribute:  "width",
				Relation:        "==",
				SecondItem:      "0x0",
				SecondAttribute: "notAnAttribute",
				Multiplier:      1.0,
				Constant:        0.0,
				Priority:        250,
			},
			want: "  [cyan]UINavigationBar[-].width == 0  (priority: 250)",
		},
		{
			name: "non-trivial multiplier and constant",
			c: Constraint{
				FirstItem:       "0x104b1dd50",
				FirstAttribute:  "width",
				Relation:        "==",
				SecondItem:      "0x104b2acc0",
				SecondAttribute: "width",
				Multiplier:      2.0,
				Constant:        10.0,
				Priority:        750,
			},
			want: "  [cyan]UIView[-].width == [green]UILayoutContainerView[-].width * 2 + 10  (priority: 750)",
		},
		{
			name: "negative constant",
			c: Constraint{
				FirstItem:       "0x104b1dd50",
				FirstAttribute:  "trailing",
				Relation:        "==",
				SecondItem:      "0x104b2acc0",
				SecondAttribute: "trailing",
				Multiplier:      1.0,
				Constant:        -8.0,
				Priority:        1000,
			},
			want: "  [cyan]UIView[-].trailing == [green]UILayoutContainerView[-].trailing - 8",
		},
		{
			name: "unknown address shortened",
			c: Constraint{
				FirstItem:       "0x104b1dd50",
				FirstAttribute:  "top",
				Relation:        "==",
				SecondItem:      "0x999999999",
				SecondAttribute: "bottom",
				Multiplier:      1.0,
				Constant:        0.0,
				Priority:        1000,
			},
			want: "  [cyan]UIView[-].top == [green]0x…99999[-].bottom",
		},
		{
			name: "fractions, and items without a class",
			c: Constraint{
				FirstItem:       "0x1",
				FirstAttribute:  "top",
				Relation:        ">=",
				SecondItem:      "UIView:42",
				SecondAttribute: "top",
				Multiplier:      0.5,
				Constant:        1.5,
				Priority:        1000,
			},
			want: "  [cyan]0x1[-].top >= [green]UIView:42[-].top * 0.5 + 1.5",
		},
		{
			name: "secondItem=? treated as constant constraint",
			c: Constraint{
				FirstItem:       "0x104b1dd50",
				FirstAttribute:  "height",
				Relation:        "==",
				SecondItem:      "?",
				SecondAttribute: "notAnAttribute",
				Multiplier:      1.0,
				Constant:        44.0,
				Priority:        1000,
			},
			want: "  [cyan]UIView[-].height == 44",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatConstraint(tt.c, addrMap)
			if got != tt.want {
				t.Errorf("formatConstraint() =\n%q\nwant:\n%q", got, tt.want)
			}
		})
	}
}

func TestLoadSnapshotImage_ValidPNG(t *testing.T) {
	// Create a temporary PNG file
	dir := t.TempDir()
	path := filepath.Join(dir, "test.png")

	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	got := loadSnapshotImage(path)
	if got == nil {
		t.Fatal("loadSnapshotImage returned nil for valid PNG")
	}
	bounds := got.Bounds()
	if bounds.Dx() != 2 || bounds.Dy() != 2 {
		t.Errorf("expected 2x2, got %dx%d", bounds.Dx(), bounds.Dy())
	}
}

func TestLoadSnapshotImage_InvalidPath(t *testing.T) {
	got := loadSnapshotImage("/nonexistent/path/to/image.png")
	if got != nil {
		t.Error("loadSnapshotImage should return nil for invalid path")
	}
}

func TestLoadSnapshotImage_NotPNG(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notimage.txt")
	if err := os.WriteFile(path, []byte("not a png"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := loadSnapshotImage(path)
	if got != nil {
		t.Error("loadSnapshotImage should return nil for non-PNG file")
	}
}

func TestHighlightYAML(t *testing.T) {
	expectText(t, highlightYAML("tree:\n  - name: a: b\n    size:\n"), "[yellow]tree[-]:\n  - [yellow]name[-]: a: b\n    [yellow]size[-]:\n\n")
}
