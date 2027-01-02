package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

const timeout = 10 * time.Second

// fixture runs the web server. Serve gets its commands from the test, or none.
type fixture struct {
	*serveFake
	client *http.Client
	url    string
	hoge   string // a source file
	stop   context.CancelFunc
	ended  chan error
}

func start(t *testing.T) *fixture {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return startOn(t, listener, http.DefaultClient, limits{})
}

func startOn(t *testing.T, listener net.Listener, client *http.Client, limits limits) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	f := &fixture{serveFake: newServeFake(t), client: client, url: "http://" + listener.Addr().String() + "/secret", stop: cancel, ended: make(chan error, 1)}
	f.hoge = filepath.Join(t.TempDir(), "HogeView.swift")
	if err := os.WriteFile(f.hoge, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(f.ended)
		f.ended <- serve(ctx, listener, f.server, "/secret", limits, func(ctx context.Context, _ <-chan *pb.Command) error {
			<-ctx.Done()
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		for range f.ended { // a bubble must not end before
		}
	})
	return f
}

type response struct {
	status int
	header http.Header
	body   io.Reader
}

func (f *fixture) do(method, url, body string, header http.Header, host string) response {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if header != nil {
		req.Header = header
	}
	req.Host = host
	resp, err := f.client.Do(req) //nolint:gosec // the URL is that of the server in this test
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	return response{resp.StatusCode, resp.Header, resp.Body}
}

// ask sends a request and compares the answer with openapi.json.
func (f *fixture) ask(method, path, body string, want int) string {
	f.t.Helper()
	resp := f.do(method, f.url+path, body, nil, "")
	answer, err := io.ReadAll(resp.body)
	if err != nil || resp.status != want {
		f.t.Errorf("%s %s %s: status %d, %v, want %d: %s", method, path, body, resp.status, err, want, answer)
	}
	checkAnswer(f.t, method, path, resp.status, resp.header.Get("Content-Type"), answer)
	return string(answer)
}

func (f *fixture) askForPreview(method, path, body string, want int) *pb.Preview {
	f.t.Helper()
	preview := &pb.Preview{}
	if err := protojson.Unmarshal([]byte(f.ask(method, path, body, want)), preview); err != nil {
		f.t.Error(err)
	}
	return preview
}

func quote(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}

func TestRequests(t *testing.T) {
	t.Parallel()
	f := start(t)
	created := f.askForPreview("POST", "/previews", `{"file":`+quote(f.hoge)+`,"deviceType":"`+iPhone+`","runtime":"`+iOS+`"}`, http.StatusCreated)
	if created.GetId() != "1" || created.GetFile() != f.hoge || created.GetDeviceName() != "iPhone 17 Pro" || created.Current != nil {
		t.Errorf("new preview = %v", created)
	}
	if got := f.askForPreview("GET", "/previews/1", "", http.StatusOK); got.GetFile() != f.hoge {
		t.Errorf("preview = %v", got)
	}
	if got := f.ask("GET", "/previews", "", http.StatusOK); !strings.Contains(got, quote(f.hoge)) {
		t.Errorf("previews = %s", got)
	}
	if got := f.askForPreview("PATCH", "/previews/1", `{"deviceType":"`+iPad+`","runtime":"`+iOS+`"}`, http.StatusOK); got.GetDeviceName() != "iPad mini" {
		t.Errorf("after a change: %v", got)
	}
	f.ask("POST", "/previews/1/next", "", http.StatusConflict) // there is no app yet
	f.ask("POST", "/previews/1/input", `{"inputs":[{"text":{"value":"a"}}]}`, http.StatusConflict)
	f.started(f.streamOf("1"))
	f.ask("POST", "/previews/1/next", "", http.StatusOK)
	f.ask("POST", "/previews/1/rebuild", "", http.StatusOK)
	f.ask("POST", "/previews/1/input", `{"inputs":[{"touchDown":{"x":0.1,"y":0.2}},{"touchUp":{"x":0.1,"y":0.2}},{"text":{"value":"a"}}]}`, http.StatusNoContent)
	if got := f.askForPreview("GET", "/previews/1?wait=0.01", "", http.StatusOK); got.Current == nil || got.GetCurrent() {
		t.Errorf("after the time is up: %v, want that the code is not shown", got)
	}
	f.ask("DELETE", "/previews/1", "", http.StatusNoContent)
	if got := f.ask("GET", "/previews", "", http.StatusOK); got != `{"previews":[]}` {
		t.Errorf("previews at the end = %s", got)
	}
	if got := f.ask("GET", "/files", "", http.StatusOK); got != `{"files":[{"path":"/app/HogeView.swift","name":"HogeView.swift"}]}` {
		t.Errorf("files = %s", got)
	}
	if got := f.ask("GET", "/devices", "", http.StatusOK); !strings.HasSuffix(got, `"default":{"deviceType":"`+iPhone+`","runtime":"`+iOS+`"}}`) {
		t.Errorf("devices = %s", got)
	}
	f.sources.choose = func() (platform.DeviceChoice, error) {
		return platform.DeviceChoice{}, errors.New("that of .axerc is gone")
	}
	if got := f.ask("GET", "/devices", "", http.StatusOK); !strings.Contains(got, iPhone) || strings.Contains(got, "default") {
		t.Errorf("devices without a default = %s", got)
	}
}

func TestRequestsThatFail(t *testing.T) {
	t.Parallel()
	f := start(t)
	file := `{"file":` + quote(f.hoge) + `}`
	f.ask("POST", "/previews", file, http.StatusCreated)
	for _, tt := range []struct {
		request, body string
		want          int
		reason        string
	}{
		{"POST /previews", "", 400, "openapi.json"},
		{"POST /previews", "hello", 400, "openapi.json"},
		{"POST /previews", "{}", 400, `\"file\" is missing`},
		{"POST /previews", `{"file":"Missing.swift"}`, 400, "/Missing.swift is no Swift file"},
		{"POST /previews", `{"file":` + quote(filepath.Dir(f.hoge)) + `}`, 400, "no Swift file"},
		{"POST /previews", `{"files":"HogeView.swift"}`, 400, `files`},
		{"POST /previews", strings.Repeat(" ", maxRequestBytes+1), 400, "too large"},
		{"POST /previews?wait=long", file, 400, "wait=long"},
		{"GET /previews/1?wait=-1", "", 400, "wait=-1"},
		{"GET /previews/1?wait=1e9", "", 400, "3600"},
		{"GET /previews/1?wait=NaN", "", 400, "NaN"},
		{"PATCH /previews/1", `{"deviceType":"iPad"}`, 400, "belong together"},
		{"POST /previews/1/input", `{"inputs":{}}`, 400, "openapi.json"},
		{"GET /previews/2", "", 404, "no such preview"},
		{"PATCH /previews/2", file, 404, "no such preview"},
		{"DELETE /previews/2", "", 404, "no such preview"},
		{"POST /previews/2/next", "", 404, "no such preview"},
		{"POST /previews/2/rebuild", "", 404, "no such preview"},
		{"POST /previews/2/input", "{}", 404, "no such preview"},
	} {
		method, path, _ := strings.Cut(tt.request, " ")
		if got := f.ask(method, path, tt.body, tt.want); !strings.Contains(got, tt.reason) {
			t.Errorf("%s %.80s: %s, want it to contain %s", tt.request, tt.body, got, tt.reason)
		}
	}
	if all := f.list().GetPreviews(); len(all) != 1 {
		t.Errorf("previews = %v, want only the first one", all)
	}

	f.err = errors.New("simctl is not there")
	if got := f.ask("GET", "/devices", "", http.StatusInternalServerError); !strings.Contains(got, "simctl is not there") {
		t.Errorf("devices = %s", got)
	}
	waitFor(t, func() bool { return f.streamOf("1") != "" })
	f.fail(f.streamOf("1"), "build_error", "", "")
	f.ask("POST", "/previews/1/next", "", http.StatusConflict)
	f.ask("POST", "/previews/1/input", `{"inputs":[{"text":{"value":"a"}}]}`, http.StatusConflict)

	for _, url := range []string{f.url + "/hello", strings.TrimSuffix(f.url, "/secret") + "/", strings.Replace(f.url, "secret", "guess", 1) + "/previews"} {
		if resp := f.do("GET", url, "", nil, ""); resp.status != http.StatusNotFound || resp.header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: status %d, %s, want 404 as JSON", url, resp.status, resp.header)
		}
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !condition(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

// page is an open page, which gets events.
type page struct {
	t      *testing.T
	events chan update
}

func (f *fixture) open(query string) *page {
	f.t.Helper()
	p := &page{f.t, make(chan update, 100)}
	body := f.do("GET", f.url+"/events"+query, "", nil, "").body
	go func() {
		defer close(p.events)
		var next update
		scanner := bufio.NewScanner(body)
		for scanner.Buffer(nil, 1<<20); scanner.Scan(); { // what the compiler says can be long
			name, value, _ := strings.Cut(scanner.Text(), ": ")
			switch name {
			case "event":
				next.name = value
			case "data":
				next.data = []byte(value)
			case "":
				p.events <- next
			}
		}
	}()
	return p
}

// expect returns the next event, which is described as schema.
func (p *page) expect(name, schema, part string) {
	p.t.Helper()
	next, ok := p.next()
	if !ok {
		p.t.Fatal("the events have ended")
	}
	var value any
	if err := json.Unmarshal(next.data, &value); err != nil || next.name != name || !bytes.Contains(next.data, []byte(part)) {
		p.t.Errorf("event %s: %s, %v, want %s with %s", next.name, next.data, err, name, part)
	}
	api := description(p.t)
	for _, mismatch := range mismatches(api, at(api, api, "components", "schemas", schema), value, "") {
		p.t.Errorf("event %s: %s", next.name, mismatch)
	}
}

// next returns the next event, or false if the events have ended.
func (p *page) next() (next update, ok bool) {
	p.t.Helper()
	select {
	case next, ok = <-p.events:
	case <-time.After(timeout):
		p.t.Fatal("no event")
	}
	return next, ok
}

func TestEvents(t *testing.T) {
	t.Parallel()
	f := start(t)
	id := f.create(&pb.PreviewRequest{File: f.hoge, DeviceType: iPhone, Runtime: iOS}).GetId()
	f.mu.Lock()
	stream := f.previews[0].streamID
	f.mu.Unlock()
	long := strings.Repeat("error: no such module\n", 3000)
	f.status(stream, "build_failed", long)
	f.draw(stream, "old")

	first, second := f.open(""), f.open("?frames="+id) // the second page is another window
	without := f.open("?frames=none")
	without.expect("previews", "Previews", quote(long))
	for _, p := range []*page{first, second} {
		p.expect("previews", "Previews", quote(long))
		p.expect("frame", "Frame", `{"id":"1","jpeg":"b2xk"}`)
	}
	f.draw(stream, "new")
	first.expect("frame", "Frame", `"bmV3"`)
	second.expect("frame", "Frame", `"bmV3"`)
	if err := f.remove(id); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*page{first, second, without} {
		p.expect("previews", "Previews", `"previews":[]`)
	}

	f.stop()
	expectEnd(t, f.ended) // open pages do not keep the server from ending
	if next, ok := first.next(); ok {
		t.Errorf("event %s, want none: the user has stopped axe", next.name)
	}
}

func expectEnd(t *testing.T, ended chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("serve() = %v", err)
		}
	case <-time.After(timeout):
		t.Fatal("the server does not end")
	}
}

// VS Code may crash, and nobody else knows of the server that it has started.
func TestEndsWithItsOwner(t *testing.T) {
	t.Parallel()
	f := start(t)
	other, closeOther := f.connect("/events")
	_, closeOwner := f.connect("/events?owner=true")
	closeOther()
	_, _ = io.Copy(io.Discard, other)
	// With --port, a website knows the address.
	if resp := f.do("GET", f.url+"/events?owner=true", "", http.Header{"Sec-Fetch-Site": {"cross-site"}}, ""); resp.status != http.StatusForbidden {
		t.Errorf("status of a website = %d", resp.status)
	}
	if resp := f.do("OPTIONS", f.url+"/events?owner=true", "", http.Header{"Origin": {"https://evil.example"}}, ""); resp.status < 400 {
		t.Errorf("status of a preflight request = %d", resp.status)
	}
	select {
	case err := <-f.ended:
		t.Fatalf("the server has ended with another client: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	closeOwner()
	expectEnd(t, f.ended)
}

// connect opens a stream of events that the test can close.
func (f *fixture) connect(path string) (events io.Reader, end func()) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+path, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := f.client.Do(req) //nolint:gosec // the URL is that of the server in this test
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { cancel(); _ = resp.Body.Close() })
	return resp.Body, cancel
}

// Agents start axe in the background, and often leave it and its page open.
func TestEndsWithoutUse(t *testing.T) {
	t.Parallel()
	const never = 0
	open := func(f *fixture) { f.open("") }
	// later returns what a client does in which a page is open for half an hour already.
	later := func(do func(f *fixture)) func(*fixture) {
		return func(f *fixture) {
			f.open("")
			time.Sleep(30 * time.Minute)
			do(f)
		}
	}
	request := func(method, path, body string, header http.Header) func(*fixture) {
		return later(func(f *fixture) { _, _ = io.Copy(io.Discard, f.do(method, f.url+path, body, header, "").body) })
	}
	for name, tt := range map[string]struct {
		use        func(*fixture)
		inTerminal bool
		want       time.Duration // from the start to the end
	}{
		"no client":               {func(*fixture) {}, false, 10 * time.Minute},
		"page":                    {open, false, time.Hour},
		"page of one preview":     {func(f *fixture) { f.open("?frames=1") }, false, time.Hour},
		"second page":             {later(open), false, time.Hour},
		"picture of an animation": {later(func(f *fixture) { f.draw(f.streamOf("1"), "next") }), false, time.Hour},
		"website":                 {request("GET", "/files", "", http.Header{"Sec-Fetch-Site": {"cross-site"}}), false, time.Hour},
		"input":                   {request("POST", "/previews/1/input", `{"inputs":[{"text":{"value":"a"}}]}`, nil), false, 90 * time.Minute},
		"request":                 {request("GET", "/previews/1", "", nil), false, 90 * time.Minute},
		"request that waits":      {request("GET", "/previews/1?wait=3600", "", nil), false, 150 * time.Minute},
		"edit":                    {later(func(f *fixture) { f.save() }), false, 90 * time.Minute},
		"edit of network rules":   {later(func(f *fixture) { f.status(f.streamOf("1"), "running", "") }), false, 90 * time.Minute},
		"long build": {later(func(f *fixture) {
			f.status(f.streamOf("1"), "building", "")
			time.Sleep(2 * time.Hour)
			f.status(f.streamOf("1"), "running", "")
		}), false, 210 * time.Minute},
		"page that is closed": {func(f *fixture) {
			_, closePage := f.connect("/events")
			time.Sleep(30 * time.Minute)
			closePage()
		}, false, 40 * time.Minute},
		"program that has started axe": {func(f *fixture) { f.open("?owner=true") }, false, never},
		"page in a terminal":           {open, true, never},
		"no client in a terminal":      {func(*fixture) {}, true, never},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				allowed := whenUnused
				if tt.inTerminal {
					allowed = limits{}
				}
				f := startInBubble(t, allowed)
				begin := time.Now()
				tt.use(f) // takes less time than axe stays
				select {
				case err := <-f.ended:
					if after := time.Since(begin); err != nil || tt.want == never || after < tt.want || after > tt.want+time.Minute {
						t.Errorf("serve() = %v after %s, want its end after %s (0 = never)", err, after, tt.want)
					}
				case <-time.After(24 * time.Hour):
					if tt.want != never {
						t.Errorf("serve() still runs, want its end after %s", tt.want)
					}
				}
			})
		})
	}
}

func TestPageLearnsThatNobodyUsesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := startInBubble(t, whenUnused)
		p := f.open("")
		p.expect("previews", "Previews", f.hoge)
		time.Sleep(2 * time.Hour)
		if last, ok := p.next(); !ok || last.name != "end" || string(last.data) != "{}" {
			t.Errorf("event %q: %s, want the end", last.name, last.data)
		}
		if next, ok := p.next(); ok {
			t.Errorf("event %q after the end", next.name)
		}
		expectEnd(t, f.ended)
	})
}

// startInBubble shows a preview of f.hoge in a bubble of synctest, in which time passes only when everything waits.
func startInBubble(t *testing.T, limits limits) *fixture {
	t.Helper()
	listener := &pipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
	f := startOn(t, listener, &http.Client{Transport: &http.Transport{DialContext: listener.dial}}, limits)
	f.create(&pb.PreviewRequest{File: f.hoge, DeviceType: iPhone, Runtime: iOS})
	f.started(f.streamOf("1"))
	return f
}

// pipeListener is a network in memory. One of the system would keep time from passing in a bubble.
type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case connection := <-l.connections:
		return connection, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { close(l.closed); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8123} }

func (l *pipeListener) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.connections <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func TestPage(t *testing.T) {
	t.Parallel()
	f := start(t)
	for path, want := range map[string]string{
		"/":             `<script src="page.js"`,
		"/?preview=1":   "<title>axe Preview</title>",
		"/page.css":     ":root.dark",
		"/page.js":      "new EventSource(",
		"/openapi.json": `"openapi"`,
	} {
		if body := f.ask("GET", path, "", http.StatusOK); !strings.Contains(body, want) {
			t.Errorf("GET %s does not contain %s", path, want)
		}
		header := f.do("GET", f.url+path, "", nil, "").header
		if policy := header.Get("Content-Security-Policy"); !strings.HasSuffix(policy, "; frame-ancestors vscode-webview: vscode-file:") {
			t.Errorf("GET %s: policy %q lets others than VS Code show the page in a frame", path, policy)
		}
		if policy := header.Get("Cross-Origin-Opener-Policy"); policy != "same-origin" {
			t.Errorf("GET %s: policy %q lets websites post messages to the page", path, policy)
		}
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

// The cases are those of RejectWebsites. This shows that every path is behind it. With --port, the address has no
// password.
func TestWebsitesAreRejected(t *testing.T) {
	t.Parallel()
	f := start(t)
	f.ask("POST", "/previews", `{"file":`+quote(f.hoge)+`}`, http.StatusCreated)
	for _, route := range f.routes() {
		url := f.url + strings.Replace(route.path, "{id}", "1", 1)
		if route.method != "GET" {
			website := http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}
			if resp := f.do(route.method, url, "{}", website, ""); resp.status != http.StatusForbidden {
				t.Errorf("%s %s of a website: status %d", route.method, route.path, resp.status)
			}
			continue
		}
		// Websites cannot read the answers, but some of these requests keep axe busy. They may link to the page.
		for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-site": http.StatusForbidden, "same-origin": http.StatusOK, "none": http.StatusOK} {
			if route.path == "/" {
				want = http.StatusOK
			}
			if resp := f.do("GET", url, "", http.Header{"Sec-Fetch-Site": {site}}, ""); resp.status != want {
				t.Errorf("GET %s from %s: status %d, want %d", route.path, site, resp.status, want)
			}
		}
		if resp := f.do("GET", url, "", nil, "evil.example"); resp.status != http.StatusForbidden {
			t.Errorf("GET %s with DNS rebinding: status %d", route.path, resp.status)
		}
	}
	if all := f.list().GetPreviews(); len(all) != 1 {
		t.Errorf("previews = %v, want the one from before", all)
	}
}

// Shutting down the simulators takes a while. A page that connects again meanwhile would seem to work.
func TestNobodyConnectsWhileAxeEnds(t *testing.T) {
	t.Parallel()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err = serve(ctx, listener, newServer(sources{}), "", limits{}, func(context.Context, <-chan *pb.Command) error {
		cancel()
		waitFor(t, func() bool {
			connection, err := new(net.Dialer).DialContext(t.Context(), "tcp", listener.Addr().String())
			if err == nil {
				_ = connection.Close()
			}
			return err != nil
		})
		return nil
	})
	if err != nil {
		t.Errorf("serve() = %v", err)
	}
}

func TestServeEndsWithTheWebServer(t *testing.T) {
	t.Parallel()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	err = serve(t.Context(), listener, newServer(sources{}), "", limits{}, func(ctx context.Context, _ <-chan *pb.Command) error {
		<-ctx.Done()
		return nil
	})
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("serve() = %v, want why nobody can connect", err)
	}
}

// Programs that start axe read the address from the first line. Extensions up to 0.0.18 warn about the version.
func TestGreeting(t *testing.T) {
	t.Parallel()
	const url = "http://127.0.0.1:8123/secret/"
	var out, log bytes.Buffer
	greet(&out, &log, url, false, false)
	var line struct {
		Hello struct {
			ProtocolVersion int
			URL             string
		}
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Hello.ProtocolVersion != 2 || line.Hello.URL != url || !strings.HasSuffix(out.String(), "}\n") {
		t.Errorf("greeting = %q, %v", out.String(), err)
	}
	if log.Len() > 0 {
		t.Errorf("stderr may be a log, and has %q", log.String())
	}
	const text = "Previews at " + url + " (Ctrl+C to stop)\n"
	for _, tt := range []struct {
		outIsTerminal, errIsTerminal bool
		out, err                     string
	}{
		{true, true, "", text},
		{true, false, text, ""},
		{false, true, out.String(), text},
	} {
		var stdout, stderr bytes.Buffer
		greet(&stdout, &stderr, url, tt.outIsTerminal, tt.errIsTerminal)
		if stdout.String() != tt.out || stderr.String() != tt.err {
			t.Errorf("with terminals %v, %v: stdout = %q, stderr = %q", tt.outIsTerminal, tt.errIsTerminal, stdout.String(), stderr.String())
		}
	}
}
