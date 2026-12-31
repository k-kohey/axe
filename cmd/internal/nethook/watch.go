package nethook

import (
	"context"
	"reflect"
	"time"
)

const watchInterval = 300 * time.Millisecond

// Watch calls changed with the new rules each time the rules file, or a file
// that it refers to, gets new content. It calls changed with an error when the
// new content has a mistake; the rules from before then still hold. It returns
// when ctx ends.
//
// Watch compares content instead of listening for file events. Editors replace
// files in different ways, and a rules file can refer to a file that does not
// exist yet. Rules files are small, so reading them is cheap.
func (r *Rules) Watch(ctx context.Context, changed func(*Rules, error)) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	current := r         // what the caller has
	reported := ""       // the mistake that the caller knows about
	var previous reading // content is new only if it is seen twice, because a save can be half done
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		now := r.read()
		settled := now.equal(previous)
		previous = now
		switch {
		case !settled:
		case now.mistake != "":
			if now.mistake != reported {
				reported = now.mistake
				changed(nil, now.err)
			}
		default:
			reported = ""
			if !now.rules.equal(current) {
				current = now.rules
				changed(current, nil)
			}
		}
	}
}

// Latest returns the rules as the file has them now, or r if it has a mistake.
func (r *Rules) Latest() *Rules {
	if latest, err := Load(r.path); err == nil {
		return latest
	}
	return r
}

// reading is the outcome of loading the file once.
type reading struct {
	rules   *Rules
	err     error
	mistake string // the text of err
}

func (r *Rules) read() reading {
	rules, err := Load(r.path)
	if err != nil {
		return reading{err: err, mistake: err.Error()}
	}
	return reading{rules: rules}
}

func (a reading) equal(b reading) bool {
	return a.mistake == b.mistake && a.rules.equal(b.rules)
}

func (r *Rules) equal(other *Rules) bool { return reflect.DeepEqual(r, other) }
