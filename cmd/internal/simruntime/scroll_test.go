package simruntime

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// scroll is for a screen of 390 x 844, where 0.05 of the width are 0.0231 of the height.
func scroll(x, y, deltaX, deltaY float64) InputEvent {
	return InputEvent{Scroll: &Scroll{X: x, Y: y, DeltaX: deltaX, DeltaY: deltaY}}
}

func TestSendInput_Scroll(t *testing.T) {
	t.Parallel()
	down, up := scroll(0.5, 0.5, 0, 0.1), scroll(0.5, 0.5, 0, -0.1)
	tests := map[string]struct {
		inputs []InputEvent
		want   []string
	}{
		"down":      {[]InputEvent{down, down}, []string{"down 0.5,0.5", "move 0.5,0.4769", "move 0.5,0.3769", "move 0.5,0.2769", "cancel 0.5,0.2769"}},
		"up":        {[]InputEvent{up}, []string{"down 0.5,0.5", "move 0.5,0.5231", "move 0.5,0.6231", "cancel 0.5,0.6231"}},
		"and right": {[]InputEvent{scroll(0.5, 0.5, 0.2, 0.1)}, []string{"down 0.5,0.5", "move 0.5,0.4769", "move 0.3,0.3769", "cancel 0.3,0.3769"}},
		"sideways":  {[]InputEvent{scroll(0.3, 0.5, -0.2, 0)}, []string{"down 0.3,0.5", "move 0.35,0.5", "move 0.55,0.5", "cancel 0.55,0.5"}},
		"and touch": {[]InputEvent{down, {Tap: &Point{X: 0.5, Y: 0.25}}}, []string{"down 0.5,0.5", "move 0.5,0.4769", "move 0.5,0.3769", "cancel 0.5,0.3769", "down 0.5,0.25", "up 0.5,0.25"}},
		"and type":  {[]InputEvent{down, {Text: "a"}}, []string{"down 0.5,0.5", "move 0.5,0.4769", "move 0.5,0.3769", "text a", "cancel 0.5,0.3769"}},
		"nowhere":   {[]InputEvent{scroll(0.5, 0.5, 0, 0)}, nil},
		// The first pixel goes sideways by mistake.
		"starts with little": {[]InputEvent{scroll(0.5, 0.5, 0.003, 0), scroll(0.5, 0.5, 0, 0.1), scroll(0.5, 0.5, 0, 0.1)}, []string{"down 0.5,0.5", "move 0.5,0.4769", "move 0.497,0.3769", "move 0.497,0.2769", "cancel 0.497,0.2769"}},
		// From there, the gestures of iOS start, and the finger has little room.
		"at the bottom right": {[]InputEvent{scroll(1, 1, 0, 0.1)}, []string{"down 0.95,0.95", "move 0.95,0.9269", "move 0.95,0.8269", "cancel 0.95,0.8269"}},
		"up at the bottom":    {[]InputEvent{scroll(0.5, 1, 0, -0.1)}, []string{"down 0.5,0.7769", "move 0.5,0.8", "move 0.5,0.9", "cancel 0.5,0.9"}},
		"at the top left":     {[]InputEvent{scroll(0, 0, 0.1, 0.1)}, []string{"down 0.05,0.2231", "move 0.05,0.2", "move 0,0.1", "cancel 0,0.1"}},
		// A view with pages needs more than half of the width.
		"a page": {[]InputEvent{scroll(0.5, 0.5, 0.54, 0)}, []string{"down 0.6,0.5", "move 0.55,0.5", "move 0.01,0.5", "cancel 0.01,0.5"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
				for _, input := range tt.inputs {
					if err := send(input); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Second)
				expectInputs(t, device, tt.want...)
			})
		})
	}
}

func TestSendInput_ScrollsFurtherThanAFingerCan(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]InputEvent{
		"once":        scroll(0.5, 0.5, 0, 0.9),
		"at the edge": scroll(0.5, 0, 0, 0.9),
		"to the left": scroll(0.5, 0.5, -0.9, 0),
		"many pages":  scroll(0.5, 0.2, 0, 4.5),
		"too far":     scroll(0.5, 0.5, 0, 100), // which would take minutes
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
				start := time.Now()
				if err := send(input); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); took > 2*time.Second {
					t.Errorf("took %v", took)
				}
				time.Sleep(time.Second)

				// The first move of every finger does not count.
				var x, y float64
				var last Point
				var moves int
				for _, event := range device.arrived() {
					phase, at := parseTouch(t, event)
					if phase == "down" {
						moves = 0
					}
					if phase == "move" {
						if moves++; moves > 1 {
							x, y = x+last.X-at.X, y+last.Y-at.Y
						}
					}
					last = at
				}
				wantX, wantY := clamp(input.Scroll.DeltaX, -5, 5), clamp(input.Scroll.DeltaY, -5, 5)
				if math.Abs(x-wantX) > 0.001 || math.Abs(y-wantY) > 0.001 {
					t.Errorf("scrolled by %.3f, %.3f, want %v, %v: %q", x, y, wantX, wantY, device.arrived())
				}
			})
		})
	}
}

// iOS ignores moves that come in the same frame as the finger.
func TestSendInput_ScrollWaitsForFrames(t *testing.T) {
	t.Parallel()
	withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
		start := time.Now()
		for _, want := range []time.Duration{2 * scrollStep, 0, 0} {
			if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took != want {
				t.Errorf("took %v, want %v", took, want)
			}
			time.Sleep(scrollEnd - time.Millisecond) // not over yet
			start = time.Now()
		}
		if got := device.arrived(); len(got) != 5 {
			t.Errorf("inputs = %q, want one finger that is still there", got)
		}
		time.Sleep(2 * time.Millisecond)
		if got := device.arrived(); !strings.HasPrefix(got[len(got)-1], "cancel") {
			t.Errorf("inputs = %q, want that the scrolling is over", got)
		}
	})
}

func TestSendInput_ScrollFails(t *testing.T) {
	t.Parallel()
	failure := errors.New("it did not work")
	withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
		// The finger may be on the screen all the same.
		device.set(func() { device.inputErr = failure })
		if err := send(scroll(0.5, 0.5, 0, 0.1)); !errors.Is(err, failure) {
			t.Errorf("error = %v, want that of the finger", err)
		}
		expectInputs(t, device, "down 0.5,0.5", "cancel 0.5,0.5")

		// Nobody waits for the end, so the next one learns about it.
		if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
			t.Fatal(err)
		}
		device.set(func() { device.inputErr = failure })
		time.Sleep(time.Second)
		if err := send(scroll(0.5, 0.5, 0, 0.1)); !errors.Is(err, failure) {
			t.Errorf("error = %v, want that of the end", err)
		}
		if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
			t.Errorf("after the error: %v", err)
		}
		if err := send(scroll(0.5, 0.5, 0, math.NaN())); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("by no number: %v", err)
		}
	})
}

func TestSendInput_ScrollWithoutAnswer(t *testing.T) {
	t.Parallel()
	withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
		device.set(func() { device.hangs = true })
		start := time.Now()
		if err := send(scroll(0.5, 0.5, 0, 0.1)); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("error = %v, want %v", err, ErrNoAnswer)
		}
		if took := time.Since(start); took > stepTimeout+answerTimeout {
			t.Errorf("took %v", took)
		}
		expectInputs(t, device, "down 0.5,0.5", "cancel 0.5,0.5")
		device.set(func() { device.hangs = false })
		if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
			t.Errorf("when it answers again: %v", err)
		}
	})
}

// The end comes from a timer. It must not hold up the next input for long.
func TestSendInput_ScrollEndWithoutAnswer(t *testing.T) {
	t.Parallel()
	withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
		if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
			t.Fatal(err)
		}
		device.set(func() { device.hangs = true })
		time.Sleep(scrollEnd + answerTimeout + time.Millisecond)
		device.set(func() { device.hangs = false })
		if err := send(InputEvent{Tap: &Point{X: 0.5, Y: 0.25}}); err != nil { // hangs if the end still waits
			t.Error(err)
		}
		if got := device.arrived(); got[len(got)-1] != "up 0.5,0.25" {
			t.Errorf("inputs = %q, want the tap at the end", got)
		}
		if err := send(scroll(0.5, 0.5, 0, 0.1)); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("error = %v, want that of the end", err)
		}
	})
}

// Two clients can use the same app. There is only one finger, and the one that touches keeps it.
func TestSendInput_ScrollWhileTouched(t *testing.T) {
	t.Parallel()
	withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
		for _, touch := range []InputEvent{down, move} {
			if err := send(touch); err != nil {
				t.Fatal(err)
			}
			if err := send(scroll(0.5, 0.5, 0, 0.1)); err == nil {
				t.Error("no error although a finger is on the screen")
			}
		}
		if err := send(up); err != nil {
			t.Fatal(err)
		}
		expectInputs(t, device, "down 0.5,0.5", "move 0.25,0.25", "up 0.1,0.75")
		if err := send(scroll(0.5, 0.5, 0, 0.1)); err != nil {
			t.Errorf("after the touch: %v", err)
		}
	})
}

func parseTouch(t *testing.T, event string) (phase string, at Point) {
	t.Helper()
	if _, err := fmt.Sscanf(event, "%s %g,%g", &phase, &at.X, &at.Y); err != nil {
		t.Fatalf("%q is no touch: %v", event, err)
	}
	return phase, at
}
