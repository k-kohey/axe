package preview

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// inputQueueSize is how many input events may wait for the simulator. The first touch of
// a session can take over a second, because the input connects to the simulator for it.
const inputQueueSize = 64

var errInputLost = errors.New("some of it was lost, because the simulator does not keep up")

// inputQueue holds the input events that forwardInput has yet to send.
type inputQueue struct {
	mu      sync.Mutex
	events  []*pb.Input
	isLossy bool          // since events were dropped that the user has to know about
	changed chan struct{} // has an element after a change
}

func newInputQueue() *inputQueue { return &inputQueue{changed: make(chan struct{}, 1)} }

// put adds an event without blocking. When the simulator does not keep up, moves are dropped first. A touch
// up always has room: without it, the finger would stay pressed.
func (q *inputQueue) put(input *pb.Input) {
	q.mu.Lock()
	defer q.mu.Unlock()
	room := inputQueueSize - len(q.events)
	var last *pb.Input
	if len(q.events) > 0 {
		last = q.events[len(q.events)-1]
	}
	switch {
	case last.GetScroll() != nil && input.GetScroll() != nil:
		q.events[len(q.events)-1] = bothScrolls(last.GetScroll(), input.GetScroll())
	case last.GetTouchMove() != nil && input.GetTouchMove() != nil && room <= inputQueueSize/2:
		q.events[len(q.events)-1] = input // which tells where the finger is now
	case room == 0, room == 1 && input.GetTouchUp() == nil:
		slog.Warn("Input dropped because the simulator does not keep up")
		q.isLossy = true // next notices at the latest when it has taken the other events
		return
	default:
		q.events = append(q.events, input)
	}
	select {
	case q.changed <- struct{}{}:
	default: // still to be seen
	}
}

// next waits for an event. It returns errInputLost after all that came before the loss.
func (q *inputQueue) next(ctx context.Context) (*pb.Input, error) {
	for {
		if input, err := q.take(); input != nil || err != nil {
			return input, err
		}
		select {
		case <-q.changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// take returns nothing if nothing waits.
func (q *inputQueue) take() (*pb.Input, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.events) > 0 {
		input := q.events[0]
		q.events = q.events[1:]
		return input, nil
	}
	if q.isLossy {
		q.isLossy = false
		return nil, errInputLost
	}
	return nil, nil
}

// bothScrolls returns one event that scrolls as far as two.
func bothScrolls(first, second *pb.ScrollEvent) *pb.Input {
	return &pb.Input{Event: &pb.Input_Scroll{Scroll: &pb.ScrollEvent{
		X:      second.GetX(),
		Y:      second.GetY(),
		DeltaX: first.GetDeltaX() + second.GetDeltaX(),
		DeltaY: first.GetDeltaY() + second.GetDeltaY(),
	}}}
}

// forwardInput sends queued events to the simulator in order, until ctx is done. It runs
// beside the event loop, which is busy for many seconds during a rebuild. It calls report once for
// every touch or text that fails, and with nil when one arrives after that.
func forwardInput(ctx context.Context, queue *inputQueue, hid inputHandler, report func(error)) {
	var failing, touching bool
	var reported bool // for the current touch or text
	for {
		input, err := queue.next(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			report(err)
			failing = true
			continue
		}
		if input.GetTouchDown() != nil || input.GetText() != nil {
			reported = false
		}
		err = hid.HandleInput(ctx, input)
		if ctx.Err() != nil {
			return
		}
		// Only the end of a touch tells that it has arrived. Without a finger on the screen, because
		// touching it has failed, there is nothing to end, and no error either.
		arrived := err == nil && (input.GetText() != nil || input.GetScroll() != nil || input.GetTouchUp() != nil && touching)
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
			failing, reported = false, false
		}
	}
}
