package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// inputSource turns yellow when a tap on its upper half has given the field the focus, and green when the
// user then types 日本. A drag over the upper half adds blue.
const inputSource = `import SwiftUI

struct HogeView: View {
    @State private var text = ""
    @State private var isDragged = false
    @FocusState private var isFocused: Bool

    var body: some View {
        VStack(spacing: 0) {
            Color(red: text == "日本" ? 0 : 1, green: isFocused ? 1 : 0, blue: isDragged ? 1 : 0)
                .onTapGesture { isFocused = true }
                .gesture(DragGesture(minimumDistance: 50).onEnded { isDragged = $0.translation.height > 100 })
            TextField("", text: $text)
                .focused($isFocused)
                .frame(maxHeight: .infinity)
                .background(Color(red: 0, green: 1, blue: 0))
        }
        .ignoresSafeArea()
        .ignoresSafeArea(.keyboard)
    }
}

#Preview {
    HogeView()
}
`

// TestWebShowsThePreview does what the page of `axe preview web` does for the user.
func TestWebShowsThePreview(t *testing.T) {
	env := newEnvironment(t, launchTimeout+5*stepTimeout+stopTimeout)
	w := startWeb(t, env)

	w.waitFor(t, "the preview on the simulator of --device", launchTimeout, func(e webEvent) bool {
		return shows(screen{red, green})(e) && e.Frame.Device == env.udid
	})

	env.write(t, version{view: hogeView, color: yellow})
	w.waitFor(t, "the edit", stepTimeout, shows(screen{yellow, green}))

	env.write(t, version{view: hogeView, color: blue, property: brokenProperty})
	w.waitFor(t, "the error of the compiler", stepTimeout, func(e webEvent) bool {
		return e.StreamStatus.Phase == "build_failed" && strings.Contains(e.StreamStatus.Diagnostic, "MissingType")
	})

	env.writeSource(t, hogeView, inputSource)
	w.waitFor(t, "the view that takes input", stepTimeout, shows(screen{red, green}))
	w.send(t, `{"touchDown":{"x":0.5,"y":0.25}}`, `{"touchUp":{"x":0.5,"y":0.25}}`)
	w.waitFor(t, "the tap", stepTimeout, showsAbove(yellow))
	w.send(t, `{"text":{"value":"日本"}}`)
	w.waitFor(t, "the text", stepTimeout, showsAbove(green))
	w.send(t, `{"text":{"value":"\b\b"}}`)
	w.waitFor(t, "the delete key", stepTimeout, showsAbove(yellow))
	w.send(t, `{"touchDown":{"x":0.5,"y":0.1}}`, `{"touchMove":{"x":0.5,"y":0.2}}`, `{"touchMove":{"x":0.5,"y":0.3}}`, `{"touchUp":{"x":0.5,"y":0.4}}`)
	w.waitFor(t, "the drag", stepTimeout, showsAbove(color{1, 1, 1}))
}

func shows(want screen) func(webEvent) bool {
	return func(e webEvent) bool { return e.screen != nil && want.matches(*e.screen) }
}

// showsAbove leaves out the lower half, which the keyboard can cover.
func showsAbove(want color) func(webEvent) bool {
	return func(e webEvent) bool { return e.screen != nil && want.matches(e.screen.hoge) }
}

// web is a running `axe preview web` with an open page.
type web struct {
	logPath  string
	url      string
	streamID string
	events   chan webEvent // closed when the connection ends
}

type webEvent struct {
	StreamID string
	Frame    struct {
		Data   []byte
		Device string
	}
	StreamStatus struct{ Phase, Diagnostic string }
	// A failure of these ends the test.
	StreamStopped *struct{ Reason, Message, Diagnostic string }
	InputStatus   struct{ Error string }

	screen *screenPixels // in Frame
}

// startWeb starts axe with env's simulator.
func startWeb(t *testing.T, env environment) *web {
	t.Helper()
	w := &web{logPath: filepath.Join(t.ArtifactDir(), "axe.log"), events: make(chan webEvent)}
	log, err := os.Create(w.logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(env.axe, "preview", "web", env.path(hogeView), //nolint:gosec // G702: running AXE_E2E_BIN is the point
		"--project", filepath.Join(env.project, "HogeApp.xcodeproj"), "--scheme", "HogeApp",
		"--device", env.udid, "--fresh", "-v")
	cmd.Dir = env.project
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(exited)
	}()
	t.Cleanup(func() { env.stop(t, cmd, exited) })

	address := regexp.MustCompile(`http://127\.0\.0\.1:\d+`)
	timeout := time.After(commandTimeout)
	for w.url == "" {
		text, err := os.ReadFile(w.logPath)
		if err != nil {
			t.Fatal(err)
		}
		w.url = address.FindString(string(text))
		select {
		case <-exited:
			fatalf(t, w.logPath, "axe exited: %v", cmd.ProcessState)
		case <-timeout:
			fatalf(t, w.logPath, "axe does not tell where the page is")
		case <-time.After(100 * time.Millisecond):
		}
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.url+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: the URL is that of the axe in this test
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = resp.Body.Close()
	})
	go w.read(resp.Body, done)
	return w
}

// read decodes the events. An event is a line with data, and a name before it if it is about the page.
func (w *web) read(body io.Reader, done <-chan struct{}) {
	defer close(w.events)
	lines := bufio.NewReader(body)
	var last string
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == last { // a screen that does not change
			continue
		}
		last = data
		var event webEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			event.InputStatus.Error = fmt.Sprintf("cannot read %.200q: %v", data, err)
		}
		if len(event.Frame.Data) > 0 {
			img, err := jpeg.Decode(bytes.NewReader(event.Frame.Data))
			if err != nil {
				event.InputStatus.Error = fmt.Sprintf("the frame is no picture: %v", err)
			} else {
				pixels := pixelsOf(img)
				event.screen = &pixels
			}
		}
		select {
		case w.events <- event:
		case <-done:
			return
		}
	}
}

// waitFor takes events until one of them is as expected.
func (w *web) waitFor(t *testing.T, what string, limit time.Duration, isExpected func(webEvent) bool) {
	t.Helper()
	start := time.Now()
	timeout := time.After(limit)
	var frame []byte
	fail := func(format string, args ...any) {
		t.Helper()
		if len(frame) > 0 {
			_ = os.WriteFile(filepath.Join(t.ArtifactDir(), "last.jpg"), frame, 0o644)
		}
		fatalf(t, w.logPath, "while waiting for %s: %s", what, fmt.Sprintf(format, args...))
	}
	for {
		select {
		case event, ok := <-w.events:
			if !ok {
				fail("the events have ended")
			}
			if event.StreamID != "" {
				w.streamID = event.StreamID
			}
			if len(event.Frame.Data) > 0 {
				frame = event.Frame.Data
			}
			if stopped := event.StreamStopped; stopped != nil {
				fail("the stream has ended: %+v", *stopped)
			}
			if event.InputStatus.Error != "" {
				fail("%s", event.InputStatus.Error)
			}
			if isExpected(event) {
				t.Logf("%s: %v", what, time.Since(start).Round(100*time.Millisecond))
				return
			}
		case <-timeout:
			fail("nothing within %v", limit)
		}
	}
}

// send passes input on to the app.
func (w *web) send(t *testing.T, inputs ...string) {
	t.Helper()
	var body strings.Builder
	for _, input := range inputs {
		fmt.Fprintf(&body, `{"streamId":%q,"input":%s}`+"\n", w.streamID, input)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, w.url+"/commands", strings.NewReader(body.String()))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: the URL is that of the axe in this test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		answer, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, answer)
	}
}
