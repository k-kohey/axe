package web

import (
	"bytes"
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
	"slices"
	"strings"
	"sync"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/simulatorserver"
	"google.golang.org/protobuf/proto"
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
)

var (
	errUnknownStream = errors.New("there is no stream with this ID")
	errBusy          = errors.New("too many commands are waiting")
)

// server connects web pages with preview.Serve, whose protocol it speaks over HTTP. It also decides
// what extension.ts decides in VS Code, such as when a stream has to start again. In the pages, this
// would happen once per open page.
type server struct {
	board    *board
	files    func(context.Context) []file
	commands chan *pb.Command

	mu    sync.Mutex
	cards []*card
}

// card is a stream on the page.
type card struct {
	StreamID   string `json:"streamId"`
	File       string `json:"file"`
	DeviceName string `json:"deviceName"`

	add    *pb.AddStream
	failed bool // the stream has ended with an error, which the page still shows
}

// file is a choice in the menu of the page.
type file struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

func newServer(files func(context.Context) []file) *server {
	s := &server{board: newBoard(), files: files, commands: make(chan *pb.Command, commandQueueSize)}
	s.showCards()
	return s
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handlePage)
	mux.Handle("GET /bridge.js", http.FileServerFS(assets))
	mux.HandleFunc("GET /events", s.handleEvents)
	mux.HandleFunc("GET /files", s.handleFiles)
	mux.HandleFunc("POST /commands", s.handleCommands)
	return simulatorserver.RejectWebsites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without frame-ancestors, a website could show the page in a frame and make the user click on it.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; img-src data:; "+
			"script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	}))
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
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.files(r.Context()))
}

// handleEvents sends the messages of the board as server-sent events, named after their topic.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	stream := http.NewResponseController(w)
	seen := 0
	for {
		messages, last, changed := s.board.since(seen)
		for _, m := range messages {
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.kind, m.data); err != nil {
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
// stay in order, which single requests at the same time would not guarantee.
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
	for _, cmd := range commands {
		switch err := s.handle(cmd); {
		case errors.Is(err, errUnknownStream):
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handle passes a command on to serve, unless its stream has ended. That one starts again if the
// command needs it.
func (s *server) handle(cmd *pb.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if add := cmd.GetAddStream(); add != nil {
		s.cards = append(s.cards, &card{
			StreamID:   cmd.GetStreamId(),
			File:       add.GetFile(),
			DeviceName: deviceName(add.GetDeviceType()),
			add:        proto.CloneOf(add),
		})
		s.showCards()
		return s.send(cmd)
	}

	c := s.find(cmd.GetStreamId())
	if c == nil {
		return errUnknownStream
	}
	switch {
	case cmd.GetRemoveStream() != nil:
		s.cards = slices.DeleteFunc(s.cards, func(other *card) bool { return other == c })
		s.board.forget(c.StreamID)
		s.showCards()
	case cmd.GetSwitchFile() != nil:
		c.File = cmd.GetSwitchFile().GetFile()
		c.add.File = c.File
		s.showCards()
		if c.failed {
			return s.restart(c)
		}
	case cmd.GetForceRebuild() != nil && c.failed:
		return s.restart(c)
	}
	if c.failed {
		return nil // serve does not know the stream anymore
	}
	return s.send(cmd)
}

// Write takes an event of serve.
func (s *server) Write(line []byte) (int, error) {
	event, err := protocol.UnmarshalEvent(line)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	c := s.find(event.GetStreamId())
	if c == nil {
		// Of a stream that has been removed, or about no stream. The pages need neither.
		slog.Debug("Event without a card", "streamId", event.GetStreamId(), "protocolError", event.GetProtocolError().GetMessage())
		return len(line), nil
	}
	if event.GetStreamStatus().GetPhase() == "switch_failed" {
		// A new stream builds the app again, and reports what is wrong if that does not help.
		if err := s.restart(c); err != nil {
			slog.Warn("Cannot start the stream again", "err", err)
		}
		return len(line), nil
	}
	if event.GetStreamStopped() != nil {
		c.failed = true
	}
	m := event.ProtoReflect()
	payload := m.WhichOneof(m.Descriptor().Oneofs().ByName("payload"))
	if payload == nil {
		return len(line), nil
	}
	s.board.post(topic{c.StreamID, payload.JSONName()}, strings.TrimSpace(string(line)))
	return len(line), nil
}

// restart replaces the stream of a card. The new one has another ID, because the old one may still be
// shutting down.
func (s *server) restart(c *card) error {
	old, failed := c.StreamID, c.failed
	c.StreamID, c.failed = rand.Text(), false
	s.board.forget(old)
	s.showCards()
	if !failed {
		if err := s.send(&pb.Command{StreamId: old, Payload: &pb.Command_RemoveStream{RemoveStream: &pb.RemoveStream{}}}); err != nil {
			return err
		}
	}
	return s.send(&pb.Command{StreamId: c.StreamID, Payload: &pb.Command_AddStream{AddStream: proto.CloneOf(c.add)}})
}

func (s *server) find(streamID string) *card {
	for _, c := range s.cards {
		if c.StreamID == streamID {
			return c
		}
	}
	return nil
}

func (s *server) showCards() {
	data, err := json.Marshal(slices.Concat([]*card{}, s.cards)) // [] instead of null
	if err != nil {
		slog.Warn("Cannot describe the streams", "err", err)
		return
	}
	s.board.post(cardsTopic, string(data))
}

// send never blocks: Serve reads no command while it waits for the end of a stream, which in turn can
// wait for Write.
func (s *server) send(cmd *pb.Command) error {
	select {
	case s.commands <- cmd:
		return nil
	default:
		return errBusy
	}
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

// deviceName returns the name in an identifier such as com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro.
func deviceName(deviceType string) string {
	return strings.ReplaceAll(strings.TrimPrefix(path.Ext(deviceType), "."), "-", " ")
}
