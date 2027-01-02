package simruntime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// Positions are fractions of the screen, and idb wants points.
func TestSendInput(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		input InputEvent
		want  []string
	}{
		"tap":     {InputEvent{Tap: &Point{X: 0.5, Y: 0.25}}, []string{"tap 195,211"}},
		"text":    {InputEvent{Text: "hello"}, []string{"text hello"}},
		"nothing": {InputEvent{}, nil},
		"swipe": {InputEvent{Swipe: &Swipe{StartX: 0.1, StartY: 0.25, EndX: 0.3, EndY: 0.5, DurationSeconds: 0.5}},
			[]string{"swipe 39,211 to 117,422 in 0.5s"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				m := mac.manager(false)
				defer m.Shutdown(t.Context())
				if err := m.SendInput(t.Context(), mac.create(m), tt.input); err != nil {
					t.Fatal(err)
				}
				if got := mac.client().inputs; !slices.Equal(got, tt.want) {
					t.Errorf("inputs = %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestSendInput_TextWithoutKeys(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		if err := m.SendInput(t.Context(), mac.create(m), InputEvent{Text: textWithoutKeys}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("SendInput() = %v, want ErrInvalidArgument", err)
		}
	})
}

// A simulator that hangs does not confirm the end of a touch. A server that waits for its requests
// could then never end.
func TestSendInput_TouchWithoutAnswer(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]InputEvent{"up": {TouchUp: &Point{}}, "down again": {TouchDown: &Point{}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				m := mac.manager(false)
				defer m.Shutdown(t.Context())
				id := mac.create(m)
				mac.client().hangs = true
				if err := m.SendInput(t.Context(), id, InputEvent{TouchDown: &Point{}}); err != nil {
					t.Fatal(err)
				}

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					_ = m.SendInput(ctx, id, last)
				}()
				select {
				case <-returned:
				case <-time.After(time.Minute):
					t.Error("SendInput still waits although the request has ended")
				}
			})
		})
	}
}

// A client may send a touch without waiting for the answers. The finger must not stay on the screen.
func TestSendInput_TouchOfClientThatDoesNotWait(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.create(m)
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		for _, input := range []InputEvent{{TouchDown: &Point{}}, {TouchMove: &Point{}}, {TouchUp: &Point{}}} {
			if err := m.SendInput(gone, id, input); err != nil {
				t.Errorf("SendInput(%+v) = %v", input, err)
			}
			time.Sleep(time.Minute)
		}
		if got, want := mac.client().inputs, []string{"down 0,0", "move 0,0", "up 0,0"}; !slices.Equal(got, want) {
			t.Errorf("inputs = %q, want %q", got, want)
		}
	})
}

func TestSendInput_Touch(t *testing.T) {
	t.Parallel()
	down := InputEvent{TouchDown: &Point{X: 0.5, Y: 0.5}}
	move := InputEvent{TouchMove: &Point{X: 0.25, Y: 0.25}}
	up := InputEvent{TouchUp: &Point{X: 0.1, Y: 0.75}}

	// run sends the events of one session and returns what arrives at the simulator. Every event
	// has a context of its own, as in a server with one request for each.
	run := func(t *testing.T, test func(mac *fakeMac, send func(InputEvent) error)) (arrived []string) {
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			m := mac.manager(false)
			defer m.Shutdown(t.Context())
			id := mac.create(m)
			test(mac, func(input InputEvent) error {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				return m.SendInput(ctx, id, input)
			})
			arrived = mac.client().inputs
			for _, stream := range mac.client().streams {
				if !stream.closed && stream.ctx.Err() == nil {
					t.Error("a stream stays open")
				}
			}
		})
		return arrived
	}
	expect := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("inputs = %q, want %q", got, want)
		}
	}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Error(err)
		}
	}

	t.Run("drag", func(t *testing.T) {
		t.Parallel()
		expect(t, run(t, func(_ *fakeMac, send func(InputEvent) error) {
			must(t, send(down))
			must(t, send(move))
			must(t, send(move)) // too soon for a screen with 60 frames per second
			time.Sleep(time.Second / 60)
			must(t, send(move))
			must(t, send(up))
		}), "down 195,422", "move 97.5,211", "move 97.5,211", "up 39,633")
	})
	t.Run("two quick drags", func(t *testing.T) {
		t.Parallel()
		last := InputEvent{TouchMove: &Point{X: 0.75, Y: 0.25}}
		expect(t, run(t, func(_ *fakeMac, send func(InputEvent) error) {
			for range 2 {
				for _, input := range []InputEvent{down, move, move, last, up} { // all at once
					must(t, send(input))
				}
			}
		}), "down 195,422", "move 97.5,211", "move 292.5,211", "up 39,633",
			"down 195,422", "move 97.5,211", "move 292.5,211", "up 39,633")
	})
	t.Run("without a finger on the screen", func(t *testing.T) {
		t.Parallel()
		expect(t, run(t, func(_ *fakeMac, send func(InputEvent) error) {
			must(t, send(move))
			must(t, send(up))
			must(t, send(down))
			must(t, send(up))
			time.Sleep(time.Second)
			must(t, send(move))
			must(t, send(up))
		}), "down 195,422", "up 39,633")
	})
	t.Run("down again because an up got lost", func(t *testing.T) {
		t.Parallel()
		expect(t, run(t, func(_ *fakeMac, send func(InputEvent) error) {
			must(t, send(down))
			must(t, send(down))
			must(t, send(up))
		}), "down 195,422", "down 195,422", "up 39,633")
	})
	t.Run("down while another one is not finished", func(t *testing.T) {
		t.Parallel()
		expect(t, run(t, func(mac *fakeMac, send func(InputEvent) error) {
			mac.client().onOpen = func() { must(t, send(down)) }
			must(t, send(down))
			must(t, send(up))
		}), "down 195,422", "down 195,422", "up 39,633")
	})
	t.Run("down fails", func(t *testing.T) {
		t.Parallel()
		expect(t, run(t, func(mac *fakeMac, send func(InputEvent) error) {
			mac.client().downErr = errors.New("no HID")
			if err := send(down); err == nil {
				t.Error("the error is lost")
			}
			must(t, send(up))
		}))
	})
}
