package main

import (
	"io"
	"strings"
	"testing"
)

func TestPreviewRejectsUnusableExpr(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"empty", []string{"--expr", ""}, "--expr is blank"},
		{"only spaces", []string{"--expr", " \n"}, "--expr is blank"},
		{"with a selector", []string{"--expr", "HogeView()", "--preview", "1"}, "[expr preview]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() {
				rootCmd.SetArgs(nil)
				for _, name := range []string{"expr", "preview"} {
					f := previewCmd.Flags().Lookup(name)
					_ = f.Value.Set(f.DefValue)
					f.Changed = false
				}
			})
			rootCmd.SetErr(io.Discard)
			rootCmd.SetOut(io.Discard)
			rootCmd.SetArgs(append([]string{"preview", "HogeView.swift"}, tt.args...))
			if err := rootCmd.Execute(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one that contains %q", err, tt.want)
			}
		})
	}
}
