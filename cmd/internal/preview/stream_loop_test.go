package preview

import (
	"context"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// newTestStream creates a stream with initialized channels for testing the event loop.
func newTestStream(id string) *stream {
	ws := newTestWatchState(nil)
	ws.previewCount = 3
	return &stream{
		id:            id,
		file:          "/path/to/HogeView.swift",
		switchFileCh:  make(chan string, 1),
		nextPreviewCh: make(chan struct{}),
		inputCh:       make(chan *pb.Input, inputQueueSize),
		fileChangeCh:  make(chan watch.Change, 1),
		ws:            ws,
	}
}

func TestStreamLoop_Cancellation(t *testing.T) {
	t.Parallel()
	s := newTestStream("test-cancel")
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)
	sm := newTestStreamManagerWithRunners(ew)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- runStreamLoop(ctx, s, sm, &build.Settings{}, nil)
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

func TestStreamLoop_NextPreview(t *testing.T) {
	t.Parallel()
	s := newTestStream("test-next")
	sm := newTestStreamManagerWithRunners(protocol.NewEventWriter(&syncBuffer{}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	idle := make(chan error)
	done := make(chan error, 1)
	go func() { done <- runStreamLoop(ctx, s, sm, &build.Settings{}, idle) }()

	for _, want := range []string{"1", "2", "0"} { // of three previews
		s.nextPreviewCh <- struct{}{}
		for range 2 { // the loop may receive the first one before the command
			idle <- nil
		}
		if got := s.ws.previewSelector; got != want {
			t.Errorf("preview = %s, want %s", got, want)
		}
	}
	cancel()
	<-done
}
