package simulatorserver

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Any website can make the browser of the user send requests to the server.
func TestHTTPRejectsRequestsOfWebsites(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, method, path string
		host               string
		header             http.Header
		want               int
	}{
		{"curl", "POST", "/v1/sessions", "", nil, http.StatusOK},
		{"form of a website", "POST", "/v1/sessions", "", http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}, http.StatusForbidden},
		{"form of a website in an old browser", "POST", "/v1/sessions", "", http.Header{"Origin": {"https://evil.example"}}, http.StatusForbidden},
		{"another server on this Mac", "POST", "/v1/sessions", "", http.Header{"Origin": {"http://127.0.0.1:1"}}, http.StatusForbidden},
		{"page opened by the user", "GET", "/v1/sessions/session-1", "", http.Header{"Sec-Fetch-Site": {"none"}}, http.StatusOK},

		// With DNS rebinding, a website makes its own name point to this Mac. To the browser the
		// requests then go to the website itself, which may also read the answers.
		{"DNS rebinding", "POST", "/v1/sessions", "evil.example:3977", http.Header{"Origin": {"http://evil.example:3977"}, "Sec-Fetch-Site": {"same-origin"}}, http.StatusForbidden},
		{"DNS rebinding to read", "GET", "/v1/sessions/session-1", "evil.example", nil, http.StatusForbidden},
		{"name that only starts like localhost", "GET", "/v1/sessions/session-1", "localhost.evil.example:3977", nil, http.StatusForbidden},
		{"localhost", "GET", "/v1/sessions/session-1", "LocalHost:3977", nil, http.StatusOK},
		{"localhost on the default port", "GET", "/v1/sessions/session-1", "localhost", nil, http.StatusOK},
		{"IPv6", "GET", "/v1/sessions/session-1", "[::1]:3977", nil, http.StatusOK},
		{"IPv6 on the default port", "GET", "/v1/sessions/session-1", "[::1]", nil, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			body := "{}"
			if tt.method == "GET" {
				body = ""
			}
			req, err := http.NewRequestWithContext(t.Context(), tt.method, serveHTTP(t, manager)+tt.path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tt.host
			if tt.header != nil {
				req.Header = tt.header
			}
			if got := do(t, req).status; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
			if calls := manager.recorded(); (len(calls) > 0) != (tt.want == http.StatusOK) {
				t.Errorf("the manager was asked for %+v", calls)
			}
		})
	}
}

// Who lets other machines connect may give the Mac any name. This leaves DNS rebinding possible there,
// which the README says.
func TestHTTPAcceptsNamesFromTheNetwork(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "http://mac.local:3977/v1/health", nil)
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(192, 168, 1, 2), Port: 3977}))
	rec := httptest.NewRecorder()
	NewHTTPServer(newFakeManager(), "test").Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d", rec.Code)
	}
}
