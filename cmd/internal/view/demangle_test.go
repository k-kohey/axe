package view

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestDemangleNames(t *testing.T) {
	if _, err := exec.LookPath("swift"); err != nil {
		t.Skip("swift not found in PATH")
	}
	names := []string{"UIView", "_TtGC7SwiftUI14_UIHostingViewGSaSi__", "CALayer", "_TtC3App4Root"}
	want := map[string]string{
		"_TtGC7SwiftUI14_UIHostingViewGSaSi__": "SwiftUI._UIHostingView<[Swift.Int]>",
		"_TtC3App4Root":                        "App.Root",
	}
	if got := demangleNames(names); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The mangled names are still better than no view hierarchy.
func TestDemangleNamesWithoutAWorkingSwift(t *testing.T) {
	nonsense := filepath.Join(t.TempDir(), "nonsense")
	//nolint:gosec // it has to be executable
	if err := os.WriteFile(nonsense, []byte("#!/bin/sh\necho nonsense; exit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, swift string // the program that runs as swift
		want        map[string]string
	}{
		{"swift is missing", "/does/not/exist", nil},
		{"swift fails", nonsense, nil},
		{"swift prints nothing", "/usr/bin/true", nil},
		{"swift prints one line for two names", "/bin/echo", map[string]string{"_TtA": "demangle"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// macOS checks each new script when it first runs, so most of these are no scripts.
			bin := t.TempDir()
			if err := os.Symlink(tt.swift, filepath.Join(bin, "swift")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			if got := demangleNames([]string{"_TtA", "_TtB"}); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCollectClassNames(t *testing.T) {
	got := collectClassNames(&rawBplistData{
		Views: []rawViewNode{{
			Class: "Window",
			Layer: map[string]string{"class": "WindowLayer", "address": "0x600"},
			Subviews: []rawViewNode{
				{Class: "Child", Layer: map[string]string{"class": "Layer"}},
				{Class: "Child", Layer: map[string]string{}},
				{},
			},
		}},
		Classmap: map[string]string{"Key": "Parent/Grandparent", "Other": ""},
	})
	slices.Sort(got)
	want := []string{"Child", "Grandparent", "Key", "Layer", "Other", "Parent", "Window", "WindowLayer"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
