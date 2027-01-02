package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/webguard"
)

// simulator.html is the page of the VS Code extension, whose media folder links to it: go:embed
// neither follows links nor leaves the module. bridge.js stands in for VS Code.
//
//go:embed simulator.html bridge.js
var assets embed.FS

const (
	maxRequestBytes = 1 << 20
	// commandQueueSize is how many commands may wait. Serve reads none while it ends a stream.
	commandQueueSize = 256
	// userQueueSize is up to where the commands of the pages can fill the queue. The rest is for Write,
	// which starts a stream again at most once before serve reads on: only an event of the current stream
	// makes it do so, and by then serve has read the command that started that one.
	userQueueSize = commandQueueSize - 2
	// inputQueueSize is the same for input. There are things that the user would miss more, such as to
	// choose another file.
	inputQueueSize = commandQueueSize / 2
)

var (
	errUnknownStream = errors.New("this preview has been replaced by another one")
	errBusy          = errors.New("the preview is busy, try again")
	errNoFile        = errors.New("switchFile needs a file")
	errDeviceUDID    = errors.New("the web server does not support deviceUdid, only deviceType and runtime")
	errUnsupported   = errors.New("the web server does not support this command")
)

// server connects web pages with preview.Serve, whose protocol it speaks over HTTP. All pages show the
// same card. The server also decides what extension.ts decides in VS Code, such as when a stream has to
// start again. In the pages, this would happen once per open page.
type server struct {
	sources  sources
	board    *board
	commands chan *pb.Command
	// preferred is what the first card is for. If it names a simulator, every card for this kind of device
	// uses that one.
	preferred platform.DeviceChoice

	mu   sync.Mutex // also for sending to commands
	card card
}

// sources are what the user can choose from in the menus of the page.
type sources struct {
	files   func(context.Context) []file
	devices func(context.Context) ([]platform.AvailableDeviceType, error)
}

// file is a choice in the menu of the page.
type file struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// card is what the page shows. Without a file it only tells the device for the first one.
type card struct {
	StreamID   string `json:"streamId"` // empty without a file
	File       string `json:"file"`
	DeviceType string `json:"deviceType"`
	Runtime    string `json:"runtime"`
	DeviceName string `json:"deviceName"`

	startedWith string // the file that the stream has shown last, or was started for
	failed      bool   // the stream has ended with an error, which the page still shows
}

// newServer returns a server for pages that show no file yet.
func newServer(preferred platform.DeviceChoice, sources sources) *server {
	s := &server{sources: sources, preferred: preferred, board: newBoard(), commands: make(chan *pb.Command, commandQueueSize)}
	s.card = s.card.on(preferred.DeviceType, preferred.Runtime)
	s.showCard()
	return s
}

func (c card) on(deviceType, runtime string) card {
	c.DeviceType, c.Runtime = deviceType, runtime
	// An identifier is like com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro.
	c.DeviceName = strings.ReplaceAll(strings.TrimPrefix(path.Ext(deviceType), "."), "-", " ")
	return c
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handlePage)
	mux.Handle("GET /bridge.js", ownPageOnly(http.FileServerFS(assets)))
	mux.Handle("GET /events", ownPageOnly(http.HandlerFunc(s.handleEvents)))
	mux.Handle("GET /files", ownPageOnly(http.HandlerFunc(s.handleFiles)))
	mux.Handle("GET /devices", ownPageOnly(http.HandlerFunc(s.handleDevices)))
	mux.HandleFunc("POST /commands", s.handleCommands)
	return webguard.RejectWebsites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without frame-ancestors, a website could show the page in a frame and make the user click on it.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; img-src data:; "+
			"script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		// A website that opens the page in a window could otherwise post messages to it.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	}))
}

// ownPageOnly rejects what websites load from here. They cannot read it, but each request makes axe
// search the project or ask simctl. RejectWebsites lets them through, like every GET request.
func ownPageOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none": // no browser, the page, or the address bar
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "requests of other websites are not allowed", http.StatusForbidden)
		}
	})
}

func handlePage(w http.ResponseWriter, _ *http.Request) {
	page, err := assets.ReadFile("simulator.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	head := []byte("<head>")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(bytes.Replace(page, head, []byte(`<head><title>axe Preview</title><script src="bridge.js"></script>`), 1))
}

func (s *server) handleFiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.sources.files(r.Context()))
}

func (s *server) handleDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.sources.devices(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, devices)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// handleEvents sends the messages of the board as server-sent events: those of serve as they are, and
// the card as an event with that name.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	stream := http.NewResponseController(w)
	seen := 0
	for {
		messages, last, changed := s.board.since(seen)
		for _, m := range messages {
			name := ""
			if m.topic == cardTopic {
				name = "event: card\n"
			}
			if _, err := fmt.Fprintf(w, "%sdata: %s\n\n", name, m.data); err != nil {
				return
			}
		}
		if err := stream.Flush(); err != nil {
			return
		}
		seen = last
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}

// handleCommands takes commands as JSON Lines, like the standard input of serve. Input events must
// stay in order, which single requests at the same time would not guarantee. Otherwise the commands have
// nothing to do with each other, so one that fails does not stop the others. The answer is about the
// first failure.
func (s *server) handleCommands(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var commands []*pb.Command
	for line := range bytes.Lines(data) {
		cmd, err := protocol.UnmarshalCommand(line)
		if err != nil {
			http.Error(w, "invalid command: "+err.Error(), http.StatusBadRequest)
			return
		}
		commands = append(commands, cmd)
	}
	var failure error
	for _, cmd := range commands {
		failure = cmp.Or(failure, s.handle(cmd))
	}
	switch {
	case failure == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(failure, errUnknownStream):
		http.Error(w, failure.Error(), http.StatusNotFound)
	case errors.Is(failure, errBusy):
		http.Error(w, failure.Error(), http.StatusServiceUnavailable)
	default:
		http.Error(w, failure.Error(), http.StatusBadRequest)
	}
}

// handle passes a command on to serve, unless its stream has ended. That one starts again if the
// command needs it.
//
// What the user chooses, a file with SwitchFile or a device with AddStream, is for the one card that
// there is, whatever stream ID comes with it. So two pages, or one that does not know the latest ID yet,
// cannot start a second simulator that no page shows, and no choice gets lost. AddStream can leave out
// what stays the same.
func (s *server) handle(cmd *pb.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.card
	switch {
	case cmd.GetAddStream() != nil:
		add := cmd.GetAddStream()
		if add.DeviceUdid != nil { // only --device and the default simulator of the user name one
			return errDeviceUDID
		}
		if add.GetDeviceType() != "" && add.GetRuntime() != "" {
			next = next.on(add.GetDeviceType(), add.GetRuntime())
		}
		next.File = cmp.Or(add.GetFile(), next.File)
		if next.File == "" { // the device is for the first file, which is yet to come
			s.card = next
			s.showCard()
			return nil
		}
		return s.start(next, userQueueSize)

	case cmd.GetSwitchFile() != nil:
		if next.File = cmd.GetSwitchFile().GetFile(); next.File == "" {
			return errNoFile
		}
		if s.card.StreamID == "" || s.card.failed { // serve does not know the stream anymore
			return s.start(next, userQueueSize)
		}
		cmd.StreamId = s.card.StreamID
		if err := s.send(userQueueSize, cmd); err != nil {
			return err
		}
		s.card = next
		s.showCard()
		return nil

	case cmd.GetInput() != nil:
		if cmd.GetStreamId() != s.card.StreamID || s.card.failed {
			return nil // the user has touched what was on the page just before
		}
		return s.send(inputQueueSize, cmd)

	case cmd.GetForceRebuild() != nil, cmd.GetNextPreview() != nil:
		switch {
		case s.card.StreamID == "" || cmd.GetStreamId() != s.card.StreamID:
			return errUnknownStream
		case !s.card.failed:
			return s.send(userQueueSize, cmd)
		case cmd.GetForceRebuild() != nil:
			return s.start(next, userQueueSize)
		}
		return nil // there is no other preview to show
	}
	return errUnsupported
}

// Write takes an event of serve.
func (s *server) Write(line []byte) (int, error) {
	event, err := protocol.UnmarshalEvent(line)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if event.GetStreamId() != s.card.StreamID || event.GetStreamId() == "" || s.card.failed {
		// Of a stream that has been replaced or has ended, or about no stream. A frame that comes late
		// would hide the error on the page.
		slog.Debug("Event not shown on the page", "streamId", event.GetStreamId(), "protocolError", event.GetProtocolError().GetMessage())
		return len(line), nil
	}
	s.card.failed = event.GetStreamStopped() != nil
	switch {
	case event.GetStreamStarted() != nil:
		// What can end the stream from now on, such as that the simulator is gone, is not about a file.
		s.card.startedWith = s.card.File
	// A new stream builds the app again, and reports what is wrong if that does not help.
	case event.GetStreamStatus().GetPhase() == "switch_failed",
		// The error is about a file that the user does not want to see anymore.
		s.card.failed && s.card.File != s.card.startedWith:
		if err := s.start(s.card, commandQueueSize); err != nil {
			return 0, err
		}
		return len(line), nil
	// Something else has taken the default simulator since axe chose it, or it does not boot.
	case event.GetStreamStopped().GetReason() == "resource_error" && s.preferred.IsDefault && s.simulatorFor(s.card) != "":
		slog.Warn("Cannot use the default simulator, using another one like it", "udid", s.preferred.UDID, "err", event.GetStreamStopped().GetMessage())
		s.preferred.UDID = ""
		if err := s.start(s.card, commandQueueSize); err != nil {
			return 0, err
		}
		return len(line), nil
	}
	m := event.ProtoReflect()
	if payload := m.WhichOneof(m.Descriptor().Oneofs().ByName("payload")); payload != nil {
		s.board.post(topic{event.GetStreamId(), payload.JSONName()}, strings.TrimSpace(string(line)))
	}
	return len(line), nil
}

// start shows next in a new stream instead of the current one. The new one has another ID, because the
// old one may still be shutting down. limit is as for send.
func (s *server) start(next card, limit int) error {
	old := s.card
	next.StreamID, next.startedWith, next.failed = rand.Text(), next.File, false
	var commands []*pb.Command
	if old.StreamID != "" && !old.failed {
		commands = append(commands, &pb.Command{StreamId: old.StreamID, Payload: &pb.Command_RemoveStream{RemoveStream: &pb.RemoveStream{}}})
	}
	add := &pb.AddStream{File: next.File, DeviceType: next.DeviceType, Runtime: next.Runtime}
	if udid := s.simulatorFor(next); udid != "" {
		add.DeviceUdid = &udid
	}
	commands = append(commands, &pb.Command{StreamId: next.StreamID, Payload: &pb.Command_AddStream{AddStream: add}})
	if err := s.send(limit, commands...); err != nil {
		return err
	}
	s.card = next
	s.board.forget(old.StreamID)
	s.showCard()
	return nil
}

// simulatorFor returns the UDID of the simulator to use for c, or "" for any one of its kind.
func (s *server) simulatorFor(c card) string {
	if c.DeviceType != s.preferred.DeviceType || c.Runtime != s.preferred.Runtime {
		return ""
	}
	return s.preferred.UDID
}

func (s *server) showCard() {
	data, err := json.Marshal(s.card)
	if err != nil {
		slog.Warn("Cannot describe the preview", "err", err)
		return
	}
	s.board.post(cardTopic, string(data))
}

// send queues all commands or none, and lets them fill the queue up to limit. It never blocks: Serve
// reads no command while it waits for the end of a stream, which in turn can wait for Write.
func (s *server) send(limit int, commands ...*pb.Command) error {
	if len(s.commands)+len(commands) > limit {
		return errBusy
	}
	for _, cmd := range commands {
		s.commands <- cmd // has room, because nothing else sends
	}
	return nil
}

// forwardCommands writes the commands to serve until ctx is done or serve has ended.
func (s *server) forwardCommands(ctx context.Context, w io.Writer) {
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-s.commands:
			data, err := protocol.MarshalCommand(cmd)
			if err != nil {
				slog.Warn("Cannot pass on a command", "err", err)
				continue
			}
			if _, err := w.Write(append(data, '\n')); err != nil {
				return
			}
		}
	}
}
