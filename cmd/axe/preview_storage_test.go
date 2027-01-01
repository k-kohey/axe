package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/remote"
	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
)

// isolateHome gives the test its own directory of running previews.
func isolateHome(t *testing.T) {
	t.Helper()
	// Not t.TempDir(), because socket paths have a small maximum length.
	home, err := os.MkdirTemp("/tmp", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	if err := os.MkdirAll(preview.RunningDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	previewProject.device = ""
	t.Cleanup(func() { previewProject.device = "" })
}

func runPreview(t *testing.T, device, file string) *remote.Server {
	t.Helper()
	s, err := remote.Listen(remote.SocketPath(preview.RunningDir(), device), remote.Preview{Device: device, File: file})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func assertError(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one that contains %q", want)
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
}

func TestRunningPreviewIsTheOnlyOneOrTheOneOfTheDevice(t *testing.T) {
	isolateHome(t)
	choose := func(device string) (string, error) {
		p, err := runningPreview(t.Context(), preview.RunningDir(), device)
		return p.File, err
	}

	_, err := choose("")
	assertError(t, err, "no preview is running", "axe preview watch")
	_, err = choose("A")
	assertError(t, err, "no preview is running", "axe preview watch")

	runPreview(t, "A", "/a/HogeView.swift")
	if file, err := choose(""); err != nil || file != "/a/HogeView.swift" {
		t.Errorf("the only preview: %q, %v", file, err)
	}
	_, err = choose("B")
	assertError(t, err, "simulator B", "A  /a/HogeView.swift")

	runPreview(t, "B", "/a/FugaView.swift")
	_, err = choose("")
	assertError(t, err, "--device", "A  /a/HogeView.swift", "B  /a/FugaView.swift")
	if file, err := choose("B"); err != nil || file != "/a/FugaView.swift" {
		t.Errorf("with --device: %q, %v", file, err)
	}
}

func TestChangeAppRelaunchesOnlyWhenTheChangeIsStored(t *testing.T) {
	isolateHome(t)
	s := runPreview(t, "A", "HogeView.swift")
	stored := func(context.Context, storehook.App) error { return nil }
	run := func(relaunch bool, change func(context.Context, storehook.App) error) (string, error) {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		cmd.SetContext(t.Context())
		err := changeApp(cmd, relaunch, "done", change)
		return out.String(), err
	}

	if out, err := run(false, stored); err != nil || out != "done in the app that previews HogeView.swift.\n" {
		t.Errorf("without a relaunch: %q, %v", out, err)
	}
	if out, err := run(true, func(context.Context, storehook.App) error { return errors.New("no entitlement") }); out != "" {
		t.Errorf("a change that failed prints %q, %v", out, err)
	} else {
		assertError(t, err, "no entitlement")
	}
	select {
	case <-s.Relaunches():
		t.Fatal("the app was restarted")
	default:
	}

	for _, outcome := range []error{nil, errors.New("it crashed")} {
		go func() { (<-s.Relaunches()).Finish(outcome) }()
		out, err := run(true, stored)
		if out != "done in the app that previews HogeView.swift.\n" {
			t.Errorf("output = %q, want that the change is stored", out)
		}
		if outcome != nil {
			assertError(t, err, "the change is stored", "it crashed")
		} else if err != nil {
			t.Errorf("relaunch: %v", err)
		}
	}
}

func TestInAppWaitsForARestartingApp(t *testing.T) {
	attempts := 0
	err := inPreview(t.Context(), remote.Preview{Storage: "/a.app"}, func(_ context.Context, app storehook.App) error {
		if app.Socket != "/a.app" {
			t.Errorf("socket = %q", app.Socket)
		}
		if attempts++; attempts < 3 {
			return storehook.ErrNotRunning
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Errorf("inApp() = %v after %d attempts, want success at the third", err, attempts)
	}
}

// A value that makes the preview crash has to be changeable without the preview.
func TestInAppStartsACrashedApp(t *testing.T) {
	isolateHome(t)
	s := runPreview(t, "A", "HogeView.swift")
	p, err := runningPreview(t.Context(), preview.RunningDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(shown error, startsApp bool) error {
		var running atomic.Bool
		changed := make(chan struct{})
		go func() {
			request := <-s.Relaunches()
			if startsApp {
				running.Store(true)
				<-changed // while axe is still about to show the preview
			}
			request.Finish(shown)
		}()
		return inPreview(t.Context(), p, func(context.Context, storehook.App) error {
			if !running.Load() {
				return storehook.ErrNotRunning
			}
			close(changed)
			return nil
		})
	}

	if err := attempt(nil, true); err != nil {
		t.Errorf("inApp() = %v, want that the new app is used", err)
	}
	assertError(t, attempt(errors.New("no simulator"), false), "not running", "no simulator")
}

func TestStorageCommandsRejectBadArguments(t *testing.T) {
	isolateHome(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"a value of another type", []string{"defaults", "set", "count", "many", "--type", "int"}, "int"},
		{"an unknown type", []string{"defaults", "set", "count", "1", "--type", "number"}, "number"},
		{"a negative number", []string{"defaults", "set", "offset", "-1"}, "set -- offset -1"},
		{"no value", []string{"defaults", "set", "count"}, "the value is missing"},
		{"a type that the keychain does not have", []string{"keychain", "set", "token", "1", "--type", "int"}, "use string or data"},
		{"valid arguments without a preview", []string{"defaults", "list"}, "no preview is running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertError(t, executeStorage(t, tt.args...), tt.want)
		})
	}
}

func TestErrorsDoNotContainTheValue(t *testing.T) {
	isolateHome(t)
	for _, store := range []string{"defaults", "keychain"} {
		err := executeStorage(t, store, "set", "token", "p@ssword", "--type", "data")
		assertError(t, err, "use Base64")
		if strings.Contains(err.Error(), "p@ssword") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestValueCanComeFromStandardInput(t *testing.T) {
	for _, tt := range []struct {
		args        []string
		input, want string
	}{
		{[]string{"abc"}, "ignored", "abc"},
		{[]string{""}, "ignored", ""},
		{nil, "abc\n", "abc"},
		{nil, "abc\r\n", "abc"},
		{nil, "a\nb\n\n", "a\nb\n"},
		{nil, "", ""},
	} {
		if got, err := valueArgument(tt.args, strings.NewReader(tt.input)); err != nil || got != tt.want {
			t.Errorf("valueArgument(%q, %q) = %q, %v, want %q", tt.args, tt.input, got, err, tt.want)
		}
	}

	terminal, err := os.Open(os.DevNull) // a character device too
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terminal.Close() }()
	_, err = valueArgument(nil, terminal)
	assertError(t, err, "the value is missing")
}

// executeStorage runs axe preview with args and resets the flags afterwards.
func executeStorage(t *testing.T, args ...string) error {
	t.Helper()
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		defaultsType, keychainType = "", "string"
	})
	rootCmd.SetErr(io.Discard)
	rootCmd.SetOut(io.Discard)
	rootCmd.SetArgs(append([]string{"preview"}, args...))
	return rootCmd.Execute()
}
