package simruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	down = InputEvent{TouchDown: &Point{X: 0.5, Y: 0.5}}
	move = InputEvent{TouchMove: &Point{X: 0.25, Y: 0.25}}
	up   = InputEvent{TouchUp: &Point{X: 0.1, Y: 0.75}}
)

// withSession runs a test with a session. Every event that it sends has a context of its own, as in a
// server with one request for each.
func withSession(t *testing.T, test func(t *testing.T, device *fakeDevice, send func(InputEvent) error)) {
	t.Helper()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.create(m)
		test(t, mac.device(), func(input InputEvent) error {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			return m.SendInput(ctx, id, input)
		})
	})
}

func expectInputs(t *testing.T, device *fakeDevice, want ...string) {
	t.Helper()
	if got := device.arrived(); !slices.Equal(got, want) {
		t.Errorf("inputs = %q, want %q", got, want)
	}
}

func TestSendInput(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		inputs []InputEvent
		want   []string
	}{
		"tap":     {[]InputEvent{{Tap: &Point{X: 0.5, Y: 0.25}}}, []string{"down 0.5,0.25", "up 0.5,0.25"}},
		"text":    {[]InputEvent{{Text: "hello"}}, []string{"text hello"}},
		"nothing": {[]InputEvent{{}}, nil},
		"drag":    {[]InputEvent{down, move, move, up}, []string{"down 0.5,0.5", "move 0.25,0.25", "move 0.25,0.25", "up 0.1,0.75"}},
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
				expectInputs(t, device, tt.want...)
			})
		})
	}
}

func TestSendInput_Swipe(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ seconds, want float64 }{{0.5, 0.6}, {2, 2.1}, {0, 0.3}} {
		withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
			start := time.Now()
			err := send(InputEvent{Swipe: &Swipe{StartX: 0.1, StartY: 0.8, EndX: 0.3, EndY: 0.2, DurationSeconds: tt.seconds}})
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start).Seconds(); took < tt.want-0.02 || took > tt.want+0.02 {
				t.Errorf("took %v s, want %v s, which includes a rest at the end", took, tt.want)
			}
			got := device.arrived()
			if steps := len(got); got[0] != "down 0.1,0.8" || got[steps-1] != "up 0.3,0.2" || float64(steps) < 50*tt.want {
				t.Errorf("%d events from %s to %s", steps, got[0], got[steps-1])
			}
			if rest := slices.Index(got, "move 0.3,0.2"); len(got)-rest < 5 {
				t.Errorf("the finger does not rest at the end: %q", got[rest:])
			}
		})
	}
}

func TestSendInput_TextWithoutKeys(t *testing.T) {
	t.Parallel()
	withSession(t, func(t *testing.T, _ *fakeDevice, send func(InputEvent) error) {
		if err := send(InputEvent{Text: textWithoutKeys}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("SendInput() = %v, want ErrInvalidArgument", err)
		}
	})
}

// An error does not tell whether the finger is on the screen. So it has to be lifted in any case.
func TestSendInput_LiftsTheFingerAfterAnError(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		inputs []InputEvent
		want   []string
	}{
		"down":  {[]InputEvent{down, up}, []string{"down 0.5,0.5", "up 0.1,0.75"}},
		"tap":   {[]InputEvent{{Tap: &Point{}}}, []string{"down 0,0", "up 0,0"}},
		"swipe": {[]InputEvent{{Swipe: &Swipe{EndX: 1}}}, []string{"down 0,0", "up 0,0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withSession(t, func(t *testing.T, device *fakeDevice, send func(InputEvent) error) {
				device.inputErr = errors.New("it did not work")
				for i, input := range tt.inputs {
					if err := send(input); i == 0 && (err == nil || !strings.Contains(err.Error(), "it did not work")) {
						t.Errorf("SendInput() = %v, want the error of the first event", err)
					}
				}
				expectInputs(t, device, tt.want...)
			})
		})
	}
}

// A simulator that hangs gives no answers. A server that waits for its requests could then never end.
func TestSendInput_WithoutAnswer(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]InputEvent{"down": down, "tap": {Tap: &Point{}}, "swipe": {Swipe: &Swipe{}}, "text": {Text: "a"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				m := mac.manager(false)
				defer m.Shutdown(t.Context())
				id := mac.create(m)
				mac.device().hangs = true

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				start := time.Now()
				if err := m.SendInput(ctx, id, input); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("SendInput() = %v, want %v", err, context.DeadlineExceeded)
				}
				if waited := time.Since(start); waited != time.Second+answerTimeout {
					t.Errorf("SendInput has returned after %v, although the request ended after a second", waited)
				}
				if got := mac.device().arrived(); name != "text" && !strings.HasPrefix(got[len(got)-1], "up") && name != "down" {
					t.Errorf("inputs = %q, want that the finger is lifted", got)
				}

				// Without an end of the request, there is a limit as well.
				if err := m.SendInput(t.Context(), id, input); !errors.Is(err, ErrNoAnswer) {
					t.Errorf("SendInput() = %v, want %v", err, ErrNoAnswer)
				}
			})
		})
	}
}

// A client may send a touch without waiting for the answers. The finger must not stay on the screen.
func TestSendInput_OfClientThatDoesNotWait(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.create(m)
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		for _, input := range []InputEvent{down, move, up} {
			if err := m.SendInput(gone, id, input); err != nil {
				t.Errorf("SendInput(%+v) = %v", input, err)
			}
			time.Sleep(time.Minute)
		}
		expectInputs(t, mac.device(), "down 0.5,0.5", "move 0.25,0.25", "up 0.1,0.75")
	})
}
