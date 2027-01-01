package simruntime

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/idb"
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
	ctx          context.Context // ends with the session
	cancel       context.CancelFunc

	// What the session took over from an earlier one and has not proven to work yet.
	reusedDevice bool   // the simulator was running already
	reusedApp    string // path of the app that was not installed because it was there

	idbCompanion companion
	client       idb.IDBClient

	subscribers  map[chan Event]struct{}
	eventsClosed bool

	activeHIDStream idb.HIDStream
	lastMoveTime    time.Time
}

func newSession(ctx context.Context, id, deviceType, runtime string, cancel context.CancelFunc) *Session {
	return &Session{
		id:          id,
		deviceType:  deviceType,
		runtime:     runtime,
		state:       SessionStarting,
		ctx:         ctx,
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

func (s *Session) connectIDB(companion companion, client idb.IDBClient, width, height int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idbCompanion = companion
	s.client = client
	s.screenWidth = width
	s.screenHeight = height
}

func (s *Session) disconnectIDB() {
	s.mu.Lock()
	companion, client := s.idbCompanion, s.client
	s.idbCompanion, s.client = nil, nil
	s.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	if companion != nil {
		_ = companion.Stop()
	}
}

func (s *Session) isConnectedTo(companion companion) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idbCompanion == companion
}

// idbClient returns nil while the session is not connected to its simulator.
func (s *Session) idbClient() idb.IDBClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// works reports whether the simulator proved to work by launching an app, in this session or
// in the one that left it running, and is still there.
func (s *Session) works() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bundleID == "" && !s.reusedDevice || s.idbCompanion == nil {
		return false
	}
	select {
	case <-s.idbCompanion.Done():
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

func (s *Session) sendInput(ctx context.Context, input InputEvent) error {
	client := s.idbClient()
	if client == nil {
		return fmt.Errorf("session is not ready for input")
	}
	switch {
	case input.Text != "":
		return client.Text(ctx, input.Text)
	case input.Tap != nil:
		return client.Tap(ctx, input.Tap.X*float64(s.screenWidth), input.Tap.Y*float64(s.screenHeight))
	case input.Swipe != nil:
		return client.Swipe(ctx,
			input.Swipe.StartX*float64(s.screenWidth),
			input.Swipe.StartY*float64(s.screenHeight),
			input.Swipe.EndX*float64(s.screenWidth),
			input.Swipe.EndY*float64(s.screenHeight),
			input.Swipe.DurationSeconds,
		)
	case input.TouchDown != nil:
		return s.touchDown(client, input.TouchDown)
	case input.TouchMove != nil:
		return s.touchMove(client, input.TouchMove)
	case input.TouchUp != nil:
		return s.touchUp(client, input.TouchUp)
	default:
		return nil
	}
}

func (s *Session) touchDown(client idb.IDBClient, p *Point) error {
	s.mu.Lock()
	old := s.activeHIDStream
	s.activeHIDStream = nil
	s.mu.Unlock()
	if old != nil {
		_, _ = old.CloseAndRecv()
	}
	// The next events of the touch use the stream too. In a server, each comes with a context of its
	// own, which ends with the request.
	stream, err := client.OpenHIDStream(s.ctx)
	if err != nil {
		return err
	}
	if err := client.TouchDown(stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight)); err != nil {
		_, _ = stream.CloseAndRecv()
		return err
	}
	s.mu.Lock()
	s.activeHIDStream = stream
	s.mu.Unlock()
	return nil
}

func (s *Session) touchMove(client idb.IDBClient, p *Point) error {
	s.mu.Lock()
	stream := s.activeHIDStream
	now := time.Now()
	throttled := now.Sub(s.lastMoveTime) < 16*time.Millisecond
	if !throttled {
		s.lastMoveTime = now
	}
	s.mu.Unlock()
	if stream == nil || throttled {
		return nil
	}
	return client.TouchMove(stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight))
}

func (s *Session) touchUp(client idb.IDBClient, p *Point) error {
	s.mu.Lock()
	stream := s.activeHIDStream
	s.activeHIDStream = nil
	s.mu.Unlock()
	if stream == nil {
		return nil
	}
	return client.TouchUp(stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight))
}
