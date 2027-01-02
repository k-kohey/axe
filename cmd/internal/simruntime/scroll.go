package simruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/simdevice"
)

const (
	// scrollEnd is how long nothing may come before scrolling is over.
	scrollEnd = 150 * time.Millisecond

	// scrollStep is the time between the first events of a finger. iOS only looks at where it is in every
	// frame, and a list would otherwise not follow the first move that counts.
	scrollStep = 2 * swipeStep

	// scrollSlop is how far the finger moves at first, as a part of the width of the screen. A list does not
	// follow the first 10 points, because that may still be a tap. This is more on every device.
	scrollSlop = 0.05

	// scrollStart is how far to scroll before the finger goes down, as a part of the width. The first pixel
	// of a trackpad often goes sideways, which would open the actions of a row.
	scrollStart = 0.01

	// scrollEdge keeps the finger from going down at an edge of the screen, where the gestures of iOS start,
	// such as the one to the Home Screen.
	scrollEdge = 0.05

	// maxScroll is how many screens one call may scroll, which takes up to two seconds.
	maxScroll = 5

	// scrollRoom is how far a finger can move at least before it has to go down again, as a part of the height.
	// More would let it start further away from the mouse, where another view may be.
	scrollRoom = 0.2

	// scrollRoomSideways is the same as a part of the width. A view with pages only shows the next one after
	// more than half a page, and it is rare that another view is on the left or right.
	scrollRoomSideways = 0.55
)

// scrollableDevice scrolls like a wheel or a trackpad, which simulators do not take: SpringBoard of the
// simulator crashes when it gets the scroll event of SimulatorKit. So a finger moves instead. In the end, that
// touch is cancelled. Lifting the finger would press the button below it, and a list would roll on, although a
// trackpad already sends how its own movement fades.
type scrollableDevice struct {
	device

	mu        sync.Mutex
	isTouched bool   // by a finger that does not scroll
	finger    *Point // nil unless it is on the screen to scroll
	waiting   Point  // what it takes to reach scrollStart
	end       *time.Timer
	endErr    error // for the next one who scrolls, because nobody waits for the end
}

// Touch ends the scrolling first, because there is only one finger.
func (d *scrollableDevice) Touch(ctx context.Context, phase simdevice.Phase, x, y float64) error {
	d.mu.Lock()
	d.takeFinger(ctx)
	d.isTouched = phase != simdevice.TouchUp
	d.mu.Unlock()
	return d.device.Touch(ctx, phase, x, y)
}

// Scroll returns when the finger has moved. It stays on the screen for the next call.
func (d *scrollableDevice) Scroll(ctx context.Context, scroll Scroll) error {
	if math.IsNaN(scroll.X + scroll.Y + scroll.DeltaX + scroll.DeltaY) {
		return fmt.Errorf("%w: cannot scroll by %+v", ErrInvalidArgument, scroll)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.isTouched {
		return errors.New("cannot scroll while a finger is on the screen")
	}
	if err := d.endErr; err != nil {
		d.endErr = nil
		return err
	}
	if err := d.moveFinger(ctx, scroll); err != nil {
		d.takeFinger(ctx)
		d.endErr = nil // the caller learns about the first error
		return err
	}
	var end *time.Timer
	end = time.AfterFunc(scrollEnd, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.end != end {
			return // the scrolling goes on
		}
		ctx, cancel := withLimit(context.Background(), answerTimeout)
		defer cancel()
		d.takeFinger(ctx)
	})
	d.end = end
	return nil
}

func (d *scrollableDevice) moveFinger(ctx context.Context, scroll Scroll) error {
	width, height := d.Size()
	ratio := float64(width) / float64(height)

	// The content follows the finger, which therefore goes the other way.
	x := d.waiting.X - clamp(scroll.DeltaX, -maxScroll, maxScroll)
	y := d.waiting.Y - clamp(scroll.DeltaY, -maxScroll, maxScroll)
	d.waiting = Point{}
	if d.finger == nil && max(math.Abs(x), math.Abs(y)/ratio) < scrollStart {
		d.waiting = Point{X: x, Y: y}
		return nil
	}
	// The finger only goes down again for the main direction. In the other one, it may stop at the edge of the
	// screen: a trackpad always drifts a little, which would otherwise interrupt the scrolling there.
	isSideways := math.Abs(x) > math.Abs(y)/ratio
	for x != 0 || y != 0 {
		if d.finger == nil {
			start := Point{X: clamp(scroll.X, scrollEdge, 1-scrollEdge), Y: clamp(scroll.Y, scrollEdge, 1-scrollEdge)}
			var slop Point
			if isSideways {
				start.X = withRoom(start.X, x, scrollSlop+scrollRoomSideways)
				slop.X = math.Copysign(scrollSlop, x)
			} else {
				start.Y = withRoom(start.Y, y, scrollSlop*ratio+scrollRoom)
				slop.Y = math.Copysign(scrollSlop*ratio, y)
			}
			if err := d.putFinger(ctx, start, slop); err != nil {
				return err
			}
		}
		part := partOnScreen(d.finger.Y, y)
		if isSideways {
			part = partOnScreen(d.finger.X, x)
		}
		if part > 0 {
			if err := d.shiftFinger(ctx, x*part, y*part); err != nil {
				return err
			}
		}
		if part < 1 {
			d.takeFinger(ctx) // at the edge of the screen; it goes down again where the mouse is
		}
		x, y = x*(1-part), y*(1-part)
	}
	return nil
}

// withRoom returns where the finger goes down: where the mouse is, unless it has less room there.
func withRoom(mouse, distance, room float64) float64 {
	if distance < 0 {
		return max(mouse, room)
	}
	return min(mouse, 1-room)
}

// partOnScreen returns how much of the distance the finger can go, from 0 to 1.
func partOnScreen(finger, distance float64) float64 {
	if distance < 0 {
		return min(1, finger/-distance)
	}
	return min(1, (1-finger)/distance)
}

func clamp(n, lowest, highest float64) float64 { return max(lowest, min(highest, n)) }

func (d *scrollableDevice) putFinger(ctx context.Context, at, slop Point) error {
	d.finger = &at // also after an error, which does not tell whether it is there
	if err := d.device.Touch(ctx, simdevice.TouchDown, at.X, at.Y); err != nil {
		return err
	}
	if err := wait(ctx, scrollStep); err != nil {
		return err
	}
	if err := d.shiftFinger(ctx, slop.X, slop.Y); err != nil {
		return err
	}
	return wait(ctx, scrollStep)
}

func (d *scrollableDevice) shiftFinger(ctx context.Context, x, y float64) error {
	d.finger.X = clamp(d.finger.X+x, 0, 1)
	d.finger.Y = clamp(d.finger.Y+y, 0, 1)
	return d.device.Touch(ctx, simdevice.TouchMove, d.finger.X, d.finger.Y)
}

// takeFinger cancels the touch that scrolls, if there is one.
func (d *scrollableDevice) takeFinger(ctx context.Context) {
	if d.finger == nil {
		return
	}
	if d.endErr = d.device.Touch(ctx, simdevice.TouchCancel, d.finger.X, d.finger.Y); d.endErr != nil {
		slog.Warn("The end of scrolling has failed", "err", d.endErr)
	}
	d.finger = nil
}

func wait(ctx context.Context, duration time.Duration) error {
	select {
	case <-time.After(duration):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
