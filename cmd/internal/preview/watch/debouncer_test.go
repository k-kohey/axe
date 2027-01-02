package watch

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// step is something that the event loop does at a time after its start.
type step struct {
	at time.Duration
	do func(*Debouncer)
}

func change(path string) func(*Debouncer) {
	tracked := map[string]bool{"/src/HogeView.swift": true, "/src/Child.swift": true}
	return func(d *Debouncer) { d.HandleFileChange(path, tracked) }
}

// busyBefore is for a loop that is still occupied when the change arrives.
func busyBefore(do func(*Debouncer)) func(*Debouncer) {
	return func(d *Debouncer) {
		time.Sleep(time.Second)
		do(d)
	}
}

// runLoop runs an event loop like that of a preview and returns the signals it receives. Tracked
// changes need a rebuild if rebuild is true.
func runLoop(steps []step, rebuild bool) []string {
	d := NewDebouncer()
	defer d.Stop()
	start := time.Now()
	var signals []string
	for {
		var next <-chan time.Time
		if len(steps) > 0 {
			next = time.After(steps[0].at - time.Since(start))
		}
		select {
		case <-next:
			steps[0].do(d)
			steps = steps[1:]
		case <-d.TrackedCh:
			d.Received()
			if !rebuild {
				signals = append(signals, "reload at "+time.Since(start).String())
			} else if !d.PostponeRebuild() {
				signals = append(signals, "rebuild at "+time.Since(start).String())
			}
		case <-d.DepCh:
			d.Received()
			if !d.PostponeRebuild() {
				signals = append(signals, "rebuild at "+time.Since(start).String())
			}
		case <-time.After(24 * time.Hour):
			return signals
		}
	}
}

func TestDebouncer(t *testing.T) {
	t.Parallel()

	tracked, otherTracked, untracked := change("/src/HogeView.swift"), change("/src/Child.swift"), change("/src/Model.swift")
	tests := []struct {
		name  string
		steps []step
		want  []string
	}{
		{"no change", nil, nil},
		{"tracked file", []step{{0, tracked}}, []string{"reload at 50ms"}},
		{"untracked file", []step{{0, untracked}}, []string{"rebuild at 500ms"}},
		{
			"tracked files that keep changing",
			[]step{{0, tracked}, {40 * time.Millisecond, otherTracked}, {80 * time.Millisecond, tracked}},
			[]string{"reload at 130ms"},
		},
		{
			"untracked file that keeps changing",
			[]step{{0, untracked}, {400 * time.Millisecond, untracked}, {800 * time.Millisecond, untracked}},
			[]string{"rebuild at 1.3s"},
		},
		{
			"rebuild replaces a pending reload",
			[]step{{0, tracked}, {40 * time.Millisecond, untracked}},
			[]string{"rebuild at 540ms"},
		},
		{
			"pending rebuild includes a tracked change",
			[]step{{0, untracked}, {100 * time.Millisecond, tracked}},
			[]string{"rebuild at 500ms"},
		},
		{
			"tracked change after a rebuild",
			[]step{{0, untracked}, {600 * time.Millisecond, tracked}},
			[]string{"rebuild at 500ms", "reload at 650ms"},
		},
		{"reset drops a pending reload", []step{{0, tracked}, {40 * time.Millisecond, (*Debouncer).Reset}}, nil},
		{
			"reset drops a pending rebuild",
			[]step{{0, untracked}, {100 * time.Millisecond, (*Debouncer).Reset}, {200 * time.Millisecond, tracked}},
			[]string{"reload at 250ms"},
		},
		{"stop", []step{{0, untracked}, {0, (*Debouncer).Stop}}, nil},

		// The delay of the first change ends while the loop cannot receive the signal.
		{
			"busy, then another tracked change",
			[]step{{0, tracked}, {0, busyBefore(tracked)}},
			[]string{"reload at 1.05s"},
		},
		{
			"busy, then an untracked change",
			[]step{{0, tracked}, {0, busyBefore(untracked)}},
			[]string{"rebuild at 1.5s"},
		},
		{
			"busy, then another untracked change",
			[]step{{0, untracked}, {0, busyBefore(untracked)}},
			[]string{"rebuild at 1.5s"},
		},
		{"busy, then reset of a reload", []step{{0, tracked}, {0, busyBefore((*Debouncer).Reset)}}, nil},
		{"busy, then reset of a rebuild", []step{{0, untracked}, {0, busyBefore((*Debouncer).Reset)}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				if got := runLoop(tt.steps, false); !slices.Equal(got, tt.want) {
					t.Errorf("signals = %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// Files that are saved one after another should not cause one rebuild each.
func TestDebouncer_PostponeRebuild(t *testing.T) {
	t.Parallel()

	const ms = time.Millisecond
	tracked, otherTracked, untracked := change("/src/HogeView.swift"), change("/src/Child.swift"), change("/src/Model.swift")
	tests := []struct {
		name  string
		steps []step
		want  []string
	}{
		{"one file", []step{{0, tracked}}, []string{"rebuild at 200ms"}},
		{"another tracked file", []step{{0, tracked}, {100 * ms, otherTracked}}, []string{"rebuild at 300ms"}},
		{"another untracked file", []step{{0, tracked}, {100 * ms, untracked}}, []string{"rebuild at 600ms"}},
		{"an untracked file first", []step{{0, untracked}, {100 * ms, tracked}}, []string{"rebuild at 500ms"}},
		{"a file after the rebuild", []step{{0, tracked}, {300 * ms, tracked}}, []string{"rebuild at 200ms", "rebuild at 500ms"}},
		{"reset in the meantime", []step{{0, tracked}, {100 * ms, (*Debouncer).Reset}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				if got := runLoop(tt.steps, true); !slices.Equal(got, tt.want) {
					t.Errorf("signals = %q, want %q", got, tt.want)
				}
			})
		})
	}
}
