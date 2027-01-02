package idb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/idb/idbproto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeCompanion answers like idb_companion.
type fakeCompanion struct {
	pb.UnimplementedCompanionServiceServer

	target     *pb.TargetDescription
	screenshot []byte
	refusal    error         // of a gesture, after its first event
	gestures   chan []string // the events of each gesture that was completed

	frames      [][]byte
	endless     bool // repeats the last frame until the client ends the stream
	ignoresStop bool
	video       chan *pb.VideoStreamRequest_Start
	videoEnded  chan string // tells how the client ended it
}

func newFakeCompanion() *fakeCompanion {
	return &fakeCompanion{
		gestures:   make(chan []string, 10),
		video:      make(chan *pb.VideoStreamRequest_Start, 1),
		videoEnded: make(chan string, 1),
	}
}

// connect starts the server and returns a client for it.
func (s *fakeCompanion) connect(t *testing.T) *Client {
	t.Helper()
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterCompanionServiceServer(server, s)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return newTestClient(t, listener.Addr().String())
}

func newTestClient(t *testing.T, address string) *Client {
	t.Helper()
	client, err := NewClient(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func (s *fakeCompanion) Describe(context.Context, *pb.TargetDescriptionRequest) (*pb.TargetDescriptionResponse, error) {
	return &pb.TargetDescriptionResponse{TargetDescription: s.target}, nil
}

func (s *fakeCompanion) Screenshot(context.Context, *pb.ScreenshotRequest) (*pb.ScreenshotResponse, error) {
	return &pb.ScreenshotResponse{ImageData: s.screenshot}, nil
}

func (s *fakeCompanion) Hid(stream grpc.ClientStreamingServer[pb.HIDEvent, pb.HIDResponse]) error {
	var events []string
	for {
		event, err := stream.Recv()
		if err != nil {
			break
		}
		if s.refusal != nil {
			return s.refusal
		}
		events = append(events, describe(event))
	}
	if stream.Context().Err() == nil {
		s.gestures <- events
	}
	return stream.SendAndClose(&pb.HIDResponse{})
}

func describe(event *pb.HIDEvent) string {
	point := func(p *pb.Point) string { return fmt.Sprintf("%v,%v", p.GetX(), p.GetY()) }
	if swipe := event.GetSwipe(); swipe != nil {
		return fmt.Sprintf("swipe %s to %s in %vs", point(swipe.GetStart()), point(swipe.GetEnd()), swipe.GetDuration())
	}
	press := event.GetPress()
	if touch := press.GetAction().GetTouch(); touch != nil {
		return fmt.Sprintf("touch %s %v", point(touch.GetPoint()), press.GetDirection())
	}
	return fmt.Sprintf("key %d %v", press.GetAction().GetKey().GetKeycode(), press.GetDirection())
}

func (s *fakeCompanion) VideoStream(stream grpc.BidiStreamingServer[pb.VideoStreamRequest, pb.VideoStreamResponse]) error {
	request, err := stream.Recv()
	if err != nil {
		return err
	}
	s.video <- request.GetStart()
	send := func(data []byte) error {
		return stream.Send(&pb.VideoStreamResponse{Output: &pb.VideoStreamResponse_Payload{
			Payload: &pb.Payload{Source: &pb.Payload_Data{Data: data}},
		}})
	}
	for _, frame := range s.frames {
		if err := send(frame); err != nil {
			return err
		}
	}
	if !s.endless {
		return nil
	}
	end := make(chan string, 1)
	go func() {
		request, err := stream.Recv()
		if request.GetStop() != nil {
			if s.ignoresStop {
				return
			}
			end <- "stop"
		} else {
			end <- fmt.Sprint(err)
		}
	}()
	for {
		select {
		case how := <-end:
			s.videoEnded <- how
			return nil
		default:
		}
		if err := send(s.frames[len(s.frames)-1]); err != nil {
			s.videoEnded <- "canceled"
			return err
		}
	}
}

func TestScreenSize(t *testing.T) {
	t.Parallel()
	companion := newFakeCompanion()
	companion.target = &pb.TargetDescription{ScreenDimensions: &pb.ScreenDimensions{
		Width: 1170, Height: 2532, WidthPoints: 390, HeightPoints: 844,
	}}
	if w, h, err := companion.connect(t).ScreenSize(t.Context()); w != 390 || h != 844 || err != nil {
		t.Errorf("ScreenSize() = %d, %d, %v, want 390, 844", w, h, err)
	}

	// Zero would put every touch into the corner.
	for _, target := range []*pb.TargetDescription{nil, {}} {
		companion := newFakeCompanion()
		companion.target = target
		if w, h, err := companion.connect(t).ScreenSize(t.Context()); err == nil {
			t.Errorf("ScreenSize() = %d, %d for %v, want an error", w, h, target)
		}
	}
}

func TestScreenshot(t *testing.T) {
	t.Parallel()
	companion := newFakeCompanion()
	companion.screenshot = []byte("picture")
	if got, err := companion.connect(t).Screenshot(t.Context()); string(got) != "picture" || err != nil {
		t.Errorf("Screenshot() = %q, %v", got, err)
	}
}

func drag(ctx context.Context, c *Client) error {
	stream, err := c.OpenHIDStream(ctx)
	if err != nil {
		return err
	}
	if err := c.TouchDown(stream, 1, 2); err != nil {
		return err
	}
	if err := c.TouchMove(stream, 3, 4); err != nil {
		return err
	}
	return c.TouchUp(stream, 5, 6)
}

var gestures = []struct {
	name string
	do   func(context.Context, *Client) error
	want []string
}{
	{"tap", func(ctx context.Context, c *Client) error { return c.Tap(ctx, 1.5, 2) },
		[]string{"touch 1.5,2 DOWN", "touch 1.5,2 UP"}},
	{"swipe", func(ctx context.Context, c *Client) error { return c.Swipe(ctx, 1, 2, 3, 4, 0.5) },
		[]string{"swipe 1,2 to 3,4 in 0.5s"}},
	// idb_companion takes another DOWN for a move.
	{"drag", drag, []string{"touch 1,2 DOWN", "touch 3,4 DOWN", "touch 5,6 UP"}},
	{"text", func(ctx context.Context, c *Client) error { return c.Text(ctx, "a B?") }, []string{
		"key 4 DOWN", "key 4 UP",
		"key 44 DOWN", "key 44 UP",
		"key 225 DOWN", "key 5 DOWN", "key 5 UP", "key 225 UP",
		"key 225 DOWN", "key 56 DOWN", "key 56 UP", "key 225 UP",
	}},
}

func TestGestures(t *testing.T) {
	t.Parallel()
	for _, tt := range gestures {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			companion := newFakeCompanion()
			if err := tt.do(t.Context(), companion.connect(t)); err != nil {
				t.Fatal(err)
			}
			if got := <-companion.gestures; !slices.Equal(got, tt.want) {
				t.Errorf("events = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGestures_Refused(t *testing.T) {
	t.Parallel()
	const reason = "SimulatorKit is required for HID interactions"
	for _, tt := range gestures {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			companion := newFakeCompanion()
			companion.refusal = status.Error(codes.Internal, reason)
			client := companion.connect(t)
			// Whether an event or the end of the gesture meets the refusal depends on the timing.
			for range 20 {
				if err := tt.do(t.Context(), client); err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "brew upgrade") {
					t.Fatalf("error = %v, want the reason %q and what helps", err, reason)
				}
			}
		})
	}
}

func TestTouch_RefusedInTheMeantime(t *testing.T) {
	t.Parallel()
	const reason = "SimulatorKit is required for HID interactions"
	for name, touch := range map[string]func(*Client, HIDStream) error{
		"down": func(c *Client, s HIDStream) error { return c.TouchDown(s, 1, 2) },
		"move": func(c *Client, s HIDStream) error { return c.TouchMove(s, 1, 2) },
		"up":   func(c *Client, s HIDStream) error { return c.TouchUp(s, 1, 2) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			companion := newFakeCompanion()
			companion.refusal = status.Error(codes.Internal, reason)
			client := companion.connect(t)
			stream, err := client.OpenHIDStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// Events are sent without waiting for an answer, so the refusal shows up in a later one.
			for deadline := time.Now().Add(10 * time.Second); err == nil && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				err = touch(client, stream)
			}
			if err == nil || !strings.Contains(err.Error(), reason) {
				t.Errorf("error = %v, want the reason %q", err, reason)
			}
		})
	}
}

func TestText_UnknownCharacter(t *testing.T) {
	t.Parallel()
	companion := newFakeCompanion()
	client := companion.connect(t)
	if err := client.Text(t.Context(), "aあ"); !errors.Is(err, ErrNoKey) || !strings.Contains(err.Error(), "あ") {
		t.Errorf("error = %v, want ErrNoKey with the character", err)
	}
	if err := client.Text(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	if got := <-companion.gestures; !slices.Equal(got, []string{"key 5 DOWN", "key 5 UP"}) {
		t.Errorf("typed %q before the text that can be typed", got)
	}
}

func TestKeyForCoversASCII(t *testing.T) {
	t.Parallel()
	type stroke struct {
		key   uint64
		shift bool
	}
	seen := map[stroke]rune{}
	for ch := ' '; ch <= '~'; ch++ {
		key, shift, ok := keyFor(ch)
		if !ok {
			t.Errorf("no key for %q", ch)
			continue
		}
		if other, dup := seen[stroke{key, shift}]; dup {
			t.Errorf("%q and %q have the same key", other, ch)
		}
		seen[stroke{key, shift}] = ch
	}
}

func TestVideoStream(t *testing.T) {
	t.Parallel()
	large := bytes.Repeat([]byte{7}, 6<<20) // as of an iPad
	companion := newFakeCompanion()
	companion.frames = [][]byte{[]byte("first"), {}, large, []byte("last")}

	frames, err := companion.connect(t).VideoStream(t.Context(), 15)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]byte{[]byte("first"), large, []byte("last")} {
		if got := <-frames; !bytes.Equal(got, want) {
			t.Errorf("frame of %d bytes, want %d", len(got), len(want))
		}
	}
	if frame, ok := <-frames; ok {
		t.Errorf("frame of %d bytes after the end of the stream", len(frame))
	}
	start := <-companion.video
	if start.GetFps() != 15 || start.GetFormat() != pb.VideoStreamRequest_RBGA || start.GetScaleFactor() != 0.5 {
		t.Errorf("requested %v, want 15 frames per second of raw pixels at half the size", start)
	}
}

func TestVideoStream_Canceled(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		read        int // frames before it is canceled
		ignoresStop bool
		want        string
	}{
		{"while reading", 10, false, "stop"},
		{"without reading", 0, false, "stop"},
		{"idb_companion does not react", 0, true, "canceled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			companion := newFakeCompanion()
			companion.frames, companion.endless, companion.ignoresStop = [][]byte{[]byte("frame")}, true, tt.ignoresStop
			client := companion.connect(t)
			if tt.ignoresStop {
				client.videoStopTimeout = 10 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			frames, err := client.VideoStream(ctx, 15)
			if err != nil {
				t.Fatal(err)
			}
			<-companion.video
			for range tt.read {
				<-frames
			}

			cancel()

			limit := time.After(10 * time.Second)
			for open := true; open; {
				select {
				case _, open = <-frames:
				case <-limit:
					t.Fatal("the channel is still open")
				}
			}
			select {
			case got := <-companion.videoEnded:
				if got != tt.want {
					t.Errorf("the stream was ended by %q, want %q", got, tt.want)
				}
			case <-limit:
				t.Fatal("idb_companion still sends frames")
			}
		})
	}
}

func TestClient_NoCompanion(t *testing.T) {
	t.Parallel()
	closed := newFakeCompanion().connect(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	for name, client := range map[string]*Client{"not running": newTestClient(t, "localhost:0"), "closed": closed} {
		calls := map[string]func() error{
			"ScreenSize":  func() error { _, _, err := client.ScreenSize(t.Context()); return err },
			"Screenshot":  func() error { _, err := client.Screenshot(t.Context()); return err },
			"VideoStream": func() error { _, err := client.VideoStream(t.Context(), 15); return err },
		}
		for _, gesture := range gestures {
			calls[gesture.name] = func() error { return gesture.do(t.Context(), client) }
		}
		for call, do := range calls {
			if err := do(); err == nil {
				t.Errorf("%s: no error from %s", name, call)
			}
		}
	}
}
