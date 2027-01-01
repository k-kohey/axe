package watch

import "time"

const (
	// TrackedDebounceDelay is the debounce delay for tracked file changes
	// (target file or 1-level dependencies). Short because hot-reload is fast.
	TrackedDebounceDelay = 200 * time.Millisecond

	// DepDebounceDelay is the debounce delay for untracked dependency changes.
	// Longer because these trigger a full project rebuild.
	DepDebounceDelay = 500 * time.Millisecond
)

// Debouncer tells when files have stopped changing, separately for tracked files (hot-reload)
// and for other dependencies (full rebuild).
//
// It belongs to one event loop, which calls HandleFileChange for each change and receives from
// TrackedCh and DepCh. Both are the channels of timers, so a signal that the loop has not received
// yet disappears when a later change or Reset makes it obsolete.
type Debouncer struct {
	TrackedCh <-chan time.Time
	DepCh     <-chan time.Time // call ClearDepTimer after receiving from it

	tracked, dep *time.Timer
	depPending   bool // until the loop has received the signal, which may be later than the timer
}

// NewDebouncer creates a Debouncer without any pending signal.
func NewDebouncer() *Debouncer {
	d := &Debouncer{tracked: time.NewTimer(time.Hour), dep: time.NewTimer(time.Hour)}
	d.TrackedCh, d.DepCh = d.tracked.C, d.dep.C
	d.Reset()
	return d
}

// HandleFileChange classifies a file change and starts/resets the
// appropriate debounce timer. trackedSet contains the set of tracked
// file paths (cleaned) for efficient lookup.
func (d *Debouncer) HandleFileChange(cleanPath string, trackedSet map[string]bool) {
	if !trackedSet[cleanPath] {
		d.tracked.Stop()
		d.depPending = true
		d.dep.Reset(DepDebounceDelay)
		return
	}
	// A pending rebuild will include this change too.
	if !d.depPending {
		d.tracked.Reset(TrackedDebounceDelay)
	}
}

// ClearDepTimer lets tracked changes use the fast path again, after the signal of DepCh
// has been received.
func (d *Debouncer) ClearDepTimer() { d.depPending = false }

// Reset drops all pending signals. Use this on file switch
// to prevent changes of the old file from updating the new one.
func (d *Debouncer) Reset() {
	d.tracked.Stop()
	d.dep.Stop()
	d.depPending = false
}

// Stop releases the timers. Call this when the event loop exits.
func (d *Debouncer) Stop() { d.Reset() }
