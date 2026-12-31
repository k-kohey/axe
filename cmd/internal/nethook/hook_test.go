package nethook_test

import (
	"crypto/sha1" //nolint:gosec // see TestARuleForEverythingAppliesToHTTPOnly
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

var sessionKinds = []string{"shared", "default", "ephemeral", "delegate", "appProtocols"}

func TestMatchingRules(t *testing.T) {
	// The stub body names the rule, so the body tells which rule matched.
	const none = "" // no rule: the request goes to example.invalid and fails
	rules := `{"rules": [
		{"url": "https://example.invalid/users/*", "method": "get", "stub": {"body": "users"}},
		{"url": "https://example.invalid/users/1", "stub": {"body": "never for GET"}},
		{"url": "https://example.invalid/exact", "stub": {"body": "exact"}},
		{"url": "https://example.invalid/search?q=*&page=1", "stub": {"body": "search"}},
		{"url": "https://example.invalid/any?*", "stub": {"body": "any query"}},
		{"url": "*/a.b+(c)", "stub": {"body": "literal"}},
		{"url": "*://cdn.invalid/*.png", "stub": {"body": "png"}}
	]}`
	tests := []struct {
		name string
		req  request
		want string
	}{
		{"* spans slashes", request{URL: "https://example.invalid/users/1/posts/2"}, "users"},
		{"* matches nothing at all", request{URL: "https://example.invalid/users/"}, "users"},
		{"the first match wins", request{URL: "https://example.invalid/users/1"}, "users"},
		{"another method falls through", request{URL: "https://example.invalid/users/1", Method: "POST"}, "never for GET"},
		{"the whole URL has to match", request{URL: "https://example.invalid/exact/more"}, none},
		{"the scheme has to match", request{URL: "http://example.invalid/exact"}, none},

		{"a pattern without ? ignores the query", request{URL: "https://example.invalid/exact?token=1"}, "exact"},
		{"the fragment is ignored", request{URL: "https://example.invalid/exact#top"}, "exact"},
		{"a pattern with ? sees the query", request{URL: "https://example.invalid/search?q=a/b&page=1#top"}, "search"},
		{"a pattern with ? rejects another query", request{URL: "https://example.invalid/search?q=a&page=2"}, none},
		{"a pattern with ? needs a query", request{URL: "https://example.invalid/any"}, none},
		{"* matches any query", request{URL: "https://example.invalid/any?x=1"}, "any query"},

		{"other characters are literal", request{URL: "https://example.invalid/a.b+(c)"}, "literal"},
		{". is not a wildcard", request{URL: "https://example.invalid/aXb+(c)"}, none},
		{"several * in one pattern", request{URL: "http://cdn.invalid/img/2x/a.png"}, "png"},
	}

	requests := make([]request, len(tests))
	for i, tt := range tests {
		requests[i] = tt.req
	}
	outcomes, _ := send(t, writeRules(t, rules, nil), requests...)
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := outcomes[i]
			if got.Body != tt.want {
				t.Errorf("%s matched %q, want %q", tt.req.URL, got.Body, tt.want)
			}
			if (got.Error != "") != (tt.want == none) {
				t.Errorf("%s: error = %q", tt.req.URL, got.Error)
			}
		})
	}
}

func TestStubResponses(t *testing.T) {
	rules := writeRules(t, `{"rules": [
		{"url": "https://example.invalid/default", "stub": {}},
		{"url": "https://example.invalid/json", "stub": {"status": 201, "headers": {"X-Stub": "yes"}, "json": {"id": 1}}},
		{"url": "https://example.invalid/null", "stub": {"json": null}},
		{"url": "https://example.invalid/text", "stub": {"status": 503, "body": "çà et là"}},
		{"url": "https://example.invalid/file", "stub": {"bodyFile": "fixtures/users.json"}},
		{"url": "https://example.invalid/unknown", "stub": {"bodyFile": "fixtures/users.nethookunknown"}},
		{"url": "https://example.invalid/redirect", "stub": {"status": 302, "headers": {"Location": "https://example.invalid/json"}}},
		{"url": "https://example.invalid/typed", "stub": {"headers": {"content-type": "application/problem+json"}, "json": {}}}
	]}`, map[string]string{"fixtures/users.json": `["hoge"]`, "fixtures/users.nethookunknown": "raw"})

	want := map[string]struct {
		status      int
		contentType string
		body        string
	}{
		"default":  {200, "", ""},
		"json":     {201, "application/json", `{"id": 1}`},
		"null":     {200, "application/json", "null"},
		"text":     {503, "text/plain; charset=utf-8", "çà et là"},
		"file":     {200, "application/json", `["hoge"]`},
		"unknown":  {200, "application/octet-stream", "raw"},
		"typed":    {200, "application/problem+json", "{}"},
		"redirect": {302, "", ""}, // delivered as it is, not followed
	}

	var requests []request
	for _, session := range sessionKinds {
		for path := range want {
			requests = append(requests, request{Session: session, URL: "https://example.invalid/" + path})
		}
	}
	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		req := requests[i]
		want := want[strings.TrimPrefix(req.URL, "https://example.invalid/")]
		if got.Status != want.status || got.Body != want.body || got.Error != "" {
			t.Errorf("%s %s: got %d %q %s, want %d %q", req.Session, req.URL, got.Status, got.Body, got.Error, want.status, want.body)
		}
		if got.URL != req.URL {
			t.Errorf("%s: response URL = %q", req.URL, got.URL)
		}
		if contentType := header(got, "Content-Type"); contentType != want.contentType {
			t.Errorf("%s: Content-Type = %q, want %q", req.URL, contentType, want.contentType)
		}
	}
	if got := header(outcomes[slices.IndexFunc(requests, func(r request) bool { return strings.HasSuffix(r.URL, "/json") })], "X-Stub"); got != "yes" {
		t.Errorf("X-Stub = %q, want yes", got)
	}
}

func header(o outcome, name string) string {
	for key, value := range o.Headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func TestFailures(t *testing.T) {
	rules := writeRules(t, `{"rules": [
		{"url": "*/offline", "fail": "notConnectedToInternet"},
		{"url": "*/slow", "fail": "timedOut"},
		{"url": "*/down", "fail": "cannotConnectToHost"}
	]}`, nil)
	want := map[string]string{"offline": "-1009", "slow": "-1001", "down": "-1004"}

	var requests []request
	for _, session := range sessionKinds {
		for path := range want {
			requests = append(requests, request{Session: session, URL: "https://example.invalid/" + path})
		}
	}
	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		req := requests[i]
		if want := "NSURLErrorDomain " + want[strings.TrimPrefix(req.URL, "https://example.invalid/")]; got.Error != want {
			t.Errorf("%s %s: error = %q, want %q", req.Session, req.URL, got.Error, want)
		}
		// Apps show this text, so it has to be the system's and not "NSURLErrorDomain error -1009".
		if got.Message == "" || strings.Contains(got.Message, "NSURLErrorDomain") {
			t.Errorf("%s: message = %q, want a readable one", req.URL, got.Message)
		}
	}
}

// received is what a server saw of a request.
type received struct {
	Method, URI, Body string
	ContentLength     int64
	Header            http.Header
}

// startServer records every request it answers.
func startServer(t *testing.T) (url string, takeRequests func() []received) {
	t.Helper()
	var mu sync.Mutex
	var requests []received
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, received{r.Method, r.RequestURI, string(body), r.ContentLength, r.Header.Clone()})
		mu.Unlock()
		_, _ = io.WriteString(w, "real")
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []received {
		mu.Lock()
		defer mu.Unlock()
		taken := requests
		requests = nil
		slices.SortFunc(taken, func(a, b received) int { return strings.Compare(a.URI, b.URI) })
		return taken
	}
}

func TestOtherRequestsReachTheServerUnchanged(t *testing.T) {
	server, takeRequests := startServer(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [
		{"url": "%[1]s/through*", "passthrough": true},
		{"url": "%[1]s/through/stubbed", "stub": {}},
		{"url": "%[1]s/stubbed", "stub": {"body": "stub"}}
	]}`, server), nil)

	var requests []request
	for _, session := range sessionKinds {
		requests = append(requests,
			request{Session: session, URL: server + "/unmatched/" + session + "?a=1&b=%20", Headers: map[string]string{"X-App": "hoge"}},
			request{Session: session, URL: server + "/through/" + session, Method: "PUT", Body: "payload"},
		)
	}
	plain, log, err := runProbe(t, nil, requests)
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, log)
	}
	wantReceived := takeRequests()
	if len(wantReceived) != len(requests) {
		t.Fatalf("server received %d requests without nethook, want %d", len(wantReceived), len(requests))
	}

	hooked, _ := send(t, rules, append(requests, request{URL: server + "/stubbed"}, request{URL: server + "/through/stubbed"})...)
	gotReceived := takeRequests()

	for i, got := range hooked[:len(requests)] {
		if got.Body != "real" || got.Status != plain[i].Status {
			t.Errorf("%s: got %d %q %s, want the server's answer", requests[i].URL, got.Status, got.Body, got.Error)
		}
	}
	if got := hooked[len(requests)].Body; got != "stub" {
		t.Errorf("stubbed request answered %q", got)
	}
	if got := hooked[len(requests)+1].Body; got != "real" {
		t.Errorf("passthrough did not win over the later stub: %q", got)
	}
	gotReceived = slices.DeleteFunc(gotReceived, func(r received) bool { return r.URI == "/through/stubbed" })
	if !reflect.DeepEqual(gotReceived, wantReceived) {
		t.Errorf("the server saw different requests\nwith nethook: %+v\nwithout:      %+v", gotReceived, wantReceived)
	}
}

// URLSession offers WebSocket handshakes and data URLs to protocol classes too.
func TestARuleForEverythingAppliesToHTTPOnly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // RFC 6455 requires SHA-1
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		//nolint:gosec // G705: the response has no HTML
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(accept[:]))
		_, _ = conn.Write([]byte("\x81\x05hello")) // one unmasked text frame
		_, _ = conn.Read(make([]byte, 1))          // wait until the client leaves
	}))
	t.Cleanup(server.Close)
	rules := writeRules(t, `{"rules": [{"url": "*", "stub": {"body": "stub"}}]}`, nil)

	outcomes, _ := send(t, rules,
		request{URL: "http://example.invalid/"},
		request{URL: strings.Replace(server.URL, "http://", "ws://", 1)},
		request{URL: "data:text/plain,inline"},
	)
	for i, want := range []string{"stub", "hello", "inline"} {
		if got := outcomes[i]; got.Body != want {
			t.Errorf("request %d got %q %q, want %q", i, got.Body, got.Error, want)
		}
	}
}

func TestProxy(t *testing.T) {
	ca := newCertificateAuthority(t)
	proxy := startProxy(t, ca)
	server, takeRequests := startServer(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [
		{"url": "https://untrusted.invalid/*", "proxy": {"url": %[1]q}},
		{"url": "*", "proxy": {"url": %[1]q, "caFile": "ca.pem"}}
	]}`, proxy), map[string]string{"ca.pem": string(ca.pem)})

	tests := []struct {
		name      string
		req       request
		wantBody  string
		wantError string
	}{
		{name: "http", req: request{URL: "http://api.invalid/a?b=c"}, wantBody: "GET api.invalid/a?b=c length=0 "},
		{name: "https", req: request{URL: "https://api.invalid/a?b=c"}, wantBody: "GET api.invalid/a?b=c length=0 "},
		{name: "local server", req: request{URL: server + "/a"}, wantBody: "GET " + strings.TrimPrefix(server, "http://") + "/a length=0 "},
		{name: "POST", req: request{URL: "https://api.invalid/post", Method: "POST", Body: "hello"}, wantBody: "POST api.invalid/post length=5 hello"},
		{name: "upload task", req: request{URL: "https://api.invalid/up", Method: "PUT", Body: "hello", Upload: true}, wantBody: "PUT api.invalid/up length=5 hello"},
		{name: "redirect", req: request{URL: "https://api.invalid/redirect"}, wantBody: "GET api.invalid/landed length=0 "},
		{name: "POST redirected with its body", req: request{URL: "https://api.invalid/redirect-with-body", Method: "POST", Body: "hello"}, wantBody: "POST api.invalid/landed length=5 hello"},
		{name: "POST without the login", req: request{URL: "https://api.invalid/login", Method: "POST", Body: "hello"}, wantBody: "denied"},
		{name: "upload task without the login", req: request{URL: "https://api.invalid/login", Method: "PUT", Body: "hello", Upload: true}, wantBody: "denied"},
		{name: "compressed", req: request{URL: "https://api.invalid/gzip"}, wantBody: "unpacked"},
		{name: "https without caFile", req: request{URL: "https://untrusted.invalid/a"}, wantError: "NSURLErrorDomain -1200"},
	}

	var requests []request
	for _, session := range sessionKinds {
		for _, tt := range tests {
			req := tt.req
			req.Session = session
			requests = append(requests, req)
		}
	}
	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		tt := tests[i%len(tests)]
		if got.Body != tt.wantBody || got.Error != tt.wantError {
			t.Errorf("%s, %s session: got %d %q %q, want %q %q",
				tt.name, requests[i].Session, got.Status, got.Body, got.Error, tt.wantBody, tt.wantError)
		}
	}
	if direct := takeRequests(); len(direct) > 0 {
		t.Errorf("%d proxied requests went to the server directly", len(direct))
	}
}

// Many at once, because a message to the app at the wrong moment turns a followed
// redirect into the redirect response, and that depends on timing.
func TestConcurrentProxiedRedirects(t *testing.T) {
	const followed, refused = `200 "GET api.invalid/landed length=0 "`, `302 "found"`
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [{"url": "*", "proxy": {"url": %q, "caFile": "ca.pem"}}]}`, startProxy(t, ca)),
		map[string]string{"ca.pem": string(ca.pem)})

	type variant struct {
		req  request
		want string
	}
	variants := []variant{
		{request{Session: "delegate", DecideAfterMs: 100}, followed},
		{request{Session: "refusesRedirects"}, refused},
		{request{Session: "refusesRedirects", DecideAfterMs: 100}, refused},
		{request{Session: "taskRefusesRedirects"}, refused},
	}
	for _, session := range sessionKinds {
		variants = append(variants, variant{request{Session: session}, followed})
	}

	var requests []request
	for i := range 40 * len(variants) {
		req := variants[i%len(variants)].req
		req.URL = "https://api.invalid/redirect"
		requests = append(requests, req)
	}
	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		v := variants[i%len(variants)]
		if result := fmt.Sprintf("%d %q", got.Status, got.Body); result != v.want || got.Error != "" || got.Completions != 1 {
			t.Errorf("%+v: got %s %q, %d completions, want %s", v.req, result, got.Error, got.Completions, v.want)
		}
	}
}

func TestProxyStreamsAnUpload(t *testing.T) {
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [{"url": "*", "proxy": {"url": %q, "caFile": "ca.pem"}}]}`, startProxy(t, ca)),
		map[string]string{"ca.pem": string(ca.pem)})

	giveUp := 10_000 // turns a request that would never end into a failed test
	outcomes, _ := send(t, rules,
		request{Session: "delegate", URL: "https://api.invalid/up", Method: "POST", Body: "hello", Stream: true, CancelAfterMs: &giveUp},
		request{Session: "delegate", URL: "https://api.invalid/login", Method: "POST", Body: "hello", Stream: true, CancelAfterMs: &giveUp})

	if got := outcomes[0]; got.Body != "POST api.invalid/up length=-1 hello" || got.Error != "" {
		t.Errorf("got %q %q, want the body streamed without a length", got.Body, got.Error)
	}
	if got := outcomes[1]; got.Error != "NSURLErrorDomain -1021" {
		t.Errorf("a login challenge ended with %d %q %q, want -1021, body stream exhausted", got.Status, got.Body, got.Error)
	}
}

// The app can stream a body slowly and still state its length. Reading it must
// not hold up the thread that serves the other requests.
func TestASlowUploadDoesNotDelayOtherRequests(t *testing.T) {
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [
		{"url": "https://stub.invalid/*", "stub": {"body": "stubbed", "delayMs": 500}},
		{"url": "*", "proxy": {"url": %q, "caFile": "ca.pem"}}
	]}`, startProxy(t, ca)), map[string]string{"ca.pem": string(ca.pem)})

	beforeTheUploadEnds := 2500
	outcomes, _ := send(t, rules,
		request{Session: "delegate", URL: "https://api.invalid/up", Method: "PUT", Body: "hello", Stream: true,
			Headers: map[string]string{"Content-Length": "5"}, StreamAfterMs: 3000},
		request{URL: "https://stub.invalid/a", CancelAfterMs: &beforeTheUploadEnds})

	if got := outcomes[0]; got.Body != "PUT api.invalid/up length=5 hello" || got.Error != "" {
		t.Errorf("upload: got %q %q", got.Body, got.Error)
	}
	if got := outcomes[1]; got.Body != "stubbed" || got.Error != "" {
		t.Errorf("stub: got %q %q, want it before the upload ends", got.Body, got.Error)
	}
}

// The app produces the bodies on a dispatch queue. Uploads that wait on the
// threads of such a queue would keep it from doing so.
func TestManyStreamedUploads(t *testing.T) {
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [{"url": "*", "proxy": {"url": %q, "caFile": "ca.pem"}}]}`, startProxy(t, ca)),
		map[string]string{"ca.pem": string(ca.pem)})

	deadline := 40_000 // far more than needed, also on a busy machine
	var requests []request
	for range 200 {
		requests = append(requests, request{Session: "delegate", URL: "https://api.invalid/up", Method: "PUT", Body: "hello",
			Stream: true, Headers: map[string]string{"Content-Length": "5"}, StreamAfterMs: 500, CancelAfterMs: &deadline})
	}
	outcomes, _ := send(t, rules, requests...)
	failed := 0
	for _, got := range outcomes {
		if got.Body != "PUT api.invalid/up length=5 hello" || got.Error != "" {
			failed++
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d uploads failed or took more than %d ms", failed, len(outcomes), deadline)
	}
}

// caFile lifts App Transport Security for the forwarded request. The app's own
// requests must keep it, or a preview would hide a failure of the real app.
func TestProxyKeepsTransportSecurityForTheApp(t *testing.T) {
	const blocked = "NSURLErrorDomain -1022"
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [
		{"url": "*://api.invalid/*", "proxy": {"url": %[1]q, "caFile": "ca.pem"}},
		{"url": "http://plain.invalid/*", "proxy": {"url": %[1]q}}
	]}`, startProxy(t, ca)), map[string]string{"ca.pem": string(ca.pem)})

	tests := []struct{ name, url, wantBody, wantError string }{
		{"https with caFile", "https://api.invalid/a", "GET api.invalid/a length=0 ", ""},
		{"http without caFile", "http://plain.invalid/a", "", blocked},
		{"unmatched http", "http://unmatched.invalid/a", "", blocked},
	}

	var requests []request
	for _, session := range sessionKinds {
		for _, tt := range tests {
			requests = append(requests, request{Session: session, URL: tt.url})
		}
	}
	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		tt := tests[i%len(tests)]
		if got.Body != tt.wantBody || got.Error != tt.wantError {
			t.Errorf("%s, %s session: got %q %q, want %q %q", tt.name, requests[i].Session, got.Body, got.Error, tt.wantBody, tt.wantError)
		}
	}
}

func TestProxyThatIsDownIsAnError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unused := listener.Addr().String()
	_ = listener.Close()

	server, takeRequests := startServer(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [{"url": "%s/proxied", "proxy": {"url": "http://%s"}}]}`, server, unused), nil)

	outcomes, _ := send(t, rules, request{URL: server + "/proxied"}, request{URL: server + "/other"})

	if got := outcomes[0]; got.Status != 0 || got.Error == "" {
		t.Errorf("got %d %q %q, want an error", got.Status, got.Body, got.Error)
	}
	if got := outcomes[1]; got.Body != "real" {
		t.Errorf("unmatched request got %q %q", got.Body, got.Error)
	}
	for _, r := range takeRequests() {
		if r.URI == "/proxied" {
			t.Error("the request went to the server without the proxy")
		}
	}
}

func TestConcurrentStubs(t *testing.T) {
	const count = 400
	const never = 10 * 60 * 1000 // far beyond the probe's own timeout

	type file struct {
		Rules []map[string]any `json:"rules"`
	}
	var rules file
	requests := make([]request, count)
	for i := range requests {
		delay := i * 7 % 150
		requests[i] = request{Session: sessionKinds[i%len(sessionKinds)], URL: fmt.Sprintf("https://example.invalid/items/%d", i)}
		switch i % 4 {
		case 2: // cancelled while the stub is waiting
			cancelAfter := delay
			requests[i].CancelAfterMs = &cancelAfter
			delay = never
		case 3: // cancelled at about the moment the stub answers
			cancelAfter := delay
			requests[i].CancelAfterMs = &cancelAfter
		}
		rules.Rules = append(rules.Rules, map[string]any{
			"url":  requests[i].URL,
			"stub": map[string]any{"body": fmt.Sprintf("body %d", i), "delayMs": delay},
		})
	}
	data, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}

	outcomes, _ := send(t, writeRules(t, string(data), nil), requests...)
	for i, got := range outcomes {
		answered := got.Error == "" && got.Status == 200 && got.Body == fmt.Sprintf("body %d", i)
		cancelled := got.Error == "NSURLErrorDomain -999"
		ok := map[int]bool{0: answered, 1: answered, 2: cancelled, 3: answered || cancelled}[i%4]
		if got.Completions != 1 || !ok {
			t.Errorf("request %d (case %d): %+v", i, i%4, got)
		}
	}
}

func TestConcurrentProxiedRequests(t *testing.T) {
	const count = 60
	ca := newCertificateAuthority(t)
	rules := writeRules(t, fmt.Sprintf(`{"rules": [{"url": "*", "proxy": {"url": %q, "caFile": "ca.pem"}}]}`, startProxy(t, ca)),
		map[string]string{"ca.pem": string(ca.pem)})

	requests := make([]request, count)
	for i := range requests {
		scheme := []string{"http", "https"}[i%2]
		requests[i] = request{
			Session: sessionKinds[i%len(sessionKinds)],
			Method:  "POST",
			URL:     fmt.Sprintf("%s://api.invalid/items/%d", scheme, i),
			Body:    fmt.Sprintf("payload %02d", i),
		}
		if i%3 == 0 {
			cancelAfter := i
			requests[i].CancelAfterMs = &cancelAfter
		}
	}

	outcomes, _ := send(t, rules, requests...)
	for i, got := range outcomes {
		answered := got.Error == "" && got.Body == fmt.Sprintf("POST api.invalid/items/%d length=10 payload %02d", i, i)
		cancelled := got.Error == "NSURLErrorDomain -999" && requests[i].CancelAfterMs != nil
		if got.Completions != 1 || (!answered && !cancelled) {
			t.Errorf("request %d: %+v", i, got)
		}
	}
}

func TestLogHasOneLinePerInterceptedRequestWithoutSecrets(t *testing.T) {
	server, _ := startServer(t)
	rules := writeRules(t, `{"rules": [
		{"url": "https://*example.invalid/stub", "stub": {"status": 204}},
		{"url": "https://example.invalid/fail", "fail": "timedOut"}
	]}`, nil)

	_, log := send(t, rules,
		request{URL: "https://user:pa55word@example.invalid/stub?token=s3cret#fr4gment", Method: "DELETE"}, //nolint:gosec // G101: made up, the log must not contain it
		request{URL: "https://example.invalid/fail"},
		request{URL: server + "/unmatched"},
	)

	var lines []string
	for line := range strings.Lines(log) {
		if _, message, ok := strings.Cut(line, "[nethook] "); ok {
			lines = append(lines, strings.TrimSpace(message))
		}
	}
	slices.Sort(lines)
	want := []string{
		"DELETE https://example.invalid/stub -> stub 204",
		"GET https://example.invalid/fail -> fail -1001",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("log lines = %q, want %q", lines, want)
	}
	for _, secret := range []string{"pa55word", "s3cret", "fr4gment"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log contains %q:\n%s", secret, log)
		}
	}
}

func TestPlanVariable(t *testing.T) {
	server, takeRequests := startServer(t)
	library := prepare(t, writeRules(t, `{"rules": [{"url": "*", "stub": {}}]}`, nil)).Library

	t.Run("unset leaves the app alone", func(t *testing.T) {
		outcomes, log, err := runProbe(t, []string{"DYLD_INSERT_LIBRARIES=" + library}, []request{{URL: server}})
		if err != nil {
			t.Fatalf("probe: %v\n%s", err, log)
		}
		if outcomes[0].Body != "real" {
			t.Errorf("got %+v, want the server's answer", outcomes[0])
		}
	})

	for name, content := range map[string]string{"missing file": "", "not JSON": "{", "unknown action": `[{"url": "x", "kind": "later", "action": {}}]`} {
		t.Run(name+" ends the app", func(t *testing.T) {
			takeRequests()
			plan := filepath.Join(t.TempDir(), "plan.json")
			if content != "" {
				if err := os.WriteFile(plan, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, log, err := runProbe(t, []string{"DYLD_INSERT_LIBRARIES=" + library, "NETHOOK_PLAN=" + plan}, []request{{URL: server}})
			if err == nil {
				t.Fatal("the app kept running")
			}
			if !strings.Contains(log, "[nethook]") {
				t.Errorf("the log does not say why:\n%s", log)
			}
			if got := takeRequests(); len(got) > 0 {
				t.Error("a request reached the server")
			}
		})
	}
}
