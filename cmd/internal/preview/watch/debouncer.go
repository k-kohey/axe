package watch

import "time"

const (
	// TrackedDebounceDelay is the debounce delay for tracked file changes
	// (target file or 1-level dependencies). It only has to cover an editor that writes one file in
	// several steps. Another file that is saved later gets its own reload, which takes less than a
	// second, while this delay comes on top of every edit.
	TrackedDebounceDelay = 50 * time.Millisecond

	// TrackedRebuildDelay is the delay for tracked file changes that turn out to need a rebuild. A
	// second rebuild for a file that is saved a moment later would cost many seconds.
	TrackedRebuildDelay = 200 * time.Millisecond

	// DepDebounceDelay is the debounce delay for untracked dependency changes.
	// Longer because these trigger a full project rebuild.
	DepDebounceDelay = 500 * time.Millisecond
)

// Debouncer tells when files have stopped changing, separately for tracked files (hot-reload)
// and for other dependencies (full rebuild).
//
// It belongs to one event loop, which calls HandleFileChange for each change and receives from
// TrackedCh and DepCh, and then calls Received. Both are the channels of timers, so a signal that the loop
// has not received yet disappears when a later change or Reset makes it obsolete.
type Debouncer struct {
	TrackedCh, DepCh <-chan time.Time

	tracked, dep *time.Timer
	// At most one signal is pending, until the loop has received it, which may be later than the timer.
	trackedPending, depPending bool
	settled                    bool // the last signal came late enough for a rebuild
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
		d.trackedPending, d.depPending = false, true
		d.settled = true
		d.dep.Reset(DepDebounceDelay)
		return
	}
	// A pending rebuild will include this change too.
	if !d.depPending {
		d.settled = false
		d.trackedPending = true
		d.tracked.Reset(TrackedDebounceDelay)
	}
}

// PostponeRebuild is for a loop that has received a signal and finds that it needs a rebuild. It
// reports whether the loop should wait, because more files may follow. In this case, TrackedCh
// signals again once they have had the time to.
func (d *Debouncer) PostponeRebuild() bool {
	if d.settled {
		return false
	}
	d.settled = true
	d.trackedPending = true
	d.tracked.Reset(TrackedRebuildDelay - TrackedDebounceDelay)
	return true
}

// Received records that the loop has received a signal. Tracked changes use the fast path again.
func (d *Debouncer) Received() { d.trackedPending, d.depPending = false, false }

// Pending reports whether the loop has yet to react to a change.
func (d *Debouncer) Pending() bool { return d.trackedPending || d.depPending }

// Reset drops all pending signals. Use this on file switch
// to prevent changes of the old file from updating the new one.
func (d *Debouncer) Reset() {
	d.tracked.Stop()
	d.dep.Stop()
	d.Received()
}

// Stop releases the timers. Call this when the event loop exits.
func (d *Debouncer) Stop() { d.Reset() }
