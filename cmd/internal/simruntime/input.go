package simruntime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/k-kohey/axe/internal/simdevice"
)

const (
	// swipeStep is the time between two moves of a swipe, about as long as a frame of the screen.
	swipeStep = 16 * time.Millisecond

	// defaultSwipeTime is for a swipe without a duration.
	defaultSwipeTime = 200 * time.Millisecond

	// swipeRest is how long the finger stays at the end of a swipe. Without it, a list would roll on
	// much further than the finger has moved.
	swipeRest = 100 * time.Millisecond

	// answerTimeout is how long an event may take after the client has stopped waiting for it.
	answerTimeout = time.Second
)

func (s *Session) sendInput(ctx context.Context, input InputEvent) error {
	device := s.connectedDevice()
	if device == nil {
		return fmt.Errorf("session is not ready for input")
	}
	// A client that does not wait for the answers still wants its events to arrive, and to know about
	// errors. The device sends an event in any case, but returns as soon as its context ends.
	eventCtx, cancel := outlive(ctx, answerTimeout)
	defer cancel()
	switch {
	case input.Text != "":
		err := device.Type(eventCtx, input.Text)
		if errors.Is(err, simdevice.ErrNoKey) {
			return fmt.Errorf("%w: %w", ErrInvalidArgument, err)
		}
		return err
	case input.Tap != nil:
		err := device.Touch(eventCtx, simdevice.TouchDown, input.Tap.X, input.Tap.Y)
		return cmp.Or(err, device.Touch(eventCtx, simdevice.TouchUp, input.Tap.X, input.Tap.Y))
	case input.Swipe != nil:
		return swipe(eventCtx, device, input.Swipe)
	case input.Scroll != nil:
		return device.Scroll(eventCtx, *input.Scroll)
	case input.TouchDown != nil:
		return device.Touch(eventCtx, simdevice.TouchDown, input.TouchDown.X, input.TouchDown.Y)
	case input.TouchMove != nil:
		return device.Touch(eventCtx, simdevice.TouchMove, input.TouchMove.X, input.TouchMove.Y)
	case input.TouchUp != nil:
		return device.Touch(eventCtx, simdevice.TouchUp, input.TouchUp.X, input.TouchUp.Y)
	default:
		return nil
	}
}

// outlive returns a context that ends some time after the other one.
func outlive(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	longer, end := context.WithCancelCause(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		time.AfterFunc(grace, func() { end(context.Cause(ctx)) })
	})
	return longer, func() {
		stop()
		end(nil)
	}
}

// swipe moves a finger over the screen. Whatever happens, it lifts the finger in the end.
func swipe(ctx context.Context, device device, sw *Swipe) error {
	duration := time.Duration(sw.DurationSeconds * float64(time.Second))
	if duration <= 0 {
		duration = defaultSwipeTime
	}
	x, y := sw.StartX, sw.StartY
	err := device.Touch(ctx, simdevice.TouchDown, x, y)
	ticker := time.NewTicker(swipeStep)
	defer ticker.Stop()
	for start := time.Now(); err == nil && time.Since(start) < duration+swipeRest; {
		select {
		case <-ticker.C:
			done := min(1, float64(time.Since(start))/float64(duration))
			x, y = sw.StartX+(sw.EndX-sw.StartX)*done, sw.StartY+(sw.EndY-sw.StartY)*done
			err = device.Touch(ctx, simdevice.TouchMove, x, y)
		case <-ctx.Done():
			err = context.Cause(ctx)
		}
	}
	return cmp.Or(err, device.Touch(ctx, simdevice.TouchUp, x, y))
}
