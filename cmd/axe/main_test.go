package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// runAsAxe makes the test binary behave like axe, for what only a process shows.
const runAsAxe = "AXE_TEST_RUN_AS_AXE"

func TestMain(m *testing.M) {
	if os.Getenv(runAsAxe) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// axe runs a command line in this process. Nothing is typed or piped into it.
func axe(t *testing.T, args ...string) (stdout string, err error) {
	t.Helper()
	terminal, err := os.Open(os.DevNull) // a character device too
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terminal.Close() }()
	return axeWithInput(t, terminal, args...)
}

func axeWithInput(t *testing.T, input io.Reader, args ...string) (stdout string, err error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetIn(input)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs(args)
	defer reset(rootCmd)
	err = rootCmd.Execute()
	// Cobra prints the usage to standard error, unless a test sets the output.
	stdout, _, _ = strings.Cut(out.String(), "Usage:\n")
	return stdout, err
}

// reset undoes what a command line has set, because the commands live as long as the process.
func reset(cmd *cobra.Command) {
	cmd.SilenceUsage = false
	for _, flags := range []*pflag.FlagSet{cmd.Flags(), cmd.PersistentFlags()} {
		flags.VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	for _, child := range cmd.Commands() {
		reset(child)
	}
}

// emptyDirectory makes a new directory the current and the home directory, and puts an
// idb_companion into PATH. It is ".", because the paths of sockets must be short.
func emptyDirectory(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", ".")
	writeFile(t, "bin/idb_companion", "#!/bin/sh\n")
	if err := os.Chmod("bin/idb_companion", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin"))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replaceBackend lets a test replace parts of backend.
func replaceBackend(t *testing.T) {
	t.Helper()
	original := backend
	t.Cleanup(func() { backend = original })
}

func assertError(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("no error, want one that contains %q", want)
		return
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
}

// Scripts rely on the exit code, and on a standard output that only has the result: they write
// screenshots with 'axe preview HogeView.swift > a.png'.
func TestProcess(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	emptyDirectory(t)
	tests := map[string]struct {
		args       []string
		env        string
		wantExit   int
		wantStdout string // part of it, or "" for none at all
		wantStderr string
		wantUsage  bool // because the command line is wrong; otherwise it would bury the error
	}{
		"version":                        {args: []string{"--version"}, wantStdout: "axe version " + version},
		"valid command line, no project": {args: []string{"preview", "HogeView.swift"}, wantExit: 1, wantStderr: "--project"},
		"missing argument":               {args: []string{"preview"}, wantExit: 1, wantStderr: "accepts 1 arg", wantUsage: true},
		"unknown flag":                   {args: []string{"preview", "serve", "--hoge"}, wantExit: 1, wantStderr: "--hoge", wantUsage: true},
		"missing flag":                   {args: []string{"preview", "simulator", "add"}, wantExit: 1, wantStderr: `"device-type", "runtime"`, wantUsage: true},
		"flag without an effect": {args: []string{"preview", "HogeView.swift", "--full-thunk"}, wantExit: 1,
			wantStderr: "it has no effect anymore"},
		"help on a Mac": {args: []string{"preview", "watch", "--help"}, wantStdout: "shut the simulator down on exit\n"},
		"help in CI":    {args: []string{"preview", "watch", "--help"}, env: "CI=true", wantStdout: "shut the simulator down on exit (default true)\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, tt.args...)
			cmd.Env = append(os.Environ(), runAsAxe+"=1", "CI=", tt.env)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			_ = cmd.Run()
			if exit := cmd.ProcessState.ExitCode(); exit != tt.wantExit {
				t.Errorf("exit code = %d, want %d", exit, tt.wantExit)
			}
			if got := stdout.String(); !strings.Contains(got, tt.wantStdout) || (got != "") != (tt.wantStdout != "") {
				t.Errorf("stdout = %q, want %q", got, tt.wantStdout)
			}
			if got := stderr.String(); !strings.Contains(got, tt.wantStderr) || strings.Contains(got, "Usage:") != tt.wantUsage {
				t.Errorf("stderr = %q, want %q, usage: %v", got, tt.wantStderr, tt.wantUsage)
			}
		})
	}
}

func TestVerbose(t *testing.T) {
	emptyDirectory(t)
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	for _, tt := range []struct {
		flag string
		want slog.Level
	}{{"--verbose=false", slog.LevelWarn}, {"-v", slog.LevelDebug}} {
		_, _ = axe(t, "preview", "build", tt.flag)
		for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn} {
			if got := slog.Default().Enabled(t.Context(), level); got != (level >= tt.want) {
				t.Errorf("%s: logs of level %v are on: %v", tt.flag, level, got)
			}
		}
	}
}
