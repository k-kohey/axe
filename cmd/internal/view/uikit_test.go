package view

import (
	"testing"

	"howett.net/plist"
)

// mustMarshalBplistMap encodes a hierarchy like the view debugger of UIKit does.
func mustMarshalBplistMap(t *testing.T, data map[string]any) []byte {
	t.Helper()
	b, err := plist.Marshal(data, plist.BinaryFormat)
	if err != nil {
		t.Fatalf("plist.Marshal failed: %v", err)
	}
	return b
}

func makeBplistMap(views []map[string]any, classmap map[string]string) map[string]any {
	cm := make(map[string]any, len(classmap))
	for k, v := range classmap {
		cm[k] = v
	}
	vs := make([]any, len(views))
	for i, v := range views {
		vs[i] = v
	}
	return map[string]any{
		"views":    vs,
		"classmap": cm,
	}
}

func TestParseBplistInvalid(t *testing.T) {
	if _, err := parseBplist([]byte("not a plist")); err == nil {
		t.Fatal("expected error for invalid plist data")
	}
}

func TestIsHostingView(t *testing.T) {
	tests := []struct {
		name     string
		class    string
		classmap map[string]string
		want     bool
	}{
		{"by its name", "_UIHostingView<ContentView>", nil, true},
		{"by a class it inherits from", "MyView", map[string]string{"MyView": "MyView/_UIHostingView/UIView"}, true},
		{"other class", "UIView", map[string]string{"UIView": "UIView/UIResponder"}, false},
		{"unknown class", "UIView", map[string]string{"Other": "_UIHostingView"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isHostingView(rawViewNode{Class: tt.class}, tt.classmap); got != tt.want {
				t.Errorf("isHostingView() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFindNodeByAddress(t *testing.T) {
	views := []rawViewNode{
		{Address: "0x100", Subviews: []rawViewNode{{Address: "0x200", Subviews: []rawViewNode{{Address: "0x300"}}}}},
		{Address: "0x400"},
	}
	for _, address := range []string{"0x100", "0x200", "0x300", "0x400"} {
		if got := findNodeByAddress(views, address); got == nil || got.Address != address {
			t.Errorf("%s: got %+v", address, got)
		}
	}
	if got := findNodeByAddress(views, "0x999"); got != nil {
		t.Errorf("0x999: got %+v", got)
	}
}

func TestLookupAttribute(t *testing.T) {
	tests := []struct {
		input int
		want  string
	}{
		{0, "notAnAttribute"},
		{1, "left"},
		{7, "width"},
		{8, "height"},
		{9, "centerX"},
		{39, "centerYWithinMargins"},
		{99, "99"},
		{-5, "-5"},
	}
	for _, tt := range tests {
		got := lookupAttribute(tt.input)
		if got != tt.want {
			t.Errorf("lookupAttribute(%d) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestLookupRelation(t *testing.T) {
	for input, want := range map[int]string{-1: "<=", 0: "==", 1: ">=", 99: "=="} {
		if got := lookupRelation(input); got != want {
			t.Errorf("lookupRelation(%d) = %q, want %q", input, got, want)
		}
	}
}
