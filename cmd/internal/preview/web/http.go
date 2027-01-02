package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/webguard"
)

// The page is for browsers and for the VS Code extension, which shows it in a frame. Its tests are in
// vscode-extension/src/test/page.test.ts. openapi.json describes the server to clients; a test compares it with the code.
//
//go:embed page.html page.css page.js openapi.json
var assets embed.FS

const (
	maxRequestBytes = 1 << 20
	maxWait         = time.Hour
)

// route is a path of the server, as in openapi.json.
type route struct {
	method, path string
	handle       func(w http.ResponseWriter, r *http.Request) error
}

func (s *server) routes() []route {
	return []route{
		{"GET", "/", serveAsset("page.html", "text/html; charset=utf-8")},
		{"GET", "/page.css", serveAsset("page.css", "text/css; charset=utf-8")},
		{"GET", "/page.js", serveAsset("page.js", "text/javascript; charset=utf-8")},
		{"GET", "/openapi.json", serveAsset("openapi.json", "application/json")},
		{"GET", "/files", s.serveFiles},
		{"GET", "/devices", s.serveDevices},
		{"GET", "/events", s.serveEvents},
		{"GET", "/previews", func(w http.ResponseWriter, _ *http.Request) error { return writeMessage(w, http.StatusOK, s.list()) }},
		{"POST", "/previews", s.createPreview},
		{"GET", "/previews/{id}", s.onPreview(func(id string, _ *http.Request) (*pb.Preview, error) {
			return s.with(id, func(*shownPreview) error { return nil })
		})},
		{"PATCH", "/previews/{id}", s.onPreview(func(id string, r *http.Request) (*pb.Preview, error) {
			request, err := readPreviewRequest(r)
			if err != nil {
				return nil, err
			}
			return s.change(id, request)
		})},
		{"DELETE", "/previews/{id}", func(w http.ResponseWriter, r *http.Request) error { return answerEmpty(w, s.remove(r.PathValue("id"))) }},
		{"POST", "/previews/{id}/next", s.onPreview(func(id string, _ *http.Request) (*pb.Preview, error) { return s.next(id) })},
		{"POST", "/previews/{id}/rebuild", s.onPreview(func(id string, _ *http.Request) (*pb.Preview, error) { return s.rebuild(id) })},
		{"POST", "/previews/{id}/input", s.sendInput},
	}
}

// handler serves everything below prefix, such as "/secret" or "". end ends axe.
func (s *server) handler(prefix string, end func()) http.Handler {
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		pattern := route.method + " " + prefix + route.path
		if route.path == "/" {
			pattern += "{$}"
		}
		handle := route.handle
		if route.path == "/events" {
			handle = s.endWithOwner(handle, end)
		} else {
			handle = s.countWork(handle)
		}
		mux.Handle(pattern, ownPageOnly(route, answerErrors(handle)))
	}
	mux.Handle("/", answerErrors(func(_ http.ResponseWriter, r *http.Request) error {
		return &httpError{http.StatusNotFound, fmt.Errorf("there is no %s %s, see openapi.json", r.Method, r.URL.Path)}
	}))
	return webguard.RejectWebsites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without frame-ancestors, a website could show the page in a frame and make the user click on it. In VS Code, whose
		// window and panels have these schemes, no website gets between them: every ancestor has to match.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; img-src data:; "+
			"script-src 'self'; style-src 'self'; frame-ancestors vscode-webview: vscode-file:")
		// A website that opens the page in a window could otherwise post messages to it.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Referrer-Policy", "no-referrer") // the address is the password
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		defer s.begin(&s.clients)()
		mux.ServeHTTP(w, r)
	}))
}

// endWithOwner calls end after a connection of the program that has started axe, which decides until then how long axe
// stays. Refused requests, such as those of websites, must not get here.
func (s *server) endWithOwner(handle func(http.ResponseWriter, *http.Request) error, end func()) func(http.ResponseWriter, *http.Request) error {
	owned := s.countWork(handle)
	return func(w http.ResponseWriter, r *http.Request) error {
		if r.URL.Query().Get("owner") != "true" {
			return handle(w, r)
		}
		defer end()
		return owned(w, r)
	}
}

// countWork counts requests that show that somebody works with the previews.
func (s *server) countWork(handle func(http.ResponseWriter, *http.Request) error) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		defer s.begin(&s.work)()
		return handle(w, r)
	}
}

// ownPageOnly rejects what websites load from here, except the page, to which they may link. They cannot read it,
// but each request makes axe search the project or ask simctl. RejectWebsites lets them through, like every GET
// request.
func ownPageOnly(route route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none": // no browser, the page, or the address bar
		default:
			if route.path != "/" {
				writeError(w, http.StatusForbidden, errors.New("requests of other websites are not allowed"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// httpError is an error with its HTTP status.
type httpError struct {
	status int
	error
}

func badRequest(err error) error { return &httpError{http.StatusBadRequest, err} }

func answerErrors(handle func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := handle(w, r)
		var withStatus *httpError
		switch {
		case err == nil:
		case errors.As(err, &withStatus):
			writeError(w, withStatus.status, err)
		case errors.Is(err, errUnknownPreview):
			writeError(w, http.StatusNotFound, err)
		case errors.Is(err, errStopped), errors.Is(err, errNotStarted):
			writeError(w, http.StatusConflict, err)
		case errors.Is(err, errBusy):
			writeError(w, http.StatusServiceUnavailable, err)
		default:
			writeError(w, http.StatusInternalServerError, err)
		}
	})
}

func writeError(w http.ResponseWriter, status int, err error) {
	_ = writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return write(w, status, "application/json", data)
}

func writeMessage(w http.ResponseWriter, status int, m proto.Message) error {
	return write(w, status, "application/json", toJSON(m))
}

// write returns no error: if the client is gone, nobody would get it.
func write(w http.ResponseWriter, status int, contentType string, data []byte) error {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(data) //nolint:gosec // G705 false positive: what clients send only comes back as JSON
	return nil
}

func answerEmpty(w http.ResponseWriter, err error) error {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func serveAsset(name, contentType string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, _ *http.Request) error {
		data, err := assets.ReadFile(name)
		if err != nil {
			return err
		}
		return write(w, http.StatusOK, contentType, data)
	}
}

func (s *server) serveFiles(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, http.StatusOK, filesAnswer{s.sources.files(r.Context())})
}

type filesAnswer struct {
	Files []file `json:"files"`
}

func (s *server) serveDevices(w http.ResponseWriter, r *http.Request) error {
	devices, err := s.sources.devices(r.Context())
	if err != nil {
		return err
	}
	answer := devicesAnswer{Devices: devices}
	// The simulator that the user prefers can be gone. Then they need the list all the more.
	if choice, err := s.sources.choose(); err != nil {
		slog.Warn("Cannot choose a simulator", "err", err)
	} else {
		answer.Default = &device{choice.DeviceType, choice.Runtime}
	}
	return writeJSON(w, http.StatusOK, answer)
}

type devicesAnswer struct {
	Devices []platform.AvailableDeviceType `json:"devices"`
	Default *device                        `json:"default,omitempty"` // for previews whose client names no device
}

type device struct {
	DeviceType string `json:"deviceType"`
	Runtime    string `json:"runtime"`
}

// serveEvents sends server-sent events: what there is, and then every change.
func (s *server) serveEvents(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	wantsFrames := func(id string) bool { return !query.Has("frames") || query.Get("frames") == id }
	w.Header().Set("Content-Type", "text/event-stream")
	stream := http.NewResponseController(w)
	version := 0
	for {
		updates, current, changed := s.since(version, wantsFrames)
		for _, u := range updates {
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", u.name, u.data); err != nil {
				return nil // the client is gone
			}
		}
		if err := stream.Flush(); err != nil {
			return nil //nolint:nilerr // the client is gone
		}
		version = current
		select {
		case <-r.Context().Done():
			if errors.Is(context.Cause(r.Context()), errUnused) {
				_, _ = fmt.Fprint(w, "event: end\ndata: {}\n\n") // for the page, to tell why the preview stands still
			}
			return nil
		case <-changed:
		}
	}
}

func (s *server) createPreview(w http.ResponseWriter, r *http.Request) error {
	wait, err := waitTime(r)
	if err != nil {
		return err
	}
	request, err := readPreviewRequest(r)
	if err != nil {
		return err
	}
	if request.GetFile() == "" {
		return badRequest(errors.New(`"file" is missing`))
	}
	return s.answer(w, r, http.StatusCreated, s.create(request), wait)
}

// onPreview returns a handler that does something with a preview and answers with its state, for which the client
// can wait.
func (s *server) onPreview(do func(id string, r *http.Request) (*pb.Preview, error)) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		wait, err := waitTime(r)
		if err != nil {
			return err
		}
		state, err := do(r.PathValue("id"), r)
		if err != nil {
			return err
		}
		return s.answer(w, r, http.StatusOK, state, wait)
	}
}

func (s *server) answer(w http.ResponseWriter, r *http.Request, status int, state *pb.Preview, wait time.Duration) error {
	if wait > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), wait)
		defer cancel()
		var err error
		if state, err = s.wait(ctx, state.GetId()); err != nil {
			return err
		}
	}
	return writeMessage(w, status, state)
}

// waitTime returns for how long the client wants to wait.
func waitTime(r *http.Request) (time.Duration, error) {
	text := r.URL.Query().Get("wait")
	if text == "" {
		return 0, nil
	}
	seconds, err := strconv.ParseFloat(text, 64)
	if err != nil || !(seconds >= 0 && seconds <= maxWait.Seconds()) {
		return 0, badRequest(fmt.Errorf("wait=%s is no number of seconds up to %.0f", text, maxWait.Seconds()))
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func (s *server) sendInput(w http.ResponseWriter, r *http.Request) error {
	request := &pb.InputRequest{}
	if err := readMessage(r, request); err != nil {
		return err
	}
	return answerEmpty(w, s.input(r.PathValue("id"), request.GetInputs()))
}

func readPreviewRequest(r *http.Request) (*pb.PreviewRequest, error) {
	request := &pb.PreviewRequest{}
	if err := readMessage(r, request); err != nil {
		return nil, err
	}
	if (request.GetDeviceType() == "") != (request.GetRuntime() == "") {
		return nil, badRequest(errors.New(`"deviceType" and "runtime" belong together, see GET /devices`))
	}
	if request.GetFile() == "" {
		return request, nil
	}
	file, err := filepath.Abs(request.GetFile())
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(file); err != nil || info.IsDir() || !strings.EqualFold(filepath.Ext(file), ".swift") {
		return nil, badRequest(fmt.Errorf("%s is no Swift file", file))
	}
	request.File = file
	return request, nil
}

// readMessage reads the body of a request. Unlike fields that are unknown to clients, those that are unknown here
// are errors, because the client would wait in vain for their effect.
func readMessage(r *http.Request, m proto.Message) error {
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBytes))
	if err != nil {
		return badRequest(err)
	}
	if err := protojson.Unmarshal(data, m); err != nil {
		return badRequest(fmt.Errorf("the request is not as openapi.json describes it: %w", err))
	}
	return nil
}
