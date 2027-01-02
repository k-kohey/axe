package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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

// TestServeShowsThePreview does over HTTP what an AI agent and the page do.
func TestServeShowsThePreview(t *testing.T) {
	env := newEnvironment(t, launchTimeout+4*stepTimeout+4*screenTimeout+stopTimeout)
	s := startServe(t, env)

	file, err := json.Marshal(map[string]string{"file": env.path(hogeView)})
	if err != nil {
		t.Fatal(err)
	}
	p := s.ask(t, http.MethodPost, "previews", string(file), launchTimeout)
	if p.DeviceUdid != env.udid {
		t.Fatalf("the preview is on %s, not on the simulator of --device", p.DeviceUdid)
	}
	s.expectCurrent(t, p, "launch", screen{red, green})
	s.path = "previews/" + p.ID

	env.write(t, version{view: hogeView, color: yellow})
	s.expectCurrent(t, s.preview(t), "edit body", screen{yellow, green})
	env.write(t, version{view: fugaView, color: blue})
	s.expectCurrent(t, s.preview(t), "edit package", screen{yellow, blue})

	env.write(t, version{view: hogeView, color: blue, property: brokenProperty})
	if p := s.preview(t); p.Current || p.Phase != "build_failed" || !strings.Contains(p.Diagnostic, "MissingType") {
		s.fatalf(t, "the code does not compile, but the answer is %+v", p)
	}

	env.writeSource(t, hogeView, inputSource)
	s.expectCurrent(t, s.preview(t), "input", screen{red, green})
	s.send(t, `{"touchDown":{"x":0.5,"y":0.25}}`, `{"touchUp":{"x":0.5,"y":0.25}}`)
	s.waitForFrame(t, "tap", yellow)
	s.send(t, `{"text":{"value":"日本"}}`)
	s.waitForFrame(t, "text", green)
	s.send(t, `{"text":{"value":"\b\b"}}`)
	s.waitForFrame(t, "delete", yellow)
	s.send(t, `{"touchDown":{"x":0.5,"y":0.1}}`, `{"touchMove":{"x":0.5,"y":0.2}}`, `{"touchMove":{"x":0.5,"y":0.3}}`, `{"touchUp":{"x":0.5,"y":0.4}}`)
	s.waitForFrame(t, "drag", color{1, 1, 1})
}

// serve is a running `axe preview serve`.
type serve struct {
	env     environment
	logPath string
	url     string
	path    string // of the preview
}

// servedPreview has the fields of a preview that the test uses.
type servedPreview struct {
	ID, DeviceUdid, Phase, Diagnostic string
	Current                           bool
}

// startServe starts axe with env's simulator.
func startServe(t *testing.T, env environment) *serve {
	t.Helper()
	s := &serve{env: env, logPath: filepath.Join(t.ArtifactDir(), "axe.log")}
	log, err := os.Create(s.logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(env.axe, "preview", "serve", //nolint:gosec // G702: running AXE_E2E_BIN is the point
		"--project", filepath.Join(env.project, "HogeApp.xcodeproj"), "--scheme", "HogeApp",
		"--device", env.udid, "--fresh", "-v")
	cmd.Dir, cmd.Stderr = env.project, log
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := time.AfterFunc(commandTimeout, func() { _ = cmd.Process.Kill() })
	line, readErr := bufio.NewReader(stdout).ReadBytes('\n')
	kill.Stop()

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(exited)
	}()
	t.Cleanup(func() { env.stop(t, cmd, exited) })

	var first struct{ Hello struct{ URL string } }
	if err := json.Unmarshal(line, &first); err != nil || first.Hello.URL == "" {
		s.fatalf(t, "axe does not tell its address, but prints %q (%v)", line, readErr)
	}
	s.url = first.Hello.URL
	return s
}

// preview returns the state of the preview as soon as it shows the code on disk, or cannot.
func (s *serve) preview(t *testing.T) servedPreview {
	t.Helper()
	return s.ask(t, http.MethodGet, s.path, "", stepTimeout)
}

// expectCurrent takes a screenshot at once, because current promises that it shows the code on disk.
func (s *serve) expectCurrent(t *testing.T, p servedPreview, name string, want screen) {
	t.Helper()
	if !p.Current {
		s.fatalf(t, "%s: the preview is not current: %+v", name, p)
	}
	path := filepath.Join(t.ArtifactDir(), strings.ReplaceAll(name, " ", "-")+".png")
	got, err := s.env.screenshot(path)
	if err != nil {
		s.fatalf(t, "%s: %v", name, err)
	}
	if !want.matches(got) {
		s.fatalf(t, "%s: the screen shows %+v, want %+v, see %s", name, got, want, path)
	}
}

// ask returns the preview in the answer, which may take as long as wait.
func (s *serve) ask(t *testing.T, method, path, body string, wait time.Duration) servedPreview {
	t.Helper()
	start := time.Now()
	resp := s.request(t, method, fmt.Sprintf("%s?wait=%d", path, int(wait.Seconds())), body, wait+commandTimeout)
	var p servedPreview
	if err := json.NewDecoder(resp).Decode(&p); err != nil {
		s.fatalf(t, "%s %s: %v", method, path, err)
	}
	t.Logf("%s %s: %v", method, path, time.Since(start).Round(100*time.Millisecond))
	return p
}

// send passes inputs on to the app.
func (s *serve) send(t *testing.T, inputs ...string) {
	t.Helper()
	s.request(t, http.MethodPost, s.path+"/input", `{"inputs":[`+strings.Join(inputs, ",")+`]}`, commandTimeout)
}

// request returns the body of the answer, which has to be complete after limit.
func (s *serve) request(t *testing.T, method, path, body string, limit time.Duration) io.Reader {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: the URL is that of the axe in this test
	if err != nil {
		s.fatalf(t, "%s %s: %v", method, path, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode >= http.StatusBadRequest {
		answer, _ := io.ReadAll(resp.Body)
		s.fatalf(t, "%s %s: status %d: %s", method, path, resp.StatusCode, answer)
	}
	return resp.Body
}

// waitForFrame waits until the upper half of the screen has the color. The keyboard can cover the lower half.
func (s *serve) waitForFrame(t *testing.T, name string, want color) {
	t.Helper()
	path := filepath.Join(t.ArtifactDir(), name+".jpg")
	events := bufio.NewReader(s.request(t, http.MethodGet, "events", "", screenTimeout))
	isFrame := false
	for {
		line, err := events.ReadString('\n')
		if err != nil {
			s.fatalf(t, "%s: no frame with %v above within %v (%v), see %s", name, want, screenTimeout, err, path)
		}
		if event, ok := strings.CutPrefix(line, "event: "); ok {
			isFrame = event == "frame\n"
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || !isFrame {
			continue
		}
		var frame struct{ JPEG []byte }
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			s.fatalf(t, "%s: cannot read %.200q: %v", name, data, err)
		}
		if err := os.WriteFile(path, frame.JPEG, 0o644); err != nil {
			t.Fatal(err)
		}
		picture, err := jpeg.Decode(bytes.NewReader(frame.JPEG))
		if err != nil {
			s.fatalf(t, "%s: the frame is no picture: %v", name, err)
		}
		if want.matches(pixelsOf(picture).hoge) {
			return
		}
	}
}

func (s *serve) fatalf(t *testing.T, format string, args ...any) {
	t.Helper()
	fatalf(t, s.logPath, format, args...)
}
