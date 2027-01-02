package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

const timeout = 10 * time.Second

const (
	hogeFile = "/app/HogeView.swift"
	fugaFile = "/app/FugaView.swift"
)

// fixture runs the web server. The test plays preview.Serve: it reads commands and writes events.
type fixture struct {
	t        *testing.T
	url      string
	id       string // of the stream
	server   *server
	devices  func() ([]platform.AvailableDeviceType, error)
	commands chan *pb.Command
	events   *protocol.EventWriter
	stop     context.CancelFunc
	ended    chan error
}

// start shows HogeView.swift, as Run does.
func start(t *testing.T) *fixture {
	t.Helper()
	f := startEmpty(t)
	if err := f.server.handle(addStream(hogeFile)); err != nil {
		t.Fatal(err)
	}
	f.expectNewStream(hogeFile)
	return f
}

// startEmpty shows no file yet.
func startEmpty(t *testing.T) *fixture {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f := &fixture{
		t: t, url: "http://" + listener.Addr().String(), stop: cancel,
		commands: make(chan *pb.Command, 10), ended: make(chan error, 1),
		devices: func() ([]platform.AvailableDeviceType, error) { return nil, nil },
	}
	f.server = newServer(platform.DeviceChoice{DeviceType: "com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro", Runtime: "iOS-27-0"}, sources{
		files:   func(context.Context) []file { return []file{{hogeFile, "HogeView.swift"}} },
		devices: func(context.Context) ([]platform.AvailableDeviceType, error) { return f.devices() },
	})
	f.events = protocol.NewEventWriter(f.server)
	go func() {
		f.ended <- serve(ctx, listener, f.server, func(ctx context.Context, in io.Reader, _ io.Writer) error {
			go protocol.ReadCommands(ctx, in, nil, func(cmd *pb.Command) { f.commands <- cmd })
			<-ctx.Done()
			return nil
		})
	}()
	t.Cleanup(cancel)
	return f
}

func addStream(path string) *pb.Command {
	return &pb.Command{Payload: &pb.Command_AddStream{AddStream: &pb.AddStream{File: path}}}
}

// expectNewStream takes the command that starts a stream for the file on the first device.
func (f *fixture) expectNewStream(path string) {
	f.t.Helper()
	cmd := f.command()
	add := cmd.GetAddStream()
	if add.GetFile() != path || !strings.HasSuffix(add.GetDeviceType(), ".iPhone-17-Pro") || add.GetRuntime() != "iOS-27-0" {
		f.t.Errorf("command = %v, want a new stream for %s", cmd, path)
	}
	if cmd.GetStreamId() == "" || cmd.GetStreamId() == f.id {
		f.t.Errorf("stream ID = %q, want another one than %q", cmd.GetStreamId(), f.id)
	}
	f.id = cmd.GetStreamId()
}

// expectEnd takes the command that ends the stream.
func (f *fixture) expectEnd() {
	f.t.Helper()
	if cmd := f.command(); cmd.GetStreamId() != f.id || cmd.GetRemoveStream() == nil {
		f.t.Errorf("command = %v, want the end of stream %s", cmd, f.id)
	}
}

func (f *fixture) expectNoCommand() {
	f.t.Helper()
	select {
	case cmd := <-f.commands:
		f.t.Errorf("serve got %v", cmd)
	case <-time.After(20 * time.Millisecond):
	}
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

func (f *fixture) frame(data string) {
	f.send(&pb.Event{StreamId: f.id, Payload: &pb.Event_Frame{Frame: &pb.Frame{Data: data}}})
}

func (f *fixture) status(phase, diagnostic string) {
	f.send(&pb.Event{StreamId: f.id, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase, Diagnostic: diagnostic}}})
}

func (f *fixture) fail() {
	f.send(&pb.Event{StreamId: f.id, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: "build_error"}}})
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

// post sends commands, in which ID stands for that of the stream.
func (f *fixture) post(body string, want int) {
	f.t.Helper()
	body = strings.ReplaceAll(body, "ID", f.id)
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
		scanner := bufio.NewScanner(body)
		for scanner.Buffer(nil, 1<<20); scanner.Scan(); { // what the compiler says can be long
			p.lines <- scanner.Text()
		}
	}()
	return p
}

// event returns what the next event is about, and its data.
func (p *page) event() (kind, data string) {
	p.t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case line, ok := <-p.lines:
			switch {
			case !ok:
				p.t.Fatal("the events have ended")
			case line == "" && kind == "":
				// The browser does not know the events of serve by name. They tell themselves what they are.
				fields := map[string]any{}
				if err := json.Unmarshal([]byte(data), &fields); err != nil {
					p.t.Fatalf("%s: %v", data, err)
				}
				delete(fields, "streamId")
				return strings.Join(slices.Collect(maps.Keys(fields)), ","), data
			case line == "":
				return kind, data
			case strings.HasPrefix(line, "event: "):
				kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			}
		case <-deadline:
			p.t.Fatal("no event")
		}
	}
}

func (p *page) expect(kind string, parts ...string) {
	p.t.Helper()
	gotKind, data := p.event()
	if gotKind != kind {
		p.t.Errorf("event %s: %s, want %s", gotKind, data, kind)
	}
	for _, part := range parts {
		if !strings.Contains(strings.ReplaceAll(data, " ", ""), strings.ReplaceAll(part, " ", "")) {
			p.t.Errorf("event %s: %s, want it to contain %s", gotKind, data, part)
		}
	}
}

func TestPageShowsWhatHappened(t *testing.T) {
	t.Parallel()
	f := start(t)
	long := strings.Repeat("error: no such module\n", 3000)
	f.status("building", "")
	f.status("build_failed", long)
	f.frame("b2xk")
	f.frame("bmV3")
	f.send(&pb.Event{StreamId: f.id, Payload: &pb.Event_InputStatus{InputStatus: &pb.InputStatus{Error: "no text field"}}})
	f.send(&pb.Event{StreamId: "unknown", Payload: &pb.Event_Frame{Frame: &pb.Frame{Data: "bmV3"}}})

	// The second page is a reload, or another window.
	for range 2 {
		p := f.open()
		p.expect("card", `"streamId":"`+f.id+`"`, `"file":"`+hogeFile+`"`, `"deviceName":"iPhone 17 Pro"`)
		p.expect("streamStatus", `"phase":"build_failed"`, "no such module") // not "building", which is over
		p.expect("frame", `"data":"bmV3"`)
		p.expect("inputStatus", "no text field")
	}
}

func TestPageGetsEventsAsTheyHappen(t *testing.T) {
	t.Parallel()
	f := start(t)
	first, second := f.open(), f.open()
	for _, p := range []*page{first, second} {
		p.expect("card")
	}
	for _, data := range []string{"YQ==", "Yg=="} {
		f.frame(data)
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
	f.post(`{"streamId":"ID","input":{"touchDown":{"x":0.1,"y":0.2}}}`+"\n"+`{"streamId":"ID","input":{"touchUp":{"x":0.1,"y":0.2}}}`, http.StatusNoContent)
	f.post(`{"streamId":"ID","nextPreview":{}}`, http.StatusNoContent)
	f.post(`{"streamId":"ID","forceRebuild":{}}`, http.StatusNoContent)
	if down := f.command().GetInput().GetTouchDown(); down.GetX() != 0.1 || down.GetY() != 0.2 {
		t.Errorf("first command: touch down %v", down)
	}
	if f.command().GetInput().GetTouchUp() == nil {
		t.Error("the second command is no touch up")
	}
	if f.command().GetNextPreview() == nil {
		t.Error("the third command does not ask for the next preview")
	}
	if f.command().GetForceRebuild() == nil {
		t.Error("the fourth command does not ask for a new build")
	}
}

func TestCommandsThatDoNotReachServe(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.post("hello", http.StatusBadRequest)
	f.post(strings.Repeat(" ", maxRequestBytes+1), http.StatusBadRequest)
	f.post(`{"streamId":"unknown","nextPreview":{}}`, http.StatusNotFound)
	f.post(`{"nextPreview":{}}`, http.StatusNotFound)
	f.post(`{"streamId":"ID","removeStream":{}}`, http.StatusBadRequest) // would leave a card without a stream
	f.post(`{"streamId":"ID","switchFile":{}}`, http.StatusBadRequest)
	f.post(`{"addStream":{"deviceUdid":"UDID"}}`, http.StatusBadRequest)
	f.expectNoCommand()

	// What comes together has nothing else in common.
	f.post(`{"streamId":"unknown","nextPreview":{}}`+"\n"+`{"streamId":"unknown","input":{"touchUp":{}}}`+"\n"+`{"streamId":"ID","nextPreview":{}}`, http.StatusNotFound)
	if cmd := f.command(); cmd.GetNextPreview() == nil {
		t.Errorf("command = %v, want the one for the stream", cmd)
	}
	f.post(`{"streamId":"unknown","input":{"touchUp":{}}}`, http.StatusNoContent) // of a card that is gone
	f.expectNoCommand()
}

// The user chooses a file on the page.
func TestStartWithoutAFile(t *testing.T) {
	t.Parallel()
	f := startEmpty(t)
	p := f.open()
	p.expect("card", `"streamId":""`, `"file":""`, `"deviceName":"iPhone 17 Pro"`)
	f.post(`{"nextPreview":{}}`, http.StatusNotFound)
	f.post(`{"switchFile":{"file":"/app/HogeView.swift"}}`, http.StatusNoContent)
	f.expectNewStream(hogeFile)
	p.expect("card", f.id, hogeFile)
}

func TestChooseTheDeviceBeforeTheFile(t *testing.T) {
	t.Parallel()
	f := startEmpty(t)
	f.post(`{"addStream":{"deviceType":"SimDeviceType.iPad-mini","runtime":"iOS-26-0"}}`, http.StatusNoContent)
	f.expectNoCommand()
	f.open().expect("card", `"streamId":""`, `"deviceName":"iPad mini"`)
	f.post(`{"switchFile":{"file":"/app/HogeView.swift"}}`, http.StatusNoContent)
	if add := f.command().GetAddStream(); add.GetFile() != hogeFile || add.GetDeviceType() != "SimDeviceType.iPad-mini" || add.GetRuntime() != "iOS-26-0" {
		t.Errorf("stream = %v, want the file on the iPad", add)
	}
}

// --device and the default simulator are single ones, which can have the login of the user. The page only
// knows kinds of devices.
func TestUsesTheSimulatorOfTheUser(t *testing.T) {
	t.Parallel()
	f := startEmpty(t)
	f.server.preferred.UDID = "UDID"
	const iPhone = `"deviceType":"com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro"`
	for _, tt := range []struct{ choice, want string }{
		{`{"switchFile":{"file":"/app/HogeView.swift"}}`, "UDID"},
		{`{"addStream":{"deviceType":"SimDeviceType.iPad-mini","runtime":"iOS-27-0"}}`, ""},
		{`{"addStream":{` + iPhone + `,"runtime":"iOS-26-0"}}`, ""},
		{`{"addStream":{` + iPhone + `,"runtime":"iOS-27-0"}}`, "UDID"}, // back again
	} {
		f.post(tt.choice, http.StatusNoContent)
		cmd := f.command()
		if cmd.GetRemoveStream() != nil {
			cmd = f.command()
		}
		if got := cmd.GetAddStream().GetDeviceUdid(); got != tt.want {
			t.Errorf("after %s: simulator %q, want %q", tt.choice, got, tt.want)
		}
	}
}

// The default simulator can be in use by the time that the user chooses a file. Then another one like it
// is as good, unlike for --device.
func TestDefaultSimulatorIsInUse(t *testing.T) {
	t.Parallel()
	for _, isDefault := range []bool{true, false} {
		t.Run(fmt.Sprintf("default %v", isDefault), func(t *testing.T) {
			t.Parallel()
			f := startEmpty(t)
			f.server.preferred.UDID, f.server.preferred.IsDefault = "UDID", isDefault
			f.post(`{"switchFile":{"file":"/app/HogeView.swift"}}`, http.StatusNoContent)
			f.expectNewStream(hogeFile)
			p := f.open()
			p.expect("card", f.id)
			file := hogeFile
			if isDefault { // the user is quick
				file = fugaFile
				f.post(`{"switchFile":{"file":"/app/FugaView.swift"}}`, http.StatusNoContent)
				if f.command().GetSwitchFile().GetFile() != file {
					t.Error("serve does not get the other file")
				}
				p.expect("card", f.id, file)
			}
			inUse := &pb.Event{StreamId: f.id, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: "device_unavailable", Message: "in use"}}}
			f.send(inUse)
			if !isDefault {
				p.expect("streamStopped", "in use")
				f.expectNoCommand()
				return
			}
			cmd := f.command()
			if add := cmd.GetAddStream(); add.GetFile() != file || add.DeviceUdid != nil || !strings.HasSuffix(add.GetDeviceType(), ".iPhone-17-Pro") {
				t.Errorf("command = %v, want another simulator of the same kind", cmd)
			}
			// If that one does not work either, the page tells why.
			inUse.StreamId = cmd.GetStreamId()
			p.expect("card", cmd.GetStreamId())
			f.send(inUse)
			p.expect("streamStopped", "in use")
			f.expectNoCommand()
		})
	}
}

// The page does not know the new ID yet when the user is quick.
func TestChooseFileAndDeviceAtOnce(t *testing.T) {
	t.Parallel()
	const (
		chooseFile   = `{"streamId":"ID","switchFile":{"file":"/app/FugaView.swift"}}`
		chooseDevice = `{"addStream":{"deviceType":"SimDeviceType.iPad-mini","runtime":"iOS-26-0"}}`
	)
	for name, body := range map[string]string{
		"file first":   chooseFile + "\n" + chooseDevice,
		"device first": chooseDevice + "\n" + chooseFile,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := start(t)
			f.post(body, http.StatusNoContent)
			f.open().expect("card", fugaFile, `"deviceName":"iPad mini"`)
			// The last stream is the one that the user sees.
			var last, file string
			for range 3 {
				cmd := f.command()
				switch {
				case cmd.GetAddStream() != nil:
					last, file = cmd.GetStreamId(), cmd.GetAddStream().GetFile()
				case cmd.GetSwitchFile() != nil && cmd.GetStreamId() == last:
					file = cmd.GetSwitchFile().GetFile()
				}
			}
			if last == "" || last == f.id || file != fugaFile {
				t.Errorf("stream %q shows %q, want another stream than %q with %s", last, file, f.id, fugaFile)
			}
		})
	}
}

// Another device needs another simulator. There is only one stream, whatever ID the page gives.
func TestAddStreamReplacesTheStream(t *testing.T) {
	t.Parallel()
	f := start(t)
	p := f.open()
	p.expect("card", f.id)
	f.post(`{"streamId":"of the page","addStream":{"file":"/app/FugaView.swift","deviceType":"SimDeviceType.iPad-mini","runtime":"iOS-26-0"}}`, http.StatusNoContent)
	f.expectEnd()
	old := f.id
	cmd := f.command()
	f.id = cmd.GetStreamId()
	if add := cmd.GetAddStream(); add.GetFile() != fugaFile || add.GetDeviceType() != "SimDeviceType.iPad-mini" || add.GetRuntime() != "iOS-26-0" {
		t.Errorf("command = %v, want the other device", cmd)
	}
	p.expect("card", f.id, fugaFile, `"deviceName":"iPad mini"`)

	// What still comes from the old stream is not about this card.
	f.send(&pb.Event{StreamId: old, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: "removed"}}})
	f.frame("bmV3")
	p.expect("frame", f.id)
}

// A failed stream is gone in serve, and it does not follow the source anymore.
func TestFailedStreamStartsAgain(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ command, file string }{
		"rebuild":        {`{"streamId":"ID","forceRebuild":{}}`, hogeFile},
		"another file":   {`{"streamId":"ID","switchFile":{"file":"/app/FugaView.swift"}}`, fugaFile},
		"another device": {`{"addStream":{"file":"/app/HogeView.swift"}}`, hogeFile},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := start(t)
			f.fail()
			f.frame("bGF0ZQ==") // was already on its way, and must not hide the error
			p := f.open()
			p.expect("card", f.id)
			p.expect("streamStopped", `"build_error"`)
			f.post(`{"streamId":"ID","nextPreview":{}}`, http.StatusNoContent) // has no effect

			f.post(tt.command, http.StatusNoContent)
			f.expectNewStream(tt.file)
			p.expect("card", f.id, tt.file)
		})
	}
}

func TestSwitchFile(t *testing.T) {
	t.Parallel()
	f := start(t)
	p := f.open()
	p.expect("card", hogeFile)
	f.post(`{"streamId":"ID","switchFile":{"file":"/app/FugaView.swift"}}`, http.StatusNoContent)
	p.expect("card", f.id, fugaFile)
	if cmd := f.command(); cmd.GetSwitchFile().GetFile() != fugaFile {
		t.Errorf("command = %v", cmd)
	}

	// The app that runs cannot show the file. A new build may help.
	f.status("switch_failed", "")
	f.expectEnd()
	f.expectNewStream(fugaFile)
	p.expect("card", f.id)
}

// The app shows the other file by now, so the end is not about the first one.
func TestStreamEndsAfterASwitch(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.post(`{"streamId":"ID","switchFile":{"file":"/app/FugaView.swift"}}`, http.StatusNoContent)
	f.command()
	f.send(&pb.Event{StreamId: f.id, Payload: &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{PreviewCount: 1}}})
	f.fail()
	f.expectNoCommand()
	p := f.open()
	p.expect("card", f.id, fugaFile)
	p.expect("streamStarted")
	p.expect("streamStopped")
}

// The user has chosen another file while the first one was built, which then failed.
func TestSwitchFileWhileTheStreamStarts(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.post(`{"streamId":"ID","switchFile":{"file":"/app/FugaView.swift"}}`, http.StatusNoContent)
	f.command()
	f.fail()
	f.expectNewStream(fugaFile) // without the end of the old one, which is gone

	f.fail() // it was not about the other file
	f.expectNoCommand()
	p := f.open()
	p.expect("card", f.id)
	p.expect("streamStopped")
}

// Serve reads nothing while it ends a stream. The page must not show what it will never get.
func TestBusyServe(t *testing.T) {
	t.Parallel()
	s := newServer(platform.DeviceChoice{}, sources{})
	if err := s.handle(addStream(hogeFile)); err != nil {
		t.Fatal(err)
	}
	id := s.card.StreamID
	input := &pb.Command{StreamId: id, Payload: &pb.Command_Input{Input: &pb.Input{}}}
	next := &pb.Command{StreamId: id, Payload: &pb.Command_NextPreview{NextPreview: &pb.NextPreview{}}}
	fill := func(cmd *pb.Command) {
		t.Helper()
		for range commandQueueSize + 1 {
			if err := s.handle(cmd); err != nil {
				if !errors.Is(err, errBusy) {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatal("the queue has no end")
	}
	fill(input)
	if err := s.handle(next); err != nil {
		t.Errorf("touches take the place of other commands: %v", err)
	}
	for len(s.commands) < userQueueSize-1 {
		if err := s.handle(next); err != nil {
			t.Fatal(err)
		}
	}
	before := len(s.commands)
	if err := s.handle(addStream(fugaFile)); !errors.Is(err, errBusy) {
		t.Errorf("error = %v, want that it is busy", err) // needs two places
	}
	if s.card.File != hogeFile || s.card.StreamID != id || len(s.commands) != before {
		t.Errorf("card = %+v with %d new commands, want no change", s.card, len(s.commands)-before)
	}

	// The server itself can still start the stream again. Otherwise the page would show another file than
	// the app does.
	fill(next)
	events := protocol.NewEventWriter(s)
	if err := events.Send(&pb.Event{StreamId: id, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: "switch_failed"}}}); err != nil {
		t.Error(err)
	}
	if s.card.StreamID == id || len(s.commands) != commandQueueSize {
		t.Errorf("card = %+v with %d commands, want a new stream", s.card, len(s.commands))
	}
}

func TestPage(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.devices = func() ([]platform.AvailableDeviceType, error) {
		return []platform.AvailableDeviceType{{Identifier: "iPhone"}}, nil
	}
	for path, want := range map[string]string{
		"/":          `<head><title>axe Preview</title><script src="bridge.js"></script>`,
		"/bridge.js": "window.acquireVsCodeApi",
		"/files":     `[{"path":"/app/HogeView.swift","name":"HogeView.swift"}]`,
		"/devices":   `"identifier":"iPhone"`,
	} {
		resp := f.do("GET", path, "", nil, "")
		body, err := io.ReadAll(resp.body)
		if err != nil || resp.status != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("GET %s: status %d, %v, want it to contain %s", path, resp.status, err, want)
		}
		if policy := resp.header.Get("Content-Security-Policy"); !strings.Contains(policy, "frame-ancestors 'none'") {
			t.Errorf("GET %s: policy %q lets websites show the page in a frame", path, policy)
		}
		if policy := resp.header.Get("Cross-Origin-Opener-Policy"); policy != "same-origin" {
			t.Errorf("GET %s: policy %q lets websites post messages to the page", path, policy)
		}
	}

	f.devices = func() ([]platform.AvailableDeviceType, error) { return nil, errors.New("simctl is not there") }
	resp := f.do("GET", "/devices", "", nil, "")
	if body, _ := io.ReadAll(resp.body); resp.status != http.StatusInternalServerError || !strings.Contains(string(body), "simctl") {
		t.Errorf("without simctl: status %d, %s", resp.status, body)
	}
}

func TestIOSDevices(t *testing.T) {
	t.Parallel()
	runtime := func(name string) platform.AvailableRuntime {
		return platform.AvailableRuntime{Identifier: "com.apple.CoreSimulator.SimRuntime." + name, Name: name}
	}
	device := func(name string, runtimes ...platform.AvailableRuntime) platform.AvailableDeviceType {
		return platform.AvailableDeviceType{Identifier: name, Name: name, Runtimes: runtimes}
	}
	got := iOSDevices([]platform.AvailableDeviceType{
		device("iPhone", runtime("iOS-18-0"), runtime("iOS-26-0")), device("Watch", runtime("watchOS-26-0")), device("old"),
		device("both", runtime("tvOS-26-0"), runtime("iOS-26-0")),
	})
	want := []platform.AvailableDeviceType{device("iPhone", runtime("iOS-18-0"), runtime("iOS-26-0")), device("both", runtime("iOS-26-0"))}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("iOSDevices() = %v, want %v", got, want)
	}
	if got, err := json.Marshal(iOSDevices(nil)); err != nil || string(got) != "[]" {
		t.Errorf("without devices: %s, %v, want a list for the page", got, err)
	}
}

// The cases are those of RejectWebsites. This shows that every path is behind it.
func TestWebsitesAreRejected(t *testing.T) {
	t.Parallel()
	f := start(t)
	website := http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}
	if resp := f.do("POST", "/commands", `{"streamId":"`+f.id+`","nextPreview":{}}`, website, ""); resp.status != http.StatusForbidden {
		t.Errorf("command of a website: status %d", resp.status)
	}
	// Websites cannot read the answers, but each of these requests keeps axe busy.
	for _, path := range []string{"/bridge.js", "/events", "/files", "/devices"} {
		for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-site": http.StatusForbidden, "same-origin": http.StatusOK, "none": http.StatusOK} {
			if resp := f.do("GET", path, "", http.Header{"Sec-Fetch-Site": {site}}, ""); resp.status != want {
				t.Errorf("GET %s from %s: status %d, want %d", path, site, resp.status, want)
			}
		}
	}
	if resp := f.do("GET", "/", "", http.Header{"Sec-Fetch-Site": {"cross-site"}}, ""); resp.status != http.StatusOK {
		t.Errorf("link to the page: status %d", resp.status)
	}
	for _, path := range []string{"/", "/bridge.js", "/events", "/files", "/devices"} {
		if resp := f.do("GET", path, "", nil, "evil.example"); resp.status != http.StatusForbidden {
			t.Errorf("GET %s with DNS rebinding: status %d", path, resp.status)
		}
	}
	f.expectNoCommand()
}

func TestServeEndsWithTheWebServer(t *testing.T) {
	t.Parallel()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	err = serve(t.Context(), listener, newServer(platform.DeviceChoice{}, sources{}), func(ctx context.Context, _ io.Reader, _ io.Writer) error {
		<-ctx.Done()
		return nil
	})
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("serve() = %v, want why nobody can open the page", err)
	}
}
