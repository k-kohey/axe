package idb

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

type bootLimits struct {
	stall  time.Duration // how long a boot may take to reach a new phase before it counts as hanging
	notice time.Duration // how often a slow boot is reported
	poll   time.Duration
}

// The boot as a whole has no limit: the first one of a simulator migrates its data in many
// steps, and a boot that is stopped has to start over. On an overloaded Mac we saw one step
// take 191 seconds, in a boot that went on afterwards.
var defaultBootLimits = bootLimits{stall: 5 * time.Minute, notice: time.Minute, poll: time.Second}

// bootStatus matches the line that idb_companion logs every second during a boot, such as:
//
//	[<udid>] Boot Status Changed: WaitingOnDataMigration | Elapsed 19.0 | Migration Phase 'Running plugin com.apple.locationd.migrator (...)' | Migration Elapsed 12.7
var bootStatus = regexp.MustCompile(`Boot Status Changed: (\w+)(?:.*Migration Phase '([^']*)')?`)

// bootProgress is the stderr of idb_companion --boot. It keeps what is written to it and
// follows the phases of the boot.
type bootProgress struct {
	started time.Time

	mu      sync.Mutex
	log     bytes.Buffer
	partial []byte // the last line, until it is complete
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
	p.log.Write(data)
	p.partial = append(p.partial, data...)
	for {
		line, rest, complete := bytes.Cut(p.partial, []byte("\n"))
		if !complete {
			return len(data), nil
		}
		p.partial = rest
		match := bootStatus.FindSubmatch(line)
		if match == nil {
			continue
		}
		p.phase = strings.TrimSpace(fmt.Sprintf("%s %s", match[1], match[2]))
		// iOS repeats a step of the migration that hangs. Going back is not progress, or a boot
		// that does so again and again would never end.
		if !p.reached[p.phase] {
			p.reached[p.phase] = true
			p.since = time.Now()
		}
	}
}

func (p *bootProgress) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.String()
}

func (p *bootProgress) current() (phase string, since time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.phase, p.since
}

// watch reports a slow boot, and calls stop if the boot hangs. It returns when ctx ends.
func (p *bootProgress) watch(ctx context.Context, udid string, limits bootLimits, stop context.CancelCauseFunc) {
	ticker := time.NewTicker(limits.poll)
	defer ticker.Stop()
	noticed := p.started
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
	}
}
