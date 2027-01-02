package simulatorserver

import (
	"bufio"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/simruntime"
	simulatorv1 "github.com/k-kohey/axe/pkg/simulatorapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var eventCases = []struct {
	event simruntime.Event
	want  *simulatorv1.Event
}{
	{
		simruntime.Event{SessionID: "session-1", Time: time.Unix(10, 250e6), Status: &simruntime.StatusEvent{Phase: "booting"}},
		&simulatorv1.Event{SessionId: "session-1", TimestampUnixMs: 10250, Payload: &simulatorv1.Event_Status{
			Status: &simulatorv1.StatusEvent{Phase: "booting"},
		}},
	},
	{
		simruntime.Event{SessionID: "session-1", Time: time.Unix(11, 0), Error: &simruntime.ErrorEvent{Message: "simulator ended\n"}},
		&simulatorv1.Event{SessionId: "session-1", TimestampUnixMs: 11000, Payload: &simulatorv1.Event_Error{
			Error: &simulatorv1.ErrorEvent{Message: "simulator ended\n"},
		}},
	},
	{
		simruntime.Event{SessionID: "session-1", Time: time.Unix(12, 0), Stopped: &simruntime.StoppedEvent{Reason: "stopped", Message: "bye"}},
		&simulatorv1.Event{SessionId: "session-1", TimestampUnixMs: 12000, Payload: &simulatorv1.Event_Stopped{
			Stopped: &simulatorv1.StoppedEvent{Reason: "stopped", Message: "bye"},
		}},
	},
}

// The clients below read each event or frame before the next one is produced, so that a server
// that holds something back does not pass.

func TestHTTPEvents(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	manager.events <- eventCases[0].event
	resp := openStream(t, serveHTTP(t, manager)+"/v1/sessions/session-1/events")
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("content type = %q", got)
	}
	lines := bufio.NewReader(resp.Body)
	for i, tt := range eventCases {
		if i > 0 {
			manager.events <- tt.event
		}
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		data, ok := strings.CutPrefix(line, "data: ")
		got := &simulatorv1.Event{}
		if err := protojson.Unmarshal([]byte(data), got); !ok || err != nil || !proto.Equal(got, tt.want) {
			t.Errorf("line = %q (%v), want %v", line, err, tt.want)
		}
		if end, err := lines.ReadString('\n'); end != "\n" {
			t.Fatalf("the event ends with %q, %v, want an empty line", end, err)
		}
	}

	close(manager.events)
	if rest, err := io.ReadAll(lines); len(rest) > 0 || err != nil {
		t.Errorf("after the session ended: %q, %v", rest, err)
	}
	if got := manager.recorded()[0]; got != (eventsCall{"session-1"}) {
		t.Errorf("manager call = %+v", got)
	}
}

func TestGRPCEvents(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	stream, err := dialGRPC(t, manager).WatchEvents(t.Context(), &simulatorv1.WatchEventsRequest{SessionId: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range eventCases {
		manager.events <- tt.event
		if got, err := stream.Recv(); err != nil || !proto.Equal(got, tt.want) {
			t.Errorf("event = %v, %v, want %v", got, err, tt.want)
		}
	}

	close(manager.events)
	if got, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Errorf("after the session ended: %v, %v", got, err)
	}
	if got := manager.recorded()[0]; got != (eventsCall{"session-1"}) {
		t.Errorf("manager call = %+v", got)
	}
}

func TestHTTPVideo(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	for _, jpeg := range []string{"one", "two"} {
		manager.frames <- simruntime.VideoFrame{JPEG: []byte(jpeg)}
	}
	close(manager.frames)
	resp := openStream(t, serveHTTP(t, manager)+"/v1/sessions/session-1/video")
	defer func() { _ = resp.Body.Close() }()
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/x-mixed-replace" {
		t.Fatalf("content type = %q, %v", mediaType, err)
	}
	parts := multipart.NewReader(resp.Body, params["boundary"])
	for _, want := range []string{"one", "two"} {
		part, err := parts.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		if got := part.Header.Get("Content-Type"); got != "image/jpeg" {
			t.Errorf("content type of the frame = %q", got)
		}
		if got, err := io.ReadAll(part); string(got) != want || err != nil {
			t.Errorf("frame = %q, %v, want %q", got, err, want)
		}
	}
	if _, err := parts.NextPart(); !errors.Is(err, io.EOF) {
		t.Errorf("after the session ended: %v", err)
	}
	if got := manager.recorded()[0]; got != (videoCall{"session-1", 30}) {
		t.Errorf("manager call = %+v", got)
	}
}

func TestGRPCVideo(t *testing.T) {
	t.Parallel()
	manager := newFakeManager()
	stream, err := dialGRPC(t, manager).WatchVideo(t.Context(), &simulatorv1.WatchVideoRequest{SessionId: "session-1", Fps: 12})
	if err != nil {
		t.Fatal(err)
	}
	for _, jpeg := range []string{"one", "two"} {
		manager.frames <- simruntime.VideoFrame{SessionID: "session-1", JPEG: []byte(jpeg), Width: 2, Height: 3, Time: time.Unix(10, 250e6)}
		want := &simulatorv1.VideoFrame{SessionId: "session-1", Jpeg: []byte(jpeg), Width: 2, Height: 3, TimestampUnixMs: 10250}
		if got, err := stream.Recv(); err != nil || !proto.Equal(got, want) {
			t.Errorf("frame = %v, %v, want %v", got, err, want)
		}
	}

	close(manager.frames)
	if got, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Errorf("after the session ended: %v, %v", got, err)
	}
	if got := manager.recorded()[0]; got != (videoCall{"session-1", 12}) {
		t.Errorf("manager call = %+v", got)
	}
}

func TestHTTPStreamAnswersBeforeSomethingHappens(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"events", "video"} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			resp := openStream(t, serveHTTP(t, newFakeManager())+"/v1/sessions/session-1/"+resource)
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d", resp.StatusCode)
			}
		})
	}
}

// openStream gives up if the stream does not go on for too long.
func openStream(t *testing.T, url string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the URL is that of a test server
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestStreamEndsWhenTheClientGoesAway(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		open func(ctx context.Context, t *testing.T, manager *fakeManager)
	}{
		{"HTTP events", openHTTP("/v1/sessions/session-1/events")},
		{"HTTP video", openHTTP("/v1/sessions/session-1/video")},
		{"gRPC events", func(ctx context.Context, t *testing.T, manager *fakeManager) {
			_, err := dialGRPC(t, manager).WatchEvents(ctx, &simulatorv1.WatchEventsRequest{SessionId: "session-1"})
			if err != nil {
				t.Error(err)
			}
		}},
		{"gRPC video", func(ctx context.Context, t *testing.T, manager *fakeManager) {
			_, err := dialGRPC(t, manager).WatchVideo(ctx, &simulatorv1.WatchVideoRequest{SessionId: "session-1"})
			if err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			tt.open(ctx, t, manager)
			streamCtx := receive(t, manager.started)
			if streamCtx.Err() != nil {
				t.Fatal("the stream ended although the client is there")
			}
			leave()
			receive(t, streamCtx.Done())
		})
	}
}

func openHTTP(path string) func(context.Context, *testing.T, *fakeManager) {
	return func(ctx context.Context, t *testing.T, manager *fakeManager) {
		request(ctx, t, "GET", serveHTTP(t, manager)+path, "")
	}
}

// request sends a request in the background and stays connected until ctx ends.
func request(ctx context.Context, t *testing.T, method, url, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		//nolint:gosec // the URL is that of a test server
		if resp, err := http.DefaultClient.Do(req); err == nil {
			<-ctx.Done()
			_ = resp.Body.Close()
		}
	}()
}

func TestErrorsOfStreams(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		err      error
		wantHTTP int
		wantGRPC codes.Code
	}{
		{"failure", errors.New("session is not ready for video"), http.StatusInternalServerError, codes.Unknown},
		{"missing session", simruntime.ErrSessionNotFound, http.StatusNotFound, codes.NotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manager := newFakeManager()
			manager.err = tt.err
			url, client := serveHTTP(t, manager), dialGRPC(t, manager)

			for _, resource := range []string{"events", "video"} {
				if got := send(t, url, "GET", "/v1/sessions/session-1/"+resource, "").status; got != tt.wantHTTP {
					t.Errorf("HTTP %s: status = %d, want %d", resource, got, tt.wantHTTP)
				}
			}
			events, err := client.WatchEvents(t.Context(), &simulatorv1.WatchEventsRequest{SessionId: "session-1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := events.Recv(); status.Code(err) != tt.wantGRPC {
				t.Errorf("gRPC events: %v, want code %v", err, tt.wantGRPC)
			}
			video, err := client.WatchVideo(t.Context(), &simulatorv1.WatchVideoRequest{SessionId: "session-1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := video.Recv(); status.Code(err) != tt.wantGRPC {
				t.Errorf("gRPC video: %v, want code %v", err, tt.wantGRPC)
			}
		})
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timeout")
		panic("unreachable")
	}
}
