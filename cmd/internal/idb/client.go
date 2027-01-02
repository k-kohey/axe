package idb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	pb "github.com/k-kohey/axe/internal/idb/idbproto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Client wraps the idb_companion gRPC connection.
type Client struct {
	conn             *grpc.ClientConn
	client           pb.CompanionServiceClient
	videoStopTimeout time.Duration // for idb_companion to end a video stream by itself
}

// maxRecvMsgSize is the maximum gRPC receive message size.
// iPad Pro 13-inch RBGA frames at 0.5x scale are ~5.7 MB, exceeding the
// default 4 MB limit. 16 MB provides headroom for future larger displays.
const maxRecvMsgSize = 16 * 1024 * 1024

// NewClient connects to idb_companion at the given address (host:port).
func NewClient(addr string) (*Client, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
	)
	if err != nil {
		return nil, fmt.Errorf("connecting to idb_companion at %s: %w", addr, err)
	}
	return &Client{
		conn:             conn,
		client:           pb.NewCompanionServiceClient(conn),
		videoStopTimeout: 2 * time.Second,
	}, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// ScreenSize returns the device screen dimensions in points.
func (c *Client) ScreenSize(ctx context.Context) (width, height int, err error) {
	resp, err := c.client.Describe(ctx, &pb.TargetDescriptionRequest{})
	if err != nil {
		return 0, 0, fmt.Errorf("describe: %w", err)
	}
	td := resp.GetTargetDescription()
	if td == nil || td.GetScreenDimensions() == nil {
		return 0, 0, fmt.Errorf("no screen dimensions in target description")
	}
	sd := td.GetScreenDimensions()
	return int(sd.GetWidthPoints()), int(sd.GetHeightPoints()), nil
}

// VideoStream starts streaming video frames at the given FPS using RBGA (raw pixel) format.
// Returns a channel that receives raw RGBA pixel data per frame.
// The caller must cancel ctx to stop the stream. The channel is closed once idb_companion
// has ended the stream.
//
// RBGA format is used instead of H264 because idb_companion's H264 encoder
// produces severe ghosting artifacts during rapid screen changes.
func (c *Client) VideoStream(ctx context.Context, fps int) (<-chan []byte, error) {
	// Canceling the stream itself would end it before idb_companion gets the Stop message.
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cancelStart := context.AfterFunc(ctx, cancel)
	stream, err := c.client.VideoStream(streamCtx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("starting video stream: %w", err)
	}

	// Use RBGA (raw pixels) with ScaleFactor 0.5 to halve the resolution.
	// Each frame is ~3.5 MB at half resolution, which is manageable over local gRPC.
	// Do NOT call CloseSend — idb_companion requires the request stream
	// to stay open until a Stop message is sent.
	err = stream.Send(&pb.VideoStreamRequest{
		Control: &pb.VideoStreamRequest_Start_{
			Start: &pb.VideoStreamRequest_Start{
				Fps:         uint64(fps),
				Format:      pb.VideoStreamRequest_RBGA,
				ScaleFactor: 0.5,
			},
		},
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("sending video stream start: %w", err)
	}
	cancelStart()
	forgetStop := context.AfterFunc(ctx, func() {
		_ = stream.Send(&pb.VideoStreamRequest{
			Control: &pb.VideoStreamRequest_Stop_{
				Stop: &pb.VideoStreamRequest_Stop{},
			},
		})
		_ = stream.CloseSend()
		time.AfterFunc(c.videoStopTimeout, cancel)
	})

	frameCh := make(chan []byte, 4)
	go func() {
		defer cancel()
		defer forgetStop()
		defer close(frameCh)
		for {
			resp, err := stream.Recv()
			if err != nil {
				return
			}
			if data := resp.GetPayload().GetData(); len(data) > 0 {
				select {
				case frameCh <- data:
				case <-ctx.Done(): // the frames until the end of the stream are not needed
				}
			}
		}
	}()

	return frameCh, nil
}

// sendHID sends one event. A stream that idb_companion has closed only fails with io.EOF here;
// the reason (e.g. that it does not support the selected Xcode) is in the stream's status.
func sendHID(stream pb.CompanionService_HidClient, event *pb.HIDEvent) error {
	err := stream.Send(event)
	if errors.Is(err, io.EOF) {
		return cmp.Or(endHID(stream), err)
	}
	return err
}

// endHID waits until idb_companion has handled all events.
func endHID(stream pb.CompanionService_HidClient) error {
	_, err := stream.CloseAndRecv()
	if err != nil && strings.Contains(err.Error(), "SimulatorKit is required") {
		return fmt.Errorf("idb_companion is too old for the selected Xcode; run: brew upgrade idb-companion (%w)", err)
	}
	return err
}

func touchEvent(x, y float64, direction pb.HIDEvent_HIDDirection) *pb.HIDEvent {
	return pressEvent(&pb.HIDEvent_HIDPressAction{
		Action: &pb.HIDEvent_HIDPressAction_Touch{
			Touch: &pb.HIDEvent_HIDTouch{Point: &pb.Point{X: x, Y: y}},
		},
	}, direction)
}

func keyEvent(keycode uint64, direction pb.HIDEvent_HIDDirection) *pb.HIDEvent {
	return pressEvent(&pb.HIDEvent_HIDPressAction{
		Action: &pb.HIDEvent_HIDPressAction_Key{Key: &pb.HIDEvent_HIDKey{Keycode: keycode}},
	}, direction)
}

func pressEvent(action *pb.HIDEvent_HIDPressAction, direction pb.HIDEvent_HIDDirection) *pb.HIDEvent {
	return &pb.HIDEvent{
		Event: &pb.HIDEvent_Press{Press: &pb.HIDEvent_HIDPress{Action: action, Direction: direction}},
	}
}

// Tap sends a tap event at the given pixel coordinates.
func (c *Client) Tap(ctx context.Context, x, y float64) error {
	stream, err := c.client.Hid(ctx)
	if err != nil {
		return fmt.Errorf("opening HID stream: %w", err)
	}

	// Press down
	if err := sendHID(stream, touchEvent(x, y, pb.HIDEvent_DOWN)); err != nil {
		return fmt.Errorf("HID press down: %w", err)
	}

	// Press up
	if err := sendHID(stream, touchEvent(x, y, pb.HIDEvent_UP)); err != nil {
		return fmt.Errorf("HID press up: %w", err)
	}

	return endHID(stream)
}

// Swipe sends a swipe gesture from (startX, startY) to (endX, endY) over durationSec seconds.
func (c *Client) Swipe(ctx context.Context, startX, startY, endX, endY float64, durationSec float64) error {
	stream, err := c.client.Hid(ctx)
	if err != nil {
		return fmt.Errorf("opening HID stream: %w", err)
	}

	if err := sendHID(stream, &pb.HIDEvent{
		Event: &pb.HIDEvent_Swipe{
			Swipe: &pb.HIDEvent_HIDSwipe{
				Start:    &pb.Point{X: startX, Y: startY},
				End:      &pb.Point{X: endX, Y: endY},
				Duration: durationSec,
			},
		},
	}); err != nil {
		return fmt.Errorf("HID swipe: %w", err)
	}

	return endHID(stream)
}

// ErrNoKey is what Text returns, before it types anything, if the text has other characters.
var ErrNoKey = errors.New("only the characters of a US keyboard are supported")

// Text types the given text on the simulator, as on a US keyboard.
func (c *Client) Text(ctx context.Context, text string) error {
	var events []*pb.HIDEvent
	for _, ch := range text {
		key, shift, ok := keyFor(ch)
		if !ok {
			return fmt.Errorf("cannot type %q: %w", ch, ErrNoKey)
		}
		if shift {
			events = append(events, keyEvent(keyLeftShift, pb.HIDEvent_DOWN))
		}
		events = append(events, keyEvent(key, pb.HIDEvent_DOWN), keyEvent(key, pb.HIDEvent_UP))
		if shift {
			events = append(events, keyEvent(keyLeftShift, pb.HIDEvent_UP))
		}
	}

	stream, err := c.client.Hid(ctx)
	if err != nil {
		return fmt.Errorf("opening HID stream: %w", err)
	}
	for _, event := range events {
		if err := sendHID(stream, event); err != nil {
			return fmt.Errorf("HID key: %w", err)
		}
	}
	return endHID(stream)
}

// OpenHIDStream opens a persistent HID gRPC stream for real-time touch input.
// The caller uses TouchDown/TouchMove/TouchUp to send events, and TouchUp closes
// the stream.
func (c *Client) OpenHIDStream(ctx context.Context) (pb.CompanionService_HidClient, error) {
	stream, err := c.client.Hid(ctx)
	if err != nil {
		return nil, fmt.Errorf("opening HID stream: %w", err)
	}
	return stream, nil
}

// TouchDown sends a finger-down event on an open HID stream.
func (c *Client) TouchDown(stream pb.CompanionService_HidClient, x, y float64) error {
	if err := sendHID(stream, touchEvent(x, y, pb.HIDEvent_DOWN)); err != nil {
		return fmt.Errorf("HID touch down: %w", err)
	}
	return nil
}

// TouchMove sends a finger-move event on an open HID stream.
// idb's HID proto only has DOWN/UP directions; a continuous DOWN on the same
// stream is interpreted as touchesMoved by idb_companion.
func (c *Client) TouchMove(stream pb.CompanionService_HidClient, x, y float64) error {
	if err := sendHID(stream, touchEvent(x, y, pb.HIDEvent_DOWN)); err != nil {
		return fmt.Errorf("HID touch move: %w", err)
	}
	return nil
}

// TouchUp sends a finger-up event and closes the HID stream.
func (c *Client) TouchUp(stream pb.CompanionService_HidClient, x, y float64) error {
	if err := sendHID(stream, touchEvent(x, y, pb.HIDEvent_UP)); err != nil {
		return fmt.Errorf("HID touch up: %w", err)
	}
	return endHID(stream)
}

// Screenshot takes a single screenshot and returns the image data.
func (c *Client) Screenshot(ctx context.Context) ([]byte, error) {
	resp, err := c.client.Screenshot(ctx, &pb.ScreenshotRequest{})
	if err != nil {
		return nil, fmt.Errorf("screenshot: %w", err)
	}
	return resp.GetImageData(), nil
}

// Ensure Client satisfies the IDBClient interface at compile time.
var _ IDBClient = (*Client)(nil)

// HIDStream is a client-streaming gRPC connection for HID events.
type HIDStream = pb.CompanionService_HidClient

// IDBClient defines the interface for idb operations, enabling mock injection in tests.
type IDBClient interface {
	ScreenSize(ctx context.Context) (width, height int, err error)
	VideoStream(ctx context.Context, fps int) (<-chan []byte, error)
	Tap(ctx context.Context, x, y float64) error
	Swipe(ctx context.Context, startX, startY, endX, endY float64, durationSec float64) error
	Text(ctx context.Context, text string) error
	Screenshot(ctx context.Context) ([]byte, error)
	OpenHIDStream(ctx context.Context) (HIDStream, error)
	TouchDown(stream HIDStream, x, y float64) error
	TouchMove(stream HIDStream, x, y float64) error
	TouchUp(stream HIDStream, x, y float64) error
	Close() error
}
