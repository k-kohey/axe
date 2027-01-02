package simdevice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

type bootLimits struct {
	stall  time.Duration // how long a boot may take to reach a new phase before it counts as hanging
	notice time.Duration // how often a slow boot is reported
	check  time.Duration // how often to look whether the simulator was shut down in the meantime
	answer time.Duration // how long that may take, because simctl can hang together with the boot
	poll   time.Duration
}

// The boot as a whole has no limit: the first one of a simulator migrates its data in many
// steps, and a boot that is stopped has to start over. On an overloaded Mac we saw one step
// take 191 seconds, in a boot that went on afterwards.
var defaultBootLimits = bootLimits{stall: 5 * time.Minute, notice: time.Minute, check: 10 * time.Second, answer: 10 * time.Second, poll: time.Second}

// bootProgress is the stdout of simctl bootstatus, and follows the phases of the boot in it. Every second
// of a boot looks like this, where only some phases have a reason:
//
//	[2027-01-02 01:14:45 +0000] Status=2, isTerminal=NO, Elapsed=00:16.
//		Waiting on Data Migration
//			Reason:Running plugin com.apple.MobileSafari.migrator (MobileSafari.migrator)
//			Migration Elapsed:00:11 seconds
type bootProgress struct {
	started time.Time

	mu      sync.Mutex
	lines   lineSplitter
	waiting string // the last line that tells what the boot waits for
	phase   string
	reached map[string]bool // phases so far
	since   time.Time       // when the last new phase began
}

func newBootProgress() *bootProgress {
	now := time.Now()
	return &bootProgress{started: now, phase: "starting", reached: make(map[string]bool), since: now}
}

func (p *bootProgress) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for line := range p.lines.split(data) {
		reason, hasReason := strings.CutPrefix(line, "Reason:")
		switch {
		case strings.HasPrefix(line, "Waiting on ") && line != p.waiting:
			p.waiting = line
			p.reach(line)
		case hasReason && reason != "(null)":
			p.reach(p.waiting + ": " + reason)
		}
	}
	return len(data), nil
}

func (p *bootProgress) reach(phase string) {
	p.phase = phase
	// iOS repeats a step of the migration that hangs. Going back is not progress, or a boot
	// that does so again and again would never end.
	if !p.reached[phase] {
		p.reached[phase] = true
		p.since = time.Now()
	}
}

func (p *bootProgress) current() (phase string, since time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.phase, p.since
}

// watch reports a slow boot, and calls stop if the boot hangs or the simulator is shut down, for which
// bootstatus would wait forever. It returns when ctx ends.
func (p *bootProgress) watch(ctx context.Context, udid string, limits bootLimits, isShutdown func(context.Context) bool, stop context.CancelCauseFunc) {
	ticker := time.NewTicker(limits.poll)
	defer ticker.Stop()
	noticed, checked := p.started, p.started
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		phase, since := p.current()
		if time.Since(since) > limits.stall {
			stop(fmt.Errorf("no progress for %v, last phase: %s", limits.stall, phase))
			return
		}
		if time.Since(noticed) > limits.notice {
			noticed = time.Now()
			slog.Warn("The simulator is still booting. The first boot of a new one takes minutes on a busy Mac",
				"udid", udid, "elapsed", time.Since(p.started).Round(time.Second), "phase", phase)
		}
		if time.Since(checked) > limits.check {
			if isShutdown(ctx) {
				stop(errors.New("the simulator was shut down while it was booting"))
				return
			}
			checked = time.Now()
		}
	}
}
