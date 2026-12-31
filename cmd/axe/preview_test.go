package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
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

// setUpProject changes to a directory with the given .axerc lines and a working
// idb_companion lookup, and restores the flags for files afterwards.
func setUpProject(t *testing.T, axerc ...string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, ".axerc", "PROJECT=Hoge.xcodeproj\nSCHEME=Hoge\n"+strings.Join(axerc, "\n"), 0o600)
	writeFile(t, "idb_companion", "#!/bin/sh\n", 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	reset := func() { previewNetworkRules, previewStoredValues = "", "" }
	reset()
	t.Cleanup(reset)
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// A broken file has to stop every command before it builds or boots anything.
func TestPreviewCommandsRejectBrokenFiles(t *testing.T) {
	commands := map[string][]string{
		"oneshot": {"preview", "HogeView.swift"},
		"watch":   {"preview", "watch", "HogeView.swift"},
		"serve":   {"preview", "serve"},
		"report":  {"preview", "report", "HogeView.swift", "--output", "out"},
	}
	files := []struct{ flag, variable, content, wantErr string }{
		{"--network-rules", "NETWORK_RULES", `{"rules": [{"url": "*"}]}`, "broken.json: rules[0]"},
		{"--stored-values", "STORED_VALUES", `{"keychain": [{"value": "a"}]}`, "broken.json: keychain[0]"},
	}
	for name, args := range commands {
		for _, file := range files {
			t.Run(name+" "+file.flag, func(t *testing.T) {
				setUpProject(t)
				writeFile(t, "broken.json", file.content, 0o600)
				assertRejects(t, append(slices.Clone(args), file.flag, "broken.json"), file.wantErr)
			})
			t.Run(name+" "+file.variable, func(t *testing.T) {
				setUpProject(t, file.variable+"=broken.json")
				writeFile(t, "broken.json", file.content, 0o600)
				assertRejects(t, args, file.wantErr)
			})
		}
	}
}

func assertRejects(t *testing.T, args []string, wantErr string) {
	t.Helper()
	rootCmd.SetArgs(args)
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Errorf("error = %v, want %q", err, wantErr)
	}
}

func TestLoadPreviewData(t *testing.T) {
	const (
		rules  = `{"rules": [{"url": "*", "fail": "timedOut"}]}`
		values = `{"defaults": [{"key": "a", "value": 1}]}`
	)
	assertLoads := func(t *testing.T) {
		t.Helper()
		if data, err := loadPreviewData(); data.networkRules == nil || data.storedValues == nil || err != nil {
			t.Errorf("got %+v, %v, want rules and values", data, err)
		}
	}

	t.Run("not configured", func(t *testing.T) {
		setUpProject(t)
		if data, err := loadPreviewData(); data != (previewData{}) || err != nil {
			t.Errorf("got %+v, %v, want nothing", data, err)
		}
	})
	t.Run("from .axerc, relative to the current directory", func(t *testing.T) {
		setUpProject(t, "NETWORK_RULES=config/rules.json", "STORED_VALUES=config/values.json")
		writeFile(t, "config/rules.json", rules, 0o600)
		writeFile(t, "config/values.json", values, 0o600)
		assertLoads(t)
	})
	t.Run("the flags win over .axerc", func(t *testing.T) {
		setUpProject(t, "NETWORK_RULES=missing.json", "STORED_VALUES=missing.json")
		writeFile(t, "rules.json", rules, 0o600)
		writeFile(t, "values.json", values, 0o600)
		previewNetworkRules, previewStoredValues = "rules.json", "values.json"
		assertLoads(t)
	})
}
