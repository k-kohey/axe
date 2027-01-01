package runner

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeTools puts stand-ins for the external tools first in PATH. They print output and exit
// with status. The returned function gives the command line of the last call and its
// environment.
func fakeTools(t *testing.T, output, status string) func() (command, env []string) {
	t.Helper()
	bin, log := t.TempDir(), t.TempDir()
	const script = `#!/bin/sh
printf '%s\n' "$(basename "$0")" "$@" > "$FAKE_LOG/command"
env > "$FAKE_LOG/env"
echo "$FAKE_OUTPUT" >&2
echo "$FAKE_OUTPUT"
exit "$FAKE_STATUS"
`
	for _, tool := range []string{"xcrun", "codesign"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_OUTPUT", output)
	t.Setenv("FAKE_STATUS", status)
	lines := func(name string) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(log, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	return func() (command, env []string) { return lines("command"), lines("env") }
}

func TestCommands(t *testing.T) {
	app, tc := &App{}, &Toolchain{}
	tests := []struct {
		name string
		run  func(context.Context) error
		want []string
	}{
		{
			"install",
			func(ctx context.Context) error { return app.Install(ctx, "UDID", "/Hoge App.app", "") },
			[]string{"xcrun", "simctl", "install", "UDID", "/Hoge App.app"},
		},
		{
			"install in another device set",
			func(ctx context.Context) error { return app.Install(ctx, "UDID", "/Hoge.app", "/Devices") },
			[]string{"xcrun", "simctl", "--set", "/Devices", "install", "UDID", "/Hoge.app"},
		},
		{
			"terminate",
			func(ctx context.Context) error { return app.Terminate(ctx, "UDID", "axe.hoge", "/Devices") },
			[]string{"xcrun", "simctl", "--set", "/Devices", "terminate", "UDID", "axe.hoge"},
		},
		{
			"launch",
			func(ctx context.Context) error {
				_, err := app.Launch(ctx, "UDID", "axe.hoge", "/Devices", nil, []string{"-locale", "ja JP"})
				return err
			},
			[]string{"xcrun", "simctl", "--set", "/Devices", "launch", "--terminate-running-process", "UDID", "axe.hoge", "-locale", "ja JP"},
		},
		{
			"codesign",
			func(ctx context.Context) error { return tc.Codesign(ctx, "/thunk.dylib") },
			[]string{"codesign", "--force", "--sign", "-", "/thunk.dylib"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lastCall := fakeTools(t, "", "0")
			if err := tt.run(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, _ := lastCall(); !slices.Equal(got, tt.want) {
				t.Errorf("command = %q, want %q", got, tt.want)
			}

			fakeTools(t, "the reason", "1")
			if err := tt.run(t.Context()); err == nil || !strings.Contains(err.Error(), "the reason") {
				t.Errorf("error = %v, want what the tool printed", err)
			}
		})
	}
}

func TestApp_Launch(t *testing.T) {
	lastCall := fakeTools(t, "axe.hoge: 4711", "0")
	t.Setenv("INHERITED", "1")
	t.Setenv("SIMCTL_CHILD_HOGE", "old")
	pid, err := (&App{}).Launch(t.Context(), "UDID", "axe.hoge", "", map[string]string{"SIMCTL_CHILD_HOGE": "a b"}, nil)
	if err != nil || pid != 4711 {
		t.Errorf("Launch() = %d, %v, want the process 4711", pid, err)
	}
	_, env := lastCall()
	for _, want := range []string{"INHERITED=1", "SIMCTL_CHILD_HOGE=a b"} {
		if !slices.Contains(env, want) {
			t.Errorf("environment of simctl lacks %q", want)
		}
	}
}

func TestToolchain_SDKPath(t *testing.T) {
	lastCall := fakeTools(t, "/SDKs/iPhoneSimulator.sdk", "0")
	if got, err := (&Toolchain{}).SDKPath(t.Context(), "iphonesimulator"); err != nil || got != "/SDKs/iPhoneSimulator.sdk" {
		t.Errorf("SDKPath() = %q, %v, want what xcrun printed", got, err)
	}
	if got, _ := lastCall(); !slices.Equal(got, []string{"xcrun", "--sdk", "iphonesimulator", "--show-sdk-path"}) {
		t.Errorf("command = %q", got)
	}

	fakeTools(t, "no such SDK", "1")
	if got, err := (&Toolchain{}).SDKPath(t.Context(), "iphonesimulator"); err == nil {
		t.Errorf("SDKPath() = %q, want an error", got)
	}
}

func TestToolchain_Compile(t *testing.T) {
	tc := &Toolchain{}
	for name, compile := range map[string]func(context.Context, []string) ([]byte, error){
		"Swift": tc.CompileSwift,
		"C":     tc.CompileC,
	} {
		t.Run(name, func(t *testing.T) {
			lastCall := fakeTools(t, "warning: x", "0")
			args := []string{"xcrun", "compiler", "-o", "/out dir/a.dylib"}
			out, err := compile(t.Context(), args)
			// The diagnostics can be on either stream.
			if want := "warning: x\nwarning: x\n"; err != nil || string(out) != want {
				t.Errorf("output = %q, %v, want %q", out, err, want)
			}
			if got, _ := lastCall(); !slices.Equal(got, args) {
				t.Errorf("command = %q, want %q", got, args)
			}

			fakeTools(t, "error: y", "1")
			if out, err := compile(t.Context(), args); err == nil || !strings.Contains(string(out), "error: y") {
				t.Errorf("output of a failed compile = %q, %v, want the error", out, err)
			}
			if _, err := compile(t.Context(), nil); err == nil {
				t.Error("compiling without a command must fail")
			}
		})
	}
}

// An app bundle is signed, so the copy has to have the same modes and symlinks.
func TestFileCopy_CopyDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "Hoge App.app"), filepath.Join(dir, "copy.app")
	if err := os.MkdirAll(filepath.Join(src, "Frameworks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "Frameworks", "Hoge"), []byte("code"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Frameworks/Hoge", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	if err := (&FileCopy{}).CopyDir(t.Context(), src, dst); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "Frameworks", "Hoge")); err != nil || string(data) != "code" {
		t.Errorf("copied file = %q, %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(dst, "Frameworks", "Hoge")); err != nil || info.Mode() != fs.FileMode(0o755) {
		t.Errorf("mode of the copied file = %v, %v, want 755", info, err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != "Frameworks/Hoge" {
		t.Errorf("copied symlink = %q, %v", target, err)
	}

	missing := filepath.Join(dir, "missing")
	if err := (&FileCopy{}).CopyDir(t.Context(), missing, filepath.Join(dir, "other")); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("error = %v, want one that names %s", err, missing)
	}
}

// clearGitEnv keeps git away from the repository of axe: a hook and git rebase --exec set GIT_DIR,
// which wins over the directory that git runs in.
func clearGitEnv(t *testing.T) {
	t.Helper()
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "") // restores it after the test
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestSourceList(t *testing.T) {
	clearGitEnv(t)
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	add := func(name, content string) string {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	sources := &SourceList{}
	check := func(root string, wantFiles, wantDirs []string) {
		t.Helper()
		files, err := sources.SwiftFiles(t.Context(), root)
		slices.Sort(files)
		if err != nil || !slices.Equal(files, wantFiles) {
			t.Errorf("SwiftFiles(%s) = %q, %v, want %q", root, files, err, wantFiles)
		}
		dirs, err := sources.SwiftDirs(t.Context(), root)
		slices.Sort(dirs)
		if err != nil || !slices.Equal(dirs, wantDirs) {
			t.Errorf("SwiftDirs(%s) = %q, %v, want %q", root, dirs, err, wantDirs)
		}
	}
	mustFail := func(reason string) {
		t.Helper()
		if files, err := sources.SwiftFiles(t.Context(), repo); err == nil {
			t.Errorf("%s: SwiftFiles() = %q, want an error, so that the caller looks for itself", reason, files)
		}
		if dirs, err := sources.SwiftDirs(t.Context(), repo); err == nil {
			t.Errorf("%s: SwiftDirs() = %q, want an error, so that the caller looks for itself", reason, dirs)
		}
	}

	mustFail("no repository")
	git("init", "-q")
	mustFail("empty repository")

	add(".gitignore", "Generated/\n")
	add("README.md", "")
	add("Generated/Ignored.swift", "")
	tracked := add("App/Hoge.swift", "")
	git("add", "App")
	untracked := add("App/Fuga.swift", "")
	// git quotes such names by default.
	quoted := add("App/画面/一覧 View.swift", "")
	other := add("Other/Piyo.swift", "")

	app := filepath.Join(repo, "App")
	check(repo, []string{untracked, tracked, quoted, other}, []string{app, filepath.Join(app, "画面"), filepath.Join(repo, "Other")})
	check(app, []string{untracked, tracked, quoted}, []string{app, filepath.Join(app, "画面")})
}
