package simulatorserver

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/simruntime"
)

// The cases are those of webguard. This shows that the server is behind it.
func TestHTTPRejectsWebsites(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, serveHTTP(t, manager)+"/v1/sessions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")
	if got := do(t, req).status; got != http.StatusForbidden {
		t.Errorf("status = %d, want %d", got, http.StatusForbidden)
	}
	if calls := manager.recorded(); len(calls) > 0 {
		t.Errorf("the manager was asked for %+v", calls)
	}
}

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

		{"create with too much data", "POST", "/v1/sessions", strings.Repeat(" ", 5<<20) + "{}", http.StatusRequestEntityTooLarge},

		{"input without an event", "POST", "/v1/sessions/session-1/input", `{}`, http.StatusBadRequest},
		{"input with a misspelled event", "POST", "/v1/sessions/session-1/input", `{"input":{"tpa":{"x":0.5,"y":0.5}}}`, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			if got := send(t, serveHTTP(t, manager), tt.method, tt.path, tt.body).status; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
			if calls := manager.recorded(); len(calls) > 0 {
				t.Errorf("the manager was asked for %+v", calls)
			}
		})
	}
}

func TestHTTPActsOnTheSessionInThePath(t *testing.T) {
	t.Parallel()
	for resource, want := range map[string]any{
		"input":     inputCall{"session-1", simruntime.InputEvent{Text: "a"}},
		"install":   installCall{"session-1", "/tmp/App.app"},
		"launch":    launchCall{"session-1", "com.example.App", nil, nil},
		"terminate": terminateCall{"session-1", "com.example.App"},
	} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			body := `{"sessionId":"session-2","bundleId":"com.example.App","appPath":"/tmp/App.app","input":{"text":{"value":"a"}}}`
			resp := send(t, serveHTTP(t, manager), "POST", "/v1/sessions/session-1/"+resource, body)
			if got := manager.recorded(); resp.status != http.StatusOK || !reflect.DeepEqual(got, []any{want}) {
				t.Errorf("status = %d, manager calls = %+v, want %+v", resp.status, got, want)
			}
		})
	}
}
