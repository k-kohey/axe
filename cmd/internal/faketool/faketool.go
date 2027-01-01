// Package faketool replaces command line tools in tests.
package faketool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The same file for every tool: macOS scans the content of a new executable when it starts
// for the first time, which takes longer than most tests.
const launcher = `#!/bin/sh
{ printf '%s\037' "$@"; echo; } >> "$0.calls"
. "$0.sh"
`

// Tool is a fake that Install has put into the PATH.
type Tool struct{ path string }

// Install puts a tool into the PATH for the rest of the test. It runs script with sh.
func Install(t testing.TB, name, script string) Tool {
	t.Helper()
	dir := t.TempDir()
	tool := Tool{path: filepath.Join(dir, name)}
	for path, content := range map[string]string{tool.path: launcher, tool.path + ".sh": script} {
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return tool
}

// Calls returns the arguments of each call so far.
func (f Tool) Calls(t testing.TB) [][]string {
	t.Helper()
	data, err := os.ReadFile(f.path + ".calls")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.Lines(string(data)) {
		args := strings.Split(strings.TrimSuffix(line, "\n"), "\x1f")
		calls = append(calls, args[:len(args)-1])
	}
	return calls
}
