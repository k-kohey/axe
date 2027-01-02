package build

import (
	"context"
	"sync"
)

// Preparer caches the result of Prepare() so that multiple callers
// (e.g. report-mode captures or concurrent serve-mode streams) pay the cost
// of FetchSettings + Build + ExtractCompilerPaths only once.
//
// Concurrent callers that arrive while a Prepare is already in-flight
// block on the same operation rather than starting a second one.
type Preparer struct {
	mu     sync.Mutex
	flight *inFlight
	cache  *Result
	pc     ProjectConfig
	dirs   ProjectDirs
	reuse  bool
	broken bool // the last build did not succeed, so what it left behind must not be reused
	r      Runner
}

// inFlight represents a Prepare() call that is currently executing.
// Other goroutines wait on done and then read the other fields.
type inFlight struct {
	building chan struct{} // closed when xcodebuild starts to build
	done     chan struct{}
	res      *Result
	err      error
	canceled bool // the caller gave up, which says nothing about the build
}

// NewPreparer creates a Preparer for the given project configuration.
func NewPreparer(pc ProjectConfig, dirs ProjectDirs, reuse bool, r Runner) *Preparer {
	return &Preparer{
		pc:    pc,
		dirs:  dirs,
		reuse: reuse,
		r:     r,
	}
}

// Prepare returns a cached Result or runs the full build pipeline.
// The returned Result is always a clone — callers may mutate it freely
// without affecting the cache or other callers.
//
// Errors are never cached: a subsequent call will retry the pipeline. Neither is build info, which is read
// quickly and which the other build system may have written again.
//
// onBuild may be nil. It is called when the caller starts to wait for xcodebuild to build the app,
// which another caller may have started. Without a build, it is not called.
func (p *Preparer) Prepare(ctx context.Context, onBuild func()) (*Result, error) {
	if onBuild == nil {
		onBuild = func() {}
	}
	for {
		p.mu.Lock()
		if p.cache != nil && !p.pc.UsesBuildInfo() {
			defer p.mu.Unlock()
			return notBuilt(p.cache), nil
		}
		f := p.flight
		if f == nil {
			f = &inFlight{building: make(chan struct{}), done: make(chan struct{})}
			p.flight = f
			p.mu.Unlock()
			return p.run(ctx, f, onBuild)
		}
		p.mu.Unlock()

		// Another goroutine is already running Prepare.
		// Wait for it to finish, but bail out if our own context is cancelled.
		select {
		case <-f.building:
			onBuild()
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.err == nil {
			return notBuilt(f.res), nil
		}
		if !f.canceled {
			return nil, f.err
		}
		// For example, the other stream was removed. This one still needs the build.
	}
}

func (p *Preparer) run(ctx context.Context, f *inFlight, onBuild func()) (*Result, error) {
	p.mu.Lock()
	reuse := p.reuse && !p.broken
	p.mu.Unlock()
	started := false
	f.res, f.err = Prepare(ctx, p.pc, p.dirs, reuse, &announcedBuild{Runner: p.r, announce: func() {
		started = true
		close(f.building)
		onBuild()
	}})
	f.canceled = f.err != nil && ctx.Err() != nil

	p.mu.Lock()
	p.flight = nil
	if f.err == nil {
		p.cache = f.res
	}
	if started {
		p.broken = f.err != nil
	}
	p.mu.Unlock()
	close(f.done)

	if f.err != nil {
		return nil, f.err
	}
	return cloneResult(f.res), nil
}

// announcedBuild calls announce right before the build, which can start long after Prepare was called:
// the settings come first, and another process may be using the build directory.
type announcedBuild struct {
	Runner
	announce func()
}

func (b *announcedBuild) Build(ctx context.Context, args []string) ([]byte, error) {
	b.announce()
	return b.Runner.Build(ctx, args)
}

// notBuilt returns a clone for a caller that did not run the build itself.
func notBuilt(in *Result) *Result {
	r := cloneResult(in)
	r.Built = false
	return r
}

// Invalidate clears the cached result so that the next Prepare() call
// runs the full pipeline again.
// If a Prepare call is currently in-flight, Invalidate has no effect on
// that call's result; the in-flight result will still be cached on success.
func (p *Preparer) Invalidate() {
	p.mu.Lock()
	p.cache = nil
	p.mu.Unlock()
}

// Cached returns the cached Result without triggering a Prepare.
// Returns nil if no result has been cached yet.
func (p *Preparer) Cached() *Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cache == nil {
		return nil
	}
	return cloneResult(p.cache)
}

// cloneResult returns a shallow copy of the Result with a cloned Settings.
// Built is preserved from the original.
func cloneResult(in *Result) *Result {
	return &Result{
		Settings: in.Settings.Clone(),
		Dirs:     in.Dirs,
		Built:    in.Built,
	}
}
