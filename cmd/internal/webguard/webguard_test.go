package webguard

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Any website can make the browser of the user send requests to the server.
func TestRejectWebsites(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, method string
		host         string
		header       http.Header
		want         int
	}{
		{"curl", "POST", "", nil, http.StatusOK},
		{"form of a website", "POST", "", http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}, http.StatusForbidden},
		{"form of a website in an old browser", "POST", "", http.Header{"Origin": {"https://evil.example"}}, http.StatusForbidden},
		{"another server on this Mac", "POST", "", http.Header{"Origin": {"http://127.0.0.1:1"}}, http.StatusForbidden},
		{"page opened by the user", "GET", "", http.Header{"Sec-Fetch-Site": {"none"}}, http.StatusOK},

		// With DNS rebinding, a website makes its own name point to this Mac. To the browser the
		// requests then go to the website itself, which may also read the answers.
		{"DNS rebinding", "POST", "evil.example:3977", http.Header{"Origin": {"http://evil.example:3977"}, "Sec-Fetch-Site": {"same-origin"}}, http.StatusForbidden},
		{"DNS rebinding to read", "GET", "evil.example", nil, http.StatusForbidden},
		{"name that only starts like localhost", "GET", "localhost.evil.example:3977", nil, http.StatusForbidden},
		{"localhost", "GET", "LocalHost:3977", nil, http.StatusOK},
		{"localhost on the default port", "GET", "localhost", nil, http.StatusOK},
		{"IPv6", "GET", "[::1]:3977", nil, http.StatusOK},
		{"IPv6 on the default port", "GET", "[::1]", nil, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var called atomic.Bool
			server := httptest.NewServer(RejectWebsites(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called.Store(true) })))
			defer server.Close()
			req, err := http.NewRequestWithContext(t.Context(), tt.method, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tt.host
			if tt.header != nil {
				req.Header = tt.header
			}
			resp, err := http.DefaultClient.Do(req) //nolint:gosec // the URL is that of the server in this test
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.want || called.Load() != (tt.want == http.StatusOK) {
				t.Errorf("status = %d, want %d; the server was asked: %t", resp.StatusCode, tt.want, called.Load())
			}
		})
	}
}

// Who lets other machines connect may give the Mac any name. This leaves DNS rebinding possible there,
// which the README says.
func TestRejectWebsites_AcceptsNamesFromTheNetwork(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "http://mac.local:3977/", nil)
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(192, 168, 1, 2), Port: 3977}))
	rec := httptest.NewRecorder()
	RejectWebsites(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d", rec.Code)
	}
}
