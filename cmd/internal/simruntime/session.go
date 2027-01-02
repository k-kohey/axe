package simruntime

import (
	"context"
	"errors"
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

	touch *touch // the finger on the screen, or nil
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
		err := client.Text(ctx, input.Text)
		if errors.Is(err, idb.ErrNoKey) {
			return fmt.Errorf("%w: %w", ErrInvalidArgument, err)
		}
		return err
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
		return s.touchDown(ctx, client, input.TouchDown)
	case input.TouchMove != nil:
		return s.touchMove(ctx, client, input.TouchMove)
	case input.TouchUp != nil:
		return s.touchUp(ctx, client, input.TouchUp)
	default:
		return nil
	}
}

// touch is a finger on the screen. All its events use one stream, which outlives the requests that
// they come with.
type touch struct {
	stream idb.HIDStream
	end    context.CancelFunc

	// Under the lock of the session:
	movedAt time.Time
	skipped *Point // where the finger has gone since then
}

// minMoveInterval limits how often the finger moves, because the simulator does not show more.
const minMoveInterval = 16 * time.Millisecond

// answerTimeout is how long an event may take after the client has stopped waiting for it.
const answerTimeout = time.Second

// endWith ends the touch if ctx ends and the returned function is not called soon after. A simulator
// that hangs does not answer, so that an event would otherwise wait until the end of the session.
// But a client that does not wait for answers still wants its events to arrive.
func (t *touch) endWith(ctx context.Context) (release func()) {
	released := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-released:
		case <-time.After(answerTimeout):
			t.end()
		}
	})
	return func() {
		stop()
		close(released)
	}
}

// setTouch replaces the finger on the screen and returns the one before, or nil.
func (s *Session) setTouch(t *touch) (old *touch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, s.touch = s.touch, t
	return old
}

func (s *Session) touchDown(ctx context.Context, client idb.IDBClient, p *Point) error {
	if old := s.setTouch(nil); old != nil {
		defer old.end()
		defer old.endWith(ctx)()
		_, _ = old.stream.CloseAndRecv()
	}
	streamCtx, end := context.WithCancel(s.ctx)
	t := &touch{end: end}
	defer t.endWith(ctx)()
	stream, err := client.OpenHIDStream(streamCtx)
	if err != nil {
		end()
		return err
	}
	t.stream = stream
	if err := client.TouchDown(stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight)); err != nil {
		end()
		return err
	}
	if other := s.setTouch(t); other != nil {
		other.end() // of a request that ran at the same time
	}
	return nil
}

func (s *Session) touchMove(ctx context.Context, client idb.IDBClient, p *Point) error {
	s.mu.Lock()
	t, now := s.touch, time.Now()
	if t == nil {
		s.mu.Unlock()
		return nil
	}
	if now.Sub(t.movedAt) < minMoveInterval {
		t.skipped = p
		s.mu.Unlock()
		return nil
	}
	t.movedAt, t.skipped = now, nil
	s.mu.Unlock()
	defer t.endWith(ctx)()
	return client.TouchMove(t.stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight))
}

func (s *Session) touchUp(ctx context.Context, client idb.IDBClient, p *Point) error {
	t := s.setTouch(nil)
	if t == nil {
		return nil
	}
	defer t.end()
	defer t.endWith(ctx)()
	s.mu.Lock()
	last := t.skipped
	s.mu.Unlock()
	if last != nil { // a quick drag could otherwise end before it has moved far enough to scroll
		if err := client.TouchMove(t.stream, last.X*float64(s.screenWidth), last.Y*float64(s.screenHeight)); err != nil {
			return err
		}
	}
	return client.TouchUp(t.stream, p.X*float64(s.screenWidth), p.Y*float64(s.screenHeight))
}
