package web

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

const timeout = 10 * time.Second

// fixture runs the web server. The test plays preview.Serve: it reads commands and writes events.
type fixture struct {
	t        *testing.T
	url      string
	commands chan *pb.Command
	events   *protocol.EventWriter
	stop     context.CancelFunc
	ended    chan error
}

// start shows HogeView.swift in the stream "hoge", as Run does.
func start(t *testing.T) *fixture {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f := &fixture{
		t: t, url: "http://" + listener.Addr().String(), stop: cancel,
		commands: make(chan *pb.Command, 10), ended: make(chan error, 1),
	}
	s := newServer(func(context.Context) []file { return []file{{"/app/HogeView.swift", "HogeView.swift"}} })
	f.events = protocol.NewEventWriter(s)
	if err := s.handle(add("hoge", "/app/HogeView.swift")); err != nil {
		t.Fatal(err)
	}
	go func() {
		f.ended <- serve(ctx, listener, s, func(ctx context.Context, in io.Reader, _ io.Writer) error {
			go protocol.ReadCommands(ctx, in, nil, func(cmd *pb.Command) { f.commands <- cmd })
			<-ctx.Done()
			return nil
		})
	}()
	t.Cleanup(cancel)
	if cmd := f.command(); cmd.GetAddStream().GetFile() != "/app/HogeView.swift" {
		t.Fatalf("first command = %v, want the stream of HogeView", cmd)
	}
	return f
}

func add(streamID, path string) *pb.Command {
	return &pb.Command{StreamId: streamID, Payload: &pb.Command_AddStream{AddStream: &pb.AddStream{
		File: path, DeviceType: "com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro", Runtime: "iOS-27-0",
	}}}
}

// command returns the next command that serve gets.
func (f *fixture) command() *pb.Command {
	f.t.Helper()
	select {
	case cmd := <-f.commands:
		return cmd
	case <-time.After(timeout):
		f.t.Fatal("serve gets no command")
		return nil
	}
}

func (f *fixture) frame(streamID, data string) {
	f.send(&pb.Event{StreamId: streamID, Payload: &pb.Event_Frame{Frame: &pb.Frame{Data: data}}})
}

func (f *fixture) status(streamID, phase string) {
	f.send(&pb.Event{StreamId: streamID, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase}}})
}

func (f *fixture) fail(streamID string) {
	f.send(&pb.Event{StreamId: streamID, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: "build_error"}}})
}

func (f *fixture) send(event *pb.Event) {
	f.t.Helper()
	if err := f.events.Send(event); err != nil {
		f.t.Fatal(err)
	}
}

type response struct {
	status int
	header http.Header
	body   io.Reader
}

func (f *fixture) do(method, path, body string, header http.Header, host string) response {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, f.url+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if header != nil {
		req.Header = header
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the URL is that of the server in this test
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	return response{resp.StatusCode, resp.Header, resp.Body}
}

func (f *fixture) post(body string, want int) {
	f.t.Helper()
	if resp := f.do("POST", "/commands", body, nil, ""); resp.status != want {
		answer, _ := io.ReadAll(resp.body)
		f.t.Errorf("POST %s: status %d, want %d: %s", body, resp.status, want, answer)
	}
}

// page is an open page, which gets events.
type page struct {
	t     *testing.T
	lines chan string
}

func (f *fixture) open() *page {
	f.t.Helper()
	p := &page{f.t, make(chan string, 100)}
	body := f.do("GET", "/events", "", nil, "").body
	go func() {
		defer close(p.lines)
		for scanner := bufio.NewScanner(body); scanner.Scan(); {
			p.lines <- scanner.Text()
		}
	}()
	return p
}

// event returns the name and the data of the next event.
func (p *page) event() (name, data string) {
	p.t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case line, ok := <-p.lines:
			switch {
			case !ok:
				p.t.Fatal("the events have ended")
			case line == "":
				return name, data
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			}
		case <-deadline:
			p.t.Fatal("no event")
		}
	}
}

func (p *page) expect(name string, parts ...string) {
	p.t.Helper()
	gotName, data := p.event()
	if gotName != name {
		p.t.Errorf("event %s: %s, want %s", gotName, data, name)
	}
	for _, part := range parts {
		if !strings.Contains(strings.ReplaceAll(data, " ", ""), strings.ReplaceAll(part, " ", "")) {
			p.t.Errorf("event %s: %s, want it to contain %s", gotName, data, part)
		}
	}
}

func TestPageShowsWhatHappened(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.status("hoge", "building")
	f.status("hoge", "running")
	f.frame("hoge", "b2xk")
	f.frame("hoge", "bmV3")
	f.frame("unknown", "bmV3")

	// The second page is a reload, or another window.
	for range 2 {
		p := f.open()
		p.expect("cards", `"streamId":"hoge"`, `"file":"/app/HogeView.swift"`, `"deviceName":"iPhone 17 Pro"`)
		p.expect("streamStatus", `"phase":"running"`) // not "building", which is over
		p.expect("frame", `"data":"bmV3"`)
	}
}

func TestPageGetsEventsAsTheyHappen(t *testing.T) {
	t.Parallel()
	f := start(t)
	first, second := f.open(), f.open()
	for _, p := range []*page{first, second} {
		p.expect("cards")
	}
	for _, data := range []string{"YQ==", "Yg=="} {
		f.frame("hoge", data)
		first.expect("frame", data)
		second.expect("frame", data)
	}
	f.stop()
	select {
	case err := <-f.ended:
		if err != nil {
			t.Errorf("serve() = %v", err)
		}
	case <-time.After(timeout):
		t.Error("an open page keeps the server from ending")
	}
}

func TestCommandsReachServeInOrder(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.post(`{"streamId":"hoge","input":{"touchDown":{"x":0.1,"y":0.2}}}`+"\n"+`{"streamId":"hoge","input":{"touchUp":{"x":0.1,"y":0.2}}}`, http.StatusNoContent)
	f.post(`{"streamId":"hoge","nextPreview":{}}`, http.StatusNoContent)
	if down := f.command().GetInput().GetTouchDown(); down.GetX() != 0.1 || down.GetY() != 0.2 {
		t.Errorf("first command: touch down %v", down)
	}
	if f.command().GetInput().GetTouchUp() == nil {
		t.Error("the second command is no touch up")
	}
	if f.command().GetNextPreview() == nil {
		t.Error("the third command does not ask for the next preview")
	}

	f.post("hello", http.StatusBadRequest)
	f.post(`{"streamId":"unknown","nextPreview":{}}`, http.StatusNotFound)
	f.post(strings.Repeat(" ", maxRequestBytes+1), http.StatusBadRequest)
}

// A failed stream is gone in serve, and it does not follow the source anymore.
func TestFailedStreamStartsAgain(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ command, file string }{
		"rebuild":      {`{"streamId":"hoge","forceRebuild":{}}`, "/app/HogeView.swift"},
		"another file": {`{"streamId":"hoge","switchFile":{"file":"/app/FugaView.swift"}}`, "/app/FugaView.swift"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := start(t)
			f.fail("hoge")
			p := f.open()
			p.expect("cards", `"hoge"`)
			p.expect("streamStopped", `"build_error"`)
			f.post(`{"streamId":"hoge","nextPreview":{}}`, http.StatusNoContent) // has no effect

			f.post(tt.command, http.StatusNoContent)
			cmd := f.command()
			if cmd.GetAddStream().GetFile() != tt.file || cmd.GetAddStream().GetRuntime() != "iOS-27-0" || cmd.GetStreamId() == "hoge" {
				t.Errorf("command = %v, want a new stream for %s", cmd, tt.file)
			}
			for {
				if name, data := p.event(); name != "cards" {
					t.Errorf("event %s: %s, want the new card", name, data)
				} else if strings.Contains(data, cmd.GetStreamId()) {
					break
				}
			}
		})
	}
}

func TestSwitchFile(t *testing.T) {
	t.Parallel()
	f := start(t)
	p := f.open()
	p.expect("cards", "HogeView.swift")
	f.post(`{"streamId":"hoge","switchFile":{"file":"/app/FugaView.swift"}}`, http.StatusNoContent)
	p.expect("cards", `"streamId":"hoge"`, "FugaView.swift")
	if cmd := f.command(); cmd.GetSwitchFile().GetFile() != "/app/FugaView.swift" {
		t.Errorf("command = %v", cmd)
	}

	// The app that runs cannot show the file. A new build may help.
	f.status("hoge", "switch_failed")
	if cmd := f.command(); cmd.GetStreamId() != "hoge" || cmd.GetRemoveStream() == nil {
		t.Errorf("command = %v, want the end of the stream", cmd)
	}
	if cmd := f.command(); cmd.GetAddStream().GetFile() != "/app/FugaView.swift" {
		t.Errorf("command = %v, want a new stream", cmd)
	}
}

func TestPage(t *testing.T) {
	t.Parallel()
	f := start(t)
	for path, want := range map[string]string{
		"/":          `<head><title>axe Preview</title><script src="bridge.js"></script>`,
		"/bridge.js": "window.acquireVsCodeApi",
		"/files":     `[{"path":"/app/HogeView.swift","name":"HogeView.swift"}]`,
	} {
		resp := f.do("GET", path, "", nil, "")
		body, err := io.ReadAll(resp.body)
		if err != nil || resp.status != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("GET %s: status %d, %v, want it to contain %s", path, resp.status, err, want)
		}
		if policy := resp.header.Get("Content-Security-Policy"); !strings.Contains(policy, "frame-ancestors 'none'") {
			t.Errorf("GET %s: policy %q lets websites show the page in a frame", path, policy)
		}
	}
}

// The cases are those of RejectWebsites. This shows that every path is behind it.
func TestWebsitesAreRejected(t *testing.T) {
	t.Parallel()
	f := start(t)
	website := http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}
	if resp := f.do("POST", "/commands", `{"streamId":"hoge","nextPreview":{}}`, website, ""); resp.status != http.StatusForbidden {
		t.Errorf("command of a website: status %d", resp.status)
	}
	for _, path := range []string{"/", "/bridge.js", "/events", "/files"} {
		if resp := f.do("GET", path, "", nil, "evil.example"); resp.status != http.StatusForbidden {
			t.Errorf("GET %s with DNS rebinding: status %d", path, resp.status)
		}
	}
	select {
	case cmd := <-f.commands:
		t.Errorf("serve got %v", cmd)
	default:
	}
}

func TestServeEndsWithTheWebServer(t *testing.T) {
	t.Parallel()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	err = serve(t.Context(), listener, newServer(nil), func(ctx context.Context, _ io.Reader, _ io.Writer) error {
		<-ctx.Done()
		return nil
	})
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("serve() = %v, want why nobody can open the page", err)
	}
}
