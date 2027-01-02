package preview

import (
	"context"
	"errors"
	"log/slog"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// inputQueueSize is how many input events may wait for the simulator. The first touch of
// a session takes over a second, because idb_companion connects to the simulator for it.
const inputQueueSize = 64

var errInputLost = errors.New("some of it was lost, because the simulator does not keep up")

// inputQueue holds the input events that forwardInput has yet to send.
type inputQueue struct {
	events chan *pb.Input
	lost   chan struct{} // has an element if events were dropped that the user has to know about

	skipped *pb.Input // the last move that was dropped; only for put
}

func newInputQueue() *inputQueue {
	return &inputQueue{events: make(chan *pb.Input, inputQueueSize), lost: make(chan struct{}, 1)}
}

// put adds an event without blocking. Only one goroutine may call it. When the simulator does not keep
// up, moves are dropped first. A touch up always has room: without it, the finger would stay pressed.
func (q *inputQueue) put(input *pb.Input) {
	room := cap(q.events) - len(q.events)
	switch {
	case input.GetTouchMove() != nil && room <= cap(q.events)/2:
		q.skipped = input // the next one tells where the finger is
		return
	case room == 0, room == 1 && input.GetTouchUp() == nil:
		slog.Warn("Input dropped because the simulator does not keep up")
		select {
		case q.lost <- struct{}{}:
		default: // still to be reported
		}
		return
	}
	if q.skipped != nil && input.GetTouchUp() != nil && room > 1 {
		q.events <- q.skipped // there is no next one
	}
	q.skipped = nil
	q.events <- input
}

// forwardInput sends queued events to the simulator in order, until ctx is done. It runs
// beside the event loop, which is busy for many seconds during a rebuild. It calls report once for
// every touch or text that fails, and with nil when one arrives after that.
func forwardInput(ctx context.Context, queue *inputQueue, hid inputHandler, report func(error)) {
	var failing, touching bool
	var reported bool // for the current touch or text
	for {
		// What is still in the queue came before the loss, so it must not end the error.
		var lost <-chan struct{}
		if len(queue.events) == 0 {
			lost = queue.lost
		}
		var input *pb.Input
		select {
		case <-ctx.Done():
			return
		case <-lost:
			report(errInputLost)
			failing = true
			continue
		case input = <-queue.events:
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
