// Package e2e drives the axe binary against a real project and simulator.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
)

// Generous, because CI runners are slow and start without any cache.
const (
	launchTimeout  = 10 * time.Minute
	stepTimeout    = 4 * time.Minute
	screenTimeout  = time.Minute
	stopTimeout    = time.Minute
	commandTimeout = time.Minute
)

// outcome is how axe handled the last change, identified by what it prints to stderr.
type outcome string

const (
	launched     outcome = " for changes (Enter to cycle previews"
	hotReloaded  outcome = "Preview hot-reloaded."
	rebuilt      outcome = "Preview rebuilt and relaunched."
	buildFailed  outcome = `msg="Rebuild error"`
	reloadFailed outcome = `msg="Hot-reload error"`
)

// color fills the screen. It is written as Swift code, each channel is 0 or 1.
type color struct{ red, green, blue int }

var (
	red     = color{1, 0, 0}
	yellow  = color{1, 1, 0}
	blue    = color{0, 0, 1}
	magenta = color{1, 0, 1}
)

func (c color) String() string {
	return fmt.Sprintf("Color(red: %d, green: %d, blue: %d)", c.red, c.green, c.blue)
}

// matches compares with a wide margin: screenshots use the color space of the display, where
// these colors have channels of up to 84 instead of 0 and down to 234 instead of 255.
func (c color) matches(p pixel) bool {
	channel := func(want int, got uint32) bool {
		if want == 1 {
			return got > 190
		}
		return got < 130
	}
	return channel(c.red, p.r) && channel(c.green, p.g) && channel(c.blue, p.b)
}

type pixel struct{ r, g, b uint32 } // 0 to 255

// source is a version of HogeView.swift.
type source struct {
	color    color
	property string // added to HogeView, which hot reload cannot do
}

const (
	validProperty  = "@State private var fuga = 0"
	brokenProperty = "@State private var fuga: MissingType = 0"
)

//go:embed testdata/HogeApp/HogeApp/HogeView.swift
var hogeView string

func (s source) render(t *testing.T) string {
	t.Helper()
	const body = "    var body: some View {\n"
	text := replaceOnce(t, hogeView, red.String(), s.color.String())
	if s.property != "" {
		text = replaceOnce(t, text, body, "    "+s.property+"\n"+body)
	}
	return text
}

func replaceOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("HogeView.swift contains %q %d times, want once", old, n)
	}
	return strings.Replace(text, old, replacement, 1)
}

// session is one run of `axe preview watch`.
type session struct {
	name   string
	flags  []string
	launch source
	screen color // after the launch
	steps  []step
}

type step struct {
	name   string
	write  source
	want   outcome
	screen color
}

// sessions run in this order. Each one starts from the build that the previous one left behind.
var sessions = []session{
	{
		name:   "recover while watching",
		launch: source{color: red},
		screen: red,
		steps: []step{
			{"edit body", source{color: yellow}, hotReloaded, yellow},
			{"break structure", source{magenta, brokenProperty}, buildFailed, yellow},
			{"fix structure", source{blue, validProperty}, rebuilt, blue},
			{"edit body again", source{magenta, validProperty}, hotReloaded, magenta},
		},
	},
	{
		name:   "recover from a broken launch",
		flags:  []string{"--reuse-build"},
		launch: source{yellow, brokenProperty},
		screen: blue, // of the last build, which does not contain later hot reloads
		steps: []step{
			{"fix structure", source{red, validProperty}, rebuilt, red},
			{"edit body", source{yellow, validProperty}, hotReloaded, yellow},
		},
	},
}

func TestWatchRecoversFromErrors(t *testing.T) {
	axe := os.Getenv("AXE_E2E_BIN")
	if axe == "" {
		t.Skip("needs a simulator and AXE_E2E_BIN, the path of the axe binary; run: mise run test:e2e")
	}
	checkDeadline(t)

	env := environment{axe: axe, project: copyProject(t), udid: createSimulator(t, axe)}
	for _, s := range sessions {
		if !t.Run(s.name, func(t *testing.T) { s.run(t, env) }) {
			return
		}
	}
}

// checkDeadline makes sure that a wait in this file times out before the test binary does,
// which would skip the cleanup.
func checkDeadline(t *testing.T) {
	t.Helper()
	longest := 5 * commandTimeout
	for _, s := range sessions {
		longest += launchTimeout + screenTimeout + stopTimeout
		longest += time.Duration(len(s.steps)) * (stepTimeout + screenTimeout)
	}
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < longest {
		t.Fatalf("go test -timeout has to be longer than %v", longest)
	}
}

type environment struct {
	axe     string
	project string // directory
	udid    string
}

func (e environment) sourceFile() string {
	return filepath.Join(e.project, "HogeApp", "HogeView.swift")
}

// write replaces the source file atomically, like editors do, so that axe never reads half of it.
func (e environment) write(t *testing.T, s source) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "HogeView.swift")
	if err := os.WriteFile(tmp, []byte(s.render(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.sourceFile()); err != nil {
		t.Fatal(err)
	}
}

func (s session) run(t *testing.T, env environment) {
	env.write(t, s.launch)
	start := time.Now()
	w := startWatch(t, env, s.flags)
	w.expect(t, launched, launchTimeout)
	w.expectScreen(t, "0 launch", s.screen)
	t.Logf("launch: %v", time.Since(start).Round(time.Second))

	for i, step := range s.steps {
		start := time.Now()
		env.write(t, step.write)
		w.expect(t, step.want, stepTimeout)
		w.expectScreen(t, fmt.Sprintf("%d %s", i+1, step.name), step.screen)
		t.Logf("%s: %v", step.name, time.Since(start).Round(time.Second))
	}
}

// watch is a running `axe preview watch`.
type watch struct {
	env      environment
	cmd      *exec.Cmd
	logPath  string
	outcomes chan outcome // closed when axe has exited
}

func startWatch(t *testing.T, env environment, flags []string) *watch {
	t.Helper()
	args := append([]string{
		"preview", "watch", env.sourceFile(),
		"--project", filepath.Join(env.project, "HogeApp.xcodeproj"), "--scheme", "HogeApp",
		"--device", env.udid, "--headless", "-v",
	}, flags...)
	w := &watch{
		env:      env,
		cmd:      exec.Command(env.axe, args...),
		logPath:  filepath.Join(t.ArtifactDir(), "axe.log"),
		outcomes: make(chan outcome, 100),
	}
	w.cmd.Dir = env.project
	stderr, err := w.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(w.logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go w.read(stderr, log)
	t.Cleanup(func() { w.stop(t) })
	return w
}

// read copies stderr to log and reports the outcomes in it, until axe exits.
func (w *watch) read(stderr io.Reader, log io.WriteCloser) {
	defer close(w.outcomes)
	lines := bufio.NewReader(stderr) // not a Scanner: a build error is one very long line
	for {
		line, err := lines.ReadString('\n')
		_, _ = io.WriteString(log, line)
		for _, o := range []outcome{launched, hotReloaded, rebuilt, buildFailed, reloadFailed} {
			if strings.Contains(line, string(o)) {
				w.outcomes <- o
			}
		}
		if err != nil {
			break
		}
	}
	_ = log.Close()
	_ = w.cmd.Wait()
}

func (w *watch) stop(t *testing.T) {
	_ = w.cmd.Process.Signal(syscall.SIGINT)
	timeout := time.After(stopTimeout)
	for {
		select {
		case _, running := <-w.outcomes:
			if !running {
				return
			}
		case <-timeout:
			t.Errorf("axe did not stop within %v after SIGINT", stopTimeout)
			_ = w.cmd.Process.Kill()
			// Its children run in process groups of their own, and survive.
			for _, argument := range []string{w.env.udid, w.env.project} {
				_ = exec.Command("pkill", "-KILL", "-f", argument).Run()
			}
			return
		}
	}
}

// expect waits for the next outcome.
func (w *watch) expect(t *testing.T, want outcome, timeout time.Duration) {
	t.Helper()
	select {
	case got, running := <-w.outcomes:
		if !running {
			w.fatalf(t, "axe exited (%v) before it printed %q", w.cmd.ProcessState, want)
		}
		if got != want {
			w.fatalf(t, "axe printed %q, want %q", got, want)
		}
	case <-time.After(timeout):
		w.fatalf(t, "axe did not print %q within %v", want, timeout)
	}
}

// expectScreen waits until the simulator shows want, and keeps the last screenshot as an artifact.
func (w *watch) expectScreen(t *testing.T, name string, want color) {
	t.Helper()
	path := filepath.Join(t.ArtifactDir(), strings.ReplaceAll(name, " ", "-")+".png")
	timeout := time.After(screenTimeout)
	for {
		got, err := w.env.screenshot(path)
		if err == nil && want.matches(got) {
			t.Logf("%s: screen shows %v for %v", name, got, want)
			return
		}
		select {
		case <-timeout:
			w.fatalf(t, "%s: screen shows %v (error: %v), want %v", name, got, err, want)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// screenshot saves the screen to path and returns the pixel in its center.
func (e environment) screenshot(path string) (pixel, error) {
	deviceSet, err := platform.AxeDeviceSetPath()
	if err != nil {
		return pixel{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), screenTimeout/2)
	defer cancel()
	data, err := platform.Screenshot(ctx, e.udid, deviceSet)
	if err != nil {
		return pixel{}, err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return pixel{}, err
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return pixel{}, err
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	return pixel{r >> 8, g >> 8, b >> 8}, nil
}

func (w *watch) fatalf(t *testing.T, format string, args ...any) {
	t.Helper()
	log, _ := os.ReadFile(w.logPath)
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	last := lines[max(0, len(lines)-20):]
	t.Fatalf("%s\n\nLast lines of axe (all in %s):\n%s", fmt.Sprintf(format, args...), w.logPath, strings.Join(last, "\n"))
}

// copyProject returns a copy of HogeApp that the test may edit.
func copyProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/HogeApp")); err != nil {
		t.Fatal(err)
	}
	cache, err := build.NewProjectDirs(filepath.Join(dir, "HogeApp.xcodeproj"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(cache.Root); err != nil {
			t.Errorf("removing the build cache: %v", err)
		}
	})
	return dir
}

// createSimulator adds a simulator that only this test uses.
func createSimulator(t *testing.T, axe string) string {
	t.Helper()
	deviceSet, err := platform.AxeDeviceSetPath()
	if err != nil {
		t.Fatal(err)
	}

	var available []platform.AvailableDeviceType
	runJSON(t, &available, axe, "preview", "simulator", "list", "--available", "--json")
	var deviceType, runtime string
	for _, d := range available {
		if strings.HasPrefix(d.Name, "iPhone") {
			deviceType, runtime = d.Identifier, d.Runtimes[len(d.Runtimes)-1].Identifier
			break
		}
	}
	if deviceType == "" {
		t.Fatalf("no iPhone simulator is available: %v", available)
	}

	var simulator platform.ManagedSimulator
	runJSON(t, &simulator, axe, "preview", "simulator", "add", "--device-type", deviceType, "--runtime", runtime, "--json")
	t.Logf("created simulator %s, %s", simulator.Name, simulator.Runtime)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*commandTimeout)
		defer cancel()
		simctl := &platform.RealSimctlRunner{}
		// The state is unknown when a session failed, so only the deletion has to succeed.
		shutdownErr := simctl.Shutdown(ctx, simulator.UDID, deviceSet)
		if err := simctl.Delete(ctx, simulator.UDID, deviceSet); err != nil {
			t.Errorf("removing simulator %s: %v", simulator.UDID, errors.Join(shutdownErr, err))
		}
	})
	return simulator.UDID
}

// runJSON runs a command and decodes its stdout into result.
func runJSON(t *testing.T, result any, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		err = json.Unmarshal(out, result)
	}
	if err != nil {
		t.Fatalf("%v: %v\n%s%s", cmd, err, out, stderr.Bytes())
	}
}
