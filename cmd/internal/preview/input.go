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
// beside the event loop, which is busy for many seconds during a rebuild. It calls report once for
// every touch or text that fails, and with nil when one arrives after that.
func forwardInput(ctx context.Context, queue <-chan *pb.Input, hid inputHandler, report func(error)) {
	var failing, touching bool
	var reported bool // for the current touch or text
	for {
		var input *pb.Input
		select {
		case <-ctx.Done():
			return
		case input = <-queue:
		}
		if hid == nil {
			continue
		}
		if input.GetTouchDown() != nil || input.GetText() != nil {
			reported = false
		}
		err := hid.HandleInput(ctx, input)
		if ctx.Err() != nil {
			return
		}
		// Only the end of a touch tells that it has arrived. Without a finger on the screen, because
		// touching it has failed, there is nothing to end, and no error either.
		arrived := err == nil && (input.GetText() != nil || input.GetTouchUp() != nil && touching)
		if input.GetTouchDown() != nil {
			touching = err == nil
		}
		switch {
		case err != nil:
			slog.Warn("Input failed", "err", err)
			if !reported {
				report(err)
			}
			failing, reported = true, true
		case arrived && failing:
			report(nil)
			failing = false
		}
	}
}
