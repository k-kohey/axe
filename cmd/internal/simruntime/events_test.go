package simruntime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
)

// describe returns the events that have arrived, and "end" if no more can come.
func describe(events <-chan Event) []string {
	synctest.Wait()
	var all []string
	for {
		select {
		case event, ok := <-events:
			switch {
			case !ok:
				return append(all, "end")
			case event.Status != nil:
				all = append(all, event.Status.Phase)
			case event.Stopped != nil:
				all = append(all, "stopped: "+event.Stopped.Reason)
			case event.Error != nil:
				all = append(all, "error: "+event.Error.Message)
			}
		default:
			return all
		}
	}
}

func TestSubscribeEvents(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		mac.leaveRunning(mac.app("v1"))
		m := mac.manager(true)
		id := mac.create(m)
		subscribe := func(ctx context.Context) <-chan Event {
			events, err := m.SubscribeEvents(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return events
		}
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		events, left, slow := subscribe(t.Context()), subscribe(ctx), subscribe(t.Context())
		expect := func(when string, events <-chan Event, want ...string) {
			t.Helper()
			if got := describe(events); !slices.Equal(got, want) {
				t.Errorf("%s: events = %q, want %q", when, got, want)
			}
		}

		if err := m.InstallApp(t.Context(), id, mac.app("v1")); err != nil {
			t.Fatal(err)
		}
		expect("installation", events, "installing")
		if _, err := m.StartOver(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		expect("restart of the simulator", events, "booting", "starting_idb")
		if _, err := m.LaunchApp(t.Context(), id, testBundleID, nil, nil); err != nil {
			t.Fatal(err)
		}
		expect("launch", events, "launching", "running")

		leave()
		expect("a reader that leaves", left, "installing", "booting", "starting_idb", "launching", "running", "end")
		for range 20 { // more than wait for the slow reader, which must not block the others
			if _, err := m.LaunchApp(t.Context(), id, testBundleID, nil, nil); err != nil {
				t.Fatal(err)
			}
			expect("another launch", events, "launching", "running")
		}

		if err := m.StopSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		expect("stop", events, "stopped: stopped", "end")
		if all := describe(slow); all[len(all)-1] != "end" {
			t.Errorf("the slow reader gets no end, but %q", all)
		}
	})
}

// The user has to hear that the simulator is gone, for example because somebody shut it down.
func TestSubscribeEvents_SimulatorGoesAway(t *testing.T) {
	t.Parallel()
	for want, reason := range map[string]error{
		"error: idb_companion ended, probably together with the simulator": nil,
		"error: signal: killed": errors.New("signal: killed"),
	} {
		withFakeMac(t, func(t *testing.T, mac *fakeMac) {
			m := mac.manager(true)
			id := mac.start(m, mac.app("v1"))
			events, err := m.SubscribeEvents(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			mac.calls()
			mac.client().companion.end(reason)
			if got := describe(events); !slices.Equal(got, []string{want}) {
				t.Errorf("events = %q, want %q", got, want)
			}

			// It may still run, but is no good for the next session.
			if err := m.StopSession(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			mac.expectCalls("stop", shutdown)
			mac.expectReleased("stop", false)
		})
	}
}
