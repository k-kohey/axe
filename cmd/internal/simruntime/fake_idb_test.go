package simruntime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/k-kohey/axe/internal/idb"
	pb "github.com/k-kohey/axe/internal/idb/idbproto"
)

const textWithoutKeys = "あ"

// fakeIDBClient is a connection to a simulator with a screen of 390 x 844 points.
type fakeIDBClient struct {
	companion  *fakeCompanion
	screenSize func(context.Context) error

	mu      sync.Mutex
	closed  bool
	inputs  []string
	downErr error  // of the next TouchDown
	onOpen  func() // called once, while a stream is being opened
	hangs   bool   // takes touches, but never ends a stream, and sends no screenshot
	streams []*fakeHIDStream

	fps    int
	frames chan []byte // frames of the simulator, which the test sends
}

func (c *fakeIDBClient) ScreenSize(ctx context.Context) (int, int, error) {
	if err := c.screenSize(ctx); err != nil {
		return 0, 0, err
	}
	return 390, 844, nil
}

func (c *fakeIDBClient) VideoStream(ctx context.Context, fps int) (<-chan []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fps = fps
	c.frames = make(chan []byte)
	out := make(chan []byte, 4)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.companion.Done():
				return
			case frame := <-c.frames:
				select {
				case out <- frame:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func (c *fakeIDBClient) record(format string, args ...any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inputs = append(c.inputs, fmt.Sprintf(format, args...))
	return nil
}

func (c *fakeIDBClient) Tap(_ context.Context, x, y float64) error {
	return c.record("tap %g,%g", x, y)
}

func (c *fakeIDBClient) Swipe(_ context.Context, startX, startY, endX, endY, seconds float64) error {
	return c.record("swipe %g,%g to %g,%g in %gs", startX, startY, endX, endY, seconds)
}

func (c *fakeIDBClient) Text(_ context.Context, text string) error {
	if text == textWithoutKeys {
		return fmt.Errorf("cannot type: %w", idb.ErrNoKey)
	}
	return c.record("text %s", text)
}

func (c *fakeIDBClient) Screenshot(ctx context.Context) ([]byte, error) {
	if c.hangs {
		<-ctx.Done()
		return nil, errors.New("rpc error")
	}
	return []byte("png"), nil
}

// OpenHIDStream returns a stream that ends with ctx, as one of gRPC does.
func (c *fakeIDBClient) OpenHIDStream(ctx context.Context) (idb.HIDStream, error) {
	if onOpen := c.onOpen; onOpen != nil {
		c.onOpen = nil
		onOpen()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stream := &fakeHIDStream{ctx: ctx, hangs: c.hangs}
	c.streams = append(c.streams, stream)
	return stream, nil
}

func (c *fakeIDBClient) TouchDown(stream idb.HIDStream, x, y float64) error {
	c.mu.Lock()
	err := c.downErr
	c.downErr = nil
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.touch(stream, "down", x, y)
}

func (c *fakeIDBClient) TouchMove(stream idb.HIDStream, x, y float64) error {
	return c.touch(stream, "move", x, y)
}

func (c *fakeIDBClient) TouchUp(stream idb.HIDStream, x, y float64) error {
	err := c.touch(stream, "up", x, y)
	_, closeErr := stream.CloseAndRecv()
	return cmp.Or(err, closeErr)
}

func (c *fakeIDBClient) touch(stream idb.HIDStream, kind string, x, y float64) error {
	s := stream.(*fakeHIDStream)
	if s.closed {
		return errors.New("the stream is closed")
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return c.record("%s %g,%g", kind, x, y)
}

func (c *fakeIDBClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

func (c *fakeIDBClient) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

type fakeHIDStream struct {
	idb.HIDStream
	ctx    context.Context
	hangs  bool
	closed bool
}

func (s *fakeHIDStream) CloseAndRecv() (*pb.HIDResponse, error) {
	s.closed = true
	if s.hangs {
		<-s.ctx.Done()
		return nil, s.ctx.Err()
	}
	return nil, nil
}
