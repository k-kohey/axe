package preview

import (
	"context"
	"log/slog"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// inputQueueSize is how many input events may wait for the simulator. The first touch of
// a session takes over a second, because idb_companion connects to the simulator for it.
const inputQueueSize = 64

// queueInput hands an event to forwardInput without blocking. When the simulator does not
// keep up, moves are dropped first: a lost touch up would leave the finger pressed.
func queueInput(queue chan<- *pb.Input, input *pb.Input) {
	if input.GetTouchMove() != nil && len(queue) >= cap(queue)/2 {
		return
	}
	select {
	case queue <- input:
	default:
		slog.Warn("Input dropped because the simulator does not keep up")
	}
}

// forwardInput sends queued events to the simulator in order, until ctx is done. It runs
// beside the event loop, which is busy for many seconds during a rebuild.
func forwardInput(ctx context.Context, queue <-chan *pb.Input, hid inputHandler) {
	for {
		select {
		case <-ctx.Done():
			return
		case input := <-queue:
			if hid != nil {
				hid.HandleInput(ctx, input)
			}
		}
	}
}
