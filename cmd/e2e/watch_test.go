// Package e2e drives the axe binary against a real project and simulator.
package e2e

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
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
	launchTimeout    = 10 * time.Minute
	stepTimeout      = 4 * time.Minute
	screenTimeout    = time.Minute
	stopTimeout      = time.Minute
	commandTimeout   = time.Minute
	firstBootTimeout = 10 * time.Minute
	cloneTimeout     = 3 * commandTimeout // with the deletion at the end
)

// outcome is how axe handled the last change, identified by what it prints to stderr.
type outcome string

const (
	launched     outcome = " for changes (Enter to cycle previews"
	hotReloaded  outcome = "Preview hot-reloaded."
	depReloaded  outcome = "Preview incrementally reloaded." // first edit of a dependency
	rebuilt      outcome = "Preview rebuilt and relaunched."
	buildFailed  outcome = `msg="Rebuild error"`
	reloadFailed outcome = `msg="Hot-reload error"`
)

// color fills the part of the screen that a view occupies. It is written as Swift code, each channel is 0 or 1.
type color struct{ red, green, blue int }

var (
	red     = color{1, 0, 0}
	green   = color{0, 1, 0}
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

// screen is what the preview shows: HogeView above, and FugaView of a local package below.
type screen struct{ hoge, fuga color }

// view is a source file that the test edits.
type view struct {
	path   string // in the project
	source string
	color  color  // in source
	body   string // first line of the body in source
}

//go:embed testdata/HogeApp/HogeApp/HogeView.swift
var hogeSource string

//go:embed testdata/HogeApp/Packages/HogeUI/Sources/HogeUI/FugaView.swift
var fugaSource string

// piyoSource becomes a file in a folder that does not exist at the start. Its name is that of a
// file in the app. Only the use of its member shows that the preview depends on it.
const piyoSource = `import SwiftUI

extension View {
    var piyo: some View {
        Color(red: 0, green: 0, blue: 1)
    }
}
`

var (
	hogeView = view{"HogeApp/HogeView.swift", hogeSource, red, "    var body: some View {\n"}
	fugaView = view{"Packages/HogeUI/Sources/HogeUI/FugaView.swift", fugaSource, green, "    public var body: some View {\n"}
	piyoView = view{"Packages/HogeUI/Sources/HogeUI/Piyo/HogeView.swift", piyoSource, blue, "    var piyo: some View {\n"}
)

// version is the content of a view's source file.
type version struct {
	view     view
	color    color
	property string // added to the view, which hot reload cannot do
	instead  string // view to show instead of the color
}

const (
	validProperty  = "@State private var fuga = 0"
	brokenProperty = "@State private var fuga: MissingType = 0"
)

func (v version) render(t *testing.T) string {
	t.Helper()
	text := replaceOnce(t, v.view.source, v.view.color.String(), cmp.Or(v.instead, v.color.String()))
	if v.property != "" {
		text = replaceOnce(t, text, v.view.body, "    "+v.property+"\n"+v.view.body)
	}
	return text
}

func replaceOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("the source contains %q %d times, want once", old, n)
	}
	return strings.Replace(text, old, replacement, 1)
}

// session is one run of `axe preview watch` for HogeView.
type session struct {
	name   string
	flags  []string
	launch version
	screen screen // after the launch
	steps  []step
}

type step struct {
	name   string
	write  version
	want   outcome
	screen screen
}

// sessions run in this order. Each one starts from the build that the previous one left behind.
var sessions = []session{
	{
		name:   "recover while watching",
		launch: version{view: hogeView, color: red},
		screen: screen{red, green},
		steps: []step{
			{"edit body", version{view: hogeView, color: yellow}, hotReloaded, screen{yellow, green}},
			{"edit package", version{view: fugaView, color: blue}, depReloaded, screen{yellow, blue}},
			{"edit package again", version{view: fugaView, color: magenta}, hotReloaded, screen{yellow, magenta}},
			{"break structure", version{view: hogeView, color: green, property: brokenProperty}, buildFailed, screen{yellow, magenta}},
			{"fix structure", version{view: hogeView, color: blue, property: validProperty}, rebuilt, screen{blue, magenta}},
			{"change structure of package", version{view: fugaView, color: red, property: validProperty}, rebuilt, screen{blue, red}},
			{"edit body again", version{view: hogeView, color: yellow, property: validProperty}, hotReloaded, screen{yellow, red}},
			{"use a missing property", version{view: fugaView, property: validProperty, instead: "piyo"}, buildFailed, screen{yellow, red}},
			{"add it in a new folder", version{view: piyoView, color: blue}, rebuilt, screen{yellow, blue}},
			{"edit the file in the new folder", version{view: piyoView, color: green}, depReloaded, screen{yellow, green}},
		},
	},
	{
		name:   "recover from a broken launch",
		flags:  []string{"--reuse-build"},
		launch: version{view: hogeView, color: green, property: brokenProperty},
		screen: screen{yellow, blue}, // of the last build, which does not contain later hot reloads
		steps: []step{
			{"fix structure", version{view: hogeView, color: magenta, property: validProperty}, rebuilt, screen{magenta, green}},
			{"edit body", version{view: hogeView, color: yellow, property: validProperty}, hotReloaded, screen{yellow, green}},
		},
	},
}

func TestWatchRecoversFromErrors(t *testing.T) {
	var longest time.Duration
	for _, s := range sessions {
		longest += launchTimeout + screenTimeout + stopTimeout
		longest += time.Duration(len(s.steps)) * (stepTimeout + screenTimeout)
	}
	env := newEnvironment(t, longest)
	for _, s := range sessions {
		if !t.Run(s.name, func(t *testing.T) { s.run(t, env) }) {
			return
		}
	}
}

// newEnvironment prepares a test that takes longest at most.
func newEnvironment(t *testing.T, longest time.Duration) environment {
	t.Helper()
	axe := os.Getenv("AXE_E2E_BIN")
	if axe == "" {
		t.Skip("needs a simulator and AXE_E2E_BIN, the path of the axe binary; run: mise run test:e2e")
	}
	checkDeadline(t, 5*commandTimeout+firstBootTimeout+longest)
	return environment{axe: axe, project: copyProject(t), simulator: createSimulator(t, axe)}
}

// checkDeadline makes sure that a wait of the test times out before the test binary does,
// which would skip the cleanup.
func checkDeadline(t *testing.T, longest time.Duration) {
	t.Helper()
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < longest {
		t.Fatalf("go test -timeout has to be longer than %v", longest)
	}
}

type environment struct {
	axe     string
	project string // directory
	simulator
}

func (e environment) path(v view) string { return filepath.Join(e.project, v.path) }

func (e environment) write(t *testing.T, v version) {
	t.Helper()
	e.writeSource(t, v.view, v.render(t))
}

// writeSource replaces a file atomically, like editors do, so that axe never reads half of it.
func (e environment) writeSource(t *testing.T, v view, source string) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "View.swift")
	if err := os.WriteFile(tmp, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.path(v)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.path(v)); err != nil {
		t.Fatal(err)
	}
}

// stop ends axe and waits for its exit, which closes exited.
func (e environment) stop(t *testing.T, axe *exec.Cmd, exited <-chan struct{}) {
	_ = axe.Process.Signal(syscall.SIGINT)
	select {
	case <-exited:
	case <-time.After(stopTimeout):
		t.Errorf("axe did not stop within %v after SIGINT", stopTimeout)
		_ = axe.Process.Kill()
		// Its children run in process groups of their own, and survive.
		for _, argument := range []string{e.udid, e.project} {
			_ = exec.Command("pkill", "-KILL", "-f", argument).Run()
		}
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
	exited   chan struct{}
}

func startWatch(t *testing.T, env environment, flags []string) *watch {
	t.Helper()
	args := append([]string{
		"preview", "watch", env.path(hogeView),
		"--project", filepath.Join(env.project, "HogeApp.xcodeproj"), "--scheme", "HogeApp",
		"--device", env.udid, "--headless", "-v",
	}, flags...)
	w := &watch{
		env:      env,
		cmd:      exec.Command(env.axe, args...),
		logPath:  filepath.Join(t.ArtifactDir(), "axe.log"),
		outcomes: make(chan outcome, 100),
		exited:   make(chan struct{}),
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
	t.Cleanup(func() { env.stop(t, w.cmd, w.exited) })
	return w
}

// read copies stderr to log and reports the outcomes in it, until axe exits.
func (w *watch) read(stderr io.Reader, log io.WriteCloser) {
	defer close(w.exited)
	defer close(w.outcomes)
	lines := bufio.NewReader(stderr) // not a Scanner: a build error is one very long line
	for {
		line, err := lines.ReadString('\n')
		_, _ = io.WriteString(log, line) //nolint:gosec // G705 false positive: a log file, not HTML
		for _, o := range []outcome{launched, hotReloaded, depReloaded, rebuilt, buildFailed, reloadFailed} {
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
func (w *watch) expectScreen(t *testing.T, name string, want screen) {
	t.Helper()
	path := filepath.Join(t.ArtifactDir(), strings.ReplaceAll(name, " ", "-")+".png")
	timeout := time.After(screenTimeout)
	for {
		got, err := screenshot(w.env.udid, path)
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

// screenPixels holds a pixel from the middle of each view.
type screenPixels struct{ hoge, fuga pixel }

// screenshot saves the screen of a simulator to path and returns the pixels to compare.
func screenshot(udid, path string) (screenPixels, error) {
	deviceSet, err := platform.AxeDeviceSetPath()
	if err != nil {
		return screenPixels{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), screenTimeout/2)
	defer cancel()
	data, err := platform.Screenshot(ctx, udid, deviceSet)
	if err != nil {
		return screenPixels{}, err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return screenPixels{}, err
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return screenPixels{}, err
	}
	return pixelsOf(img), nil
}

func pixelsOf(img image.Image) screenPixels {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	at := func(y int) pixel {
		r, g, b, _ := img.At(width/2, y).RGBA()
		return pixel{r >> 8, g >> 8, b >> 8}
	}
	return screenPixels{hoge: at(height / 4), fuga: at(height * 3 / 4)}
}

func (s screen) matches(p screenPixels) bool { return s.hoge.matches(p.hoge) && s.fuga.matches(p.fuga) }

func (w *watch) fatalf(t *testing.T, format string, args ...any) {
	t.Helper()
	fatalf(t, w.logPath, format, args...)
}

// fatalf ends the test and shows what axe has written last.
func fatalf(t *testing.T, logPath, format string, args ...any) {
	t.Helper()
	log, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	last := lines[max(0, len(lines)-50):] // more than the usage text that follows an error
	t.Fatalf("%s\n\nLast lines of axe (all in %s):\n%s", fmt.Sprintf(format, args...), logPath, strings.Join(last, "\n"))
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

// simulator is one of axe's simulators.
type simulator struct{ udid, name, deviceType, runtime string }

// createSimulator adds a simulator that only this test uses.
func createSimulator(t *testing.T, axe string) simulator {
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

	var added platform.ManagedSimulator
	runJSON(t, &added, axe, "preview", "simulator", "add", "--device-type", deviceType, "--runtime", runtime, "--json")
	t.Logf("created simulator %s, %s", added.Name, added.Runtime)
	deleteAfterTest(t, added.UDID, deviceSet)

	// A new simulator sets itself up during its first boot. On CI that takes longer than axe
	// waits for a boot.
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), firstBootTimeout)
	defer cancel()
	for _, args := range [][]string{{"bootstatus", added.UDID, "-b"}, {"shutdown", added.UDID}} {
		cmd := exec.CommandContext(ctx, "xcrun", append([]string{"simctl", "--set", deviceSet}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", cmd, err, out)
		}
	}
	t.Logf("first boot: %v", time.Since(start).Round(time.Second))
	return simulator{added.UDID, added.Name, deviceType, runtime}
}

// clone adds another simulator of the type of s, which must not run. It has the first boot behind it,
// unlike one that axe would add for a second preview.
func (s simulator) clone(t *testing.T) {
	t.Helper()
	deviceSet, err := platform.AxeDeviceSetPath()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	udid, err := (&platform.RealSimctlRunner{}).Clone(ctx, s.udid, s.name+" clone", deviceSet)
	if err != nil {
		t.Fatalf("cloning simulator %s: %v", s.udid, err)
	}
	deleteAfterTest(t, udid, deviceSet)
}

func deleteAfterTest(t *testing.T, udid, deviceSet string) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*commandTimeout)
		defer cancel()
		simctl := &platform.RealSimctlRunner{}
		// The state is unknown when a session failed, so only the deletion has to succeed.
		shutdownErr := simctl.Shutdown(ctx, udid, deviceSet)
		if err := simctl.Delete(ctx, udid, deviceSet); err != nil {
			t.Errorf("removing simulator %s: %v", udid, errors.Join(shutdownErr, err))
		}
	})
}

// runJSON runs a command and decodes its stdout into result.
func runJSON(t *testing.T, result any, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G702: running AXE_E2E_BIN is the point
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
