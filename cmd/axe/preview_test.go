package main

import (
	"io"
	"os"
	"path/filepath"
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
// idb_companion lookup, and restores the network rules flag afterwards.
func setUpProject(t *testing.T, axerc ...string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, ".axerc", "PROJECT=Hoge.xcodeproj\nSCHEME=Hoge\n"+strings.Join(axerc, "\n"), 0o600)
	writeFile(t, "idb_companion", "#!/bin/sh\n", 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	previewNetworkRules = ""
	t.Cleanup(func() { previewNetworkRules = "" })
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

// A broken rules file has to stop every command before it builds or boots anything.
func TestPreviewCommandsRejectBrokenNetworkRules(t *testing.T) {
	commands := map[string][]string{
		"oneshot": {"preview", "HogeView.swift"},
		"watch":   {"preview", "watch", "HogeView.swift"},
		"serve":   {"preview", "serve"},
		"report":  {"preview", "report", "HogeView.swift", "--output", "out"},
	}
	for name, args := range commands {
		t.Run(name+" with the flag", func(t *testing.T) {
			setUpProject(t)
			writeFile(t, "rules.json", `{"rules": [{"url": "*"}]}`, 0o600)
			assertRejectsRules(t, append(args, "--network-rules", "rules.json"))
		})
		t.Run(name+" with .axerc", func(t *testing.T) {
			setUpProject(t, "NETWORK_RULES=rules.json")
			writeFile(t, "rules.json", `{"rules": [{"url": "*"}]}`, 0o600)
			assertRejectsRules(t, args)
		})
	}
}

func assertRejectsRules(t *testing.T, args []string) {
	t.Helper()
	rootCmd.SetArgs(args)
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "rules.json: rules[0]") {
		t.Errorf("error = %v, want one about rules[0] in rules.json", err)
	}
}

func TestLoadNetworkRules(t *testing.T) {
	const valid = `{"rules": [{"url": "*", "fail": "timedOut"}]}`

	t.Run("not configured", func(t *testing.T) {
		setUpProject(t)
		if rules, err := loadNetworkRules(); rules != nil || err != nil {
			t.Errorf("got %v, %v, want no rules", rules, err)
		}
	})
	t.Run("from .axerc, relative to the current directory", func(t *testing.T) {
		setUpProject(t, "NETWORK_RULES=config/rules.json")
		writeFile(t, "config/rules.json", valid, 0o600)
		if rules, err := loadNetworkRules(); rules == nil || err != nil {
			t.Errorf("got %v, %v, want rules", rules, err)
		}
	})
	t.Run("the flag wins over .axerc", func(t *testing.T) {
		setUpProject(t, "NETWORK_RULES=missing.json")
		writeFile(t, "rules.json", valid, 0o600)
		previewNetworkRules = "rules.json"
		if rules, err := loadNetworkRules(); rules == nil || err != nil {
			t.Errorf("got %v, %v, want the flag's rules", rules, err)
		}
	})
}
