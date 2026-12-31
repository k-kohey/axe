package preview

import (
	"context"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

func moveInput(x float64) *pb.Input {
	return &pb.Input{Event: &pb.Input_TouchMove{TouchMove: &pb.TouchEvent{X: x}}}
}

func TestQueueInput_KeepsRoomForTouchUp(t *testing.T) {
	queue := make(chan *pb.Input, inputQueueSize)
	queueInput(queue, &pb.Input{Event: &pb.Input_TouchDown{TouchDown: &pb.TouchEvent{}}})
	for range 10 * inputQueueSize {
		queueInput(queue, moveInput(0.5))
	}
	queueInput(queue, &pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{}}})

	var last *pb.Input
	for len(queue) > 0 {
		last = <-queue
	}
	if last.GetTouchUp() == nil {
		t.Errorf("last queued event = %v, want the touch up", last)
	}
}

// recordingInputHandler reports each input it is given.
type recordingInputHandler struct {
	inputHandler
	inputs chan *pb.Input
}

func (h *recordingInputHandler) HandleInput(_ context.Context, input *pb.Input) { h.inputs <- input }

func TestForwardInput_KeepsOrderAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	queue := make(chan *pb.Input, 3)
	hid := &recordingInputHandler{inputs: make(chan *pb.Input, 3)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		forwardInput(ctx, queue, hid)
	}()

	for _, x := range []float64{1, 2, 3} {
		queue <- moveInput(x)
	}
	for _, want := range []float64{1, 2, 3} {
		select {
		case got := <-hid.inputs:
			if got.GetTouchMove().GetX() != want {
				t.Errorf("x = %v, want %v", got.GetTouchMove().GetX(), want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("input was not forwarded")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("forwardInput did not stop")
	}
}
