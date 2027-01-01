package simulatorserver

import (
	"context"
	"sync"

	"github.com/k-kohey/axe/internal/simruntime"
)

// fakeManager records what the server asks for. Every method fails with err if it is set.
type fakeManager struct {
	devices []simruntime.DeviceType
	session *simruntime.SessionInfo
	events  chan simruntime.Event
	frames  chan simruntime.VideoFrame
	err     error

	// block makes CreateSession wait for the end of its context.
	block bool

	mu    sync.Mutex
	calls []any

	// Gets the context of each stream and of each blocked CreateSession.
	started chan context.Context
	// Gets the error of the context that Shutdown has for its work.
	shutdown chan error
}

type (
	createCall struct {
		req simruntime.CreateSessionRequest
	}
	getCall     struct{ id string }
	stopCall    struct{ id string }
	installCall struct{ id, appPath string }
	launchCall  struct {
		id, bundleID string
		env          map[string]string
		args         []string
	}
	terminateCall struct{ id, bundleID string }
	inputCall     struct {
		id    string
		input simruntime.InputEvent
	}
	eventsCall struct{ id string }
	videoCall  struct {
		id  string
		fps int
	}
)

func newFakeManager() *fakeManager {
	return &fakeManager{
		devices: []simruntime.DeviceType{{
			Identifier: "com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro",
			Name:       "iPhone 16 Pro",
			Runtimes: []simruntime.Runtime{{
				Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-18-2",
				Name:       "iOS 18.2",
			}},
		}},
		session: &simruntime.SessionInfo{
			ID:           "session-1",
			DeviceUDID:   "UDID-1",
			DeviceType:   "device-type",
			Runtime:      "runtime",
			State:        simruntime.SessionRunning,
			BundleID:     "com.example.App",
			ScreenWidth:  390,
			ScreenHeight: 844,
		},
		events:   make(chan simruntime.Event, 4),
		frames:   make(chan simruntime.VideoFrame, 4),
		started:  make(chan context.Context, 4),
		shutdown: make(chan error, 1),
	}
}

func (m *fakeManager) record(call any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	return m.err
}

func (m *fakeManager) recorded() []any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *fakeManager) ListDevices(context.Context) ([]simruntime.DeviceType, error) {
	return m.devices, m.err
}

func (m *fakeManager) CreateSession(ctx context.Context, req simruntime.CreateSessionRequest) (*simruntime.SessionInfo, error) {
	if m.block {
		m.started <- ctx
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return m.session, m.record(createCall{req})
}

func (m *fakeManager) GetSession(id string) (*simruntime.SessionInfo, error) {
	return m.session, m.record(getCall{id})
}

func (m *fakeManager) StopSession(_ context.Context, id string) error {
	return m.record(stopCall{id})
}

func (m *fakeManager) StartOver(context.Context, string) (bool, error) {
	panic("not part of the API")
}

func (m *fakeManager) InstallApp(_ context.Context, id, appPath string) error {
	return m.record(installCall{id, appPath})
}

func (m *fakeManager) LaunchApp(_ context.Context, id, bundleID string, env map[string]string, args []string) (int, error) {
	return 42, m.record(launchCall{id, bundleID, env, args})
}

func (m *fakeManager) TerminateApp(_ context.Context, id, bundleID string) error {
	return m.record(terminateCall{id, bundleID})
}

func (m *fakeManager) SendInput(_ context.Context, id string, input simruntime.InputEvent) error {
	return m.record(inputCall{id, input})
}

func (m *fakeManager) Screenshot(context.Context, string) ([]byte, error) {
	panic("not part of the API")
}

func (m *fakeManager) SubscribeEvents(ctx context.Context, id string) (<-chan simruntime.Event, error) {
	m.started <- ctx
	return m.events, m.record(eventsCall{id})
}

func (m *fakeManager) WatchVideo(ctx context.Context, id string, fps int) (<-chan simruntime.VideoFrame, error) {
	m.started <- ctx
	return m.frames, m.record(videoCall{id, fps})
}

func (m *fakeManager) Shutdown(ctx context.Context) {
	m.shutdown <- ctx.Err()
}
