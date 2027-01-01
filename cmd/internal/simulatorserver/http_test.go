package simulatorserver

import (
	"net/http"
	"testing"
)

func TestHTTPRejectsWrongRequests(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"health is read only", "POST", "/v1/health", "", http.StatusMethodNotAllowed},
		{"devices are read only", "POST", "/v1/devices", "", http.StatusMethodNotAllowed},
		{"sessions cannot be listed", "GET", "/v1/sessions", "", http.StatusMethodNotAllowed},
		{"a session cannot be posted to", "POST", "/v1/sessions/session-1", "{}", http.StatusMethodNotAllowed},
		{"input has to be posted", "GET", "/v1/sessions/session-1/input", "", http.StatusMethodNotAllowed},
		{"install has to be posted", "GET", "/v1/sessions/session-1/install", "", http.StatusMethodNotAllowed},
		{"launch has to be posted", "GET", "/v1/sessions/session-1/launch", "", http.StatusMethodNotAllowed},
		{"terminate has to be posted", "GET", "/v1/sessions/session-1/terminate", "", http.StatusMethodNotAllowed},
		{"events are read only", "POST", "/v1/sessions/session-1/events", "", http.StatusMethodNotAllowed},
		{"video is read only", "POST", "/v1/sessions/session-1/video", "", http.StatusMethodNotAllowed},

		{"session without id", "GET", "/v1/sessions/", "", http.StatusNotFound},
		{"unknown resource", "GET", "/v1/sessions/session-1/nope", "", http.StatusNotFound},
		{"too long path", "POST", "/v1/sessions/session-1/launch/now", "{}", http.StatusNotFound},
		{"unknown path", "GET", "/", "", http.StatusNotFound},

		{"create without JSON", "POST", "/v1/sessions", "", http.StatusBadRequest},
		{"create with broken JSON", "POST", "/v1/sessions", `{"deviceType":`, http.StatusBadRequest},
		{"input with broken JSON", "POST", "/v1/sessions/session-1/input", "tap", http.StatusBadRequest},
		{"install with broken JSON", "POST", "/v1/sessions/session-1/install", "[]", http.StatusBadRequest},
		{"launch with a wrong type", "POST", "/v1/sessions/session-1/launch", `{"bundleId":1}`, http.StatusBadRequest},
		{"terminate with broken JSON", "POST", "/v1/sessions/session-1/terminate", "{", http.StatusBadRequest},

		{"input without an event", "POST", "/v1/sessions/session-1/input", `{}`, http.StatusBadRequest},
		{"input with a misspelled event", "POST", "/v1/sessions/session-1/input", `{"input":{"tpa":{"x":0.5,"y":0.5}}}`, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			if got := send(t, serveHTTP(t, manager), tt.method, tt.path, tt.body).StatusCode; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
			if calls := manager.recorded(); len(calls) > 0 {
				t.Errorf("the manager was asked for %+v", calls)
			}
		})
	}
}
