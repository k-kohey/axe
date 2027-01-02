package simruntime

import (
	"context"
	"sync"
)

type Session struct {
	mu           sync.Mutex
	id           string
	deviceUDID   string
	deviceType   string
	runtime      string
	state        SessionState
	bundleID     string
	screenWidth  int
	screenHeight int
	cancel       context.CancelFunc

	// What the session took over from an earlier one and has not proven to work yet.
	reusedDevice bool   // the simulator was running already
	reusedApp    string // path of the app that was not installed because it was there

	device *scrollableDevice // nil while the session is not connected to its simulator

	subscribers  map[chan Event]struct{}
	eventsClosed bool
}

func newSession(id, deviceType, runtime string, cancel context.CancelFunc) *Session {
	return &Session{
		id:          id,
		deviceType:  deviceType,
		runtime:     runtime,
		state:       SessionStarting,
		cancel:      cancel,
		subscribers: make(map[chan Event]struct{}),
	}
}

func (s *Session) info() *SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &SessionInfo{
		ID:           s.id,
		DeviceUDID:   s.deviceUDID,
		DeviceType:   s.deviceType,
		Runtime:      s.runtime,
		State:        s.state,
		BundleID:     s.bundleID,
		ScreenWidth:  s.screenWidth,
		ScreenHeight: s.screenHeight,
	}
}

func (s *Session) setState(state SessionState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
}

func (s *Session) setBundleID(bundleID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bundleID = bundleID
}

func (s *Session) setDevice(udid string, reused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deviceUDID = udid
	s.reusedDevice = reused
}

func (s *Session) reusesDevice() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reusedDevice
}

func (s *Session) setReusedDevice(reused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reusedDevice = reused
}

func (s *Session) reusedAppPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reusedApp
}

func (s *Session) setReusedAppPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reusedApp = path
}

func (s *Session) connect(device *scrollableDevice) {
	width, height := device.Size()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.device = device
	s.screenWidth = width
	s.screenHeight = height
}

// disconnect returns an error if the simulator may not work anymore.
func (s *Session) disconnect() error {
	s.mu.Lock()
	device := s.device
	s.device = nil
	s.mu.Unlock()
	if device == nil {
		return nil
	}
	return device.Stop()
}

// connectedDevice returns nil while the session is not connected to its simulator.
func (s *Session) connectedDevice() *scrollableDevice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.device
}

// works reports whether the simulator proved to work by launching an app, in this session or
// in the one that left it running, and is still there.
func (s *Session) works() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bundleID == "" && !s.reusedDevice || s.device == nil {
		return false
	}
	select {
	case <-s.device.Done():
		return false
	default:
		return true
	}
}

func (s *Session) publish(event Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eventsClosed {
		return
	}
	for ch := range s.subscribers {
		select {
		case ch <- event:
		default:
		}
	}
}

func (s *Session) subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, 16)
	s.mu.Lock()
	if s.eventsClosed {
		close(ch)
		s.mu.Unlock()
		return ch
	}
	s.subscribers[ch] = struct{}{}
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
		s.mu.Unlock()
	}()
	return ch
}

func (s *Session) closeEvents() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eventsClosed {
		return
	}
	s.eventsClosed = true
	for ch := range s.subscribers {
		close(ch)
	}
	s.subscribers = nil
}
