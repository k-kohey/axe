package preview

import (
	"context"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// newTestStream creates a stream with initialized channels for testing the event loop.
func newTestStream(id string) *stream {
	return &stream{
		streamClient: streamClient{streamID: id},
		showCh:       make(chan *pb.Show, 1),
		inputs:       newInputQueue(),
		fileChangeCh: make(chan watch.Change, 1),
	}
}

// newTestPreview returns the preview of an app without any source files.
func newTestPreview(s *stream) *livePreview {
	return &livePreview{bs: &build.Settings{}, runners: nopRunners(), ws: newTestWatchState(nil), streamClient: s.streamClient}
}

func TestStreamLoop_Cancellation(t *testing.T) {
	t.Parallel()
	s := newTestStream("test-cancel")

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- runStreamLoop(ctx, s, newTestPreview(s), nil)
	}()

	// Cancel should cause clean exit.
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("expected nil error on cancel, got %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("runStreamLoop did not exit on context cancel")
	}
}

func TestEventLoop_NextPreview(t *testing.T) {
	t.Parallel()
	p := newTestPreview(newTestStream("test-next"))
	p.ws.previewTitles = make([]string, 3)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	nexts, idle := make(chan struct{}), make(chan error)
	done := make(chan error, 1)
	go func() { done <- p.runEventLoop(ctx, &eventLoopConfig{nextPreviewCh: nexts, runtimeErrCh: idle}) }()

	for _, want := range []string{"1", "2", "0"} { // of three previews
		nexts <- struct{}{}
		for range 2 { // the loop may receive the first one before the command
			idle <- nil
		}
		if got := p.ws.previewSelector; got != want {
			t.Errorf("preview = %s, want %s", got, want)
		}
	}
	cancel()
	<-done
}
