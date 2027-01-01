package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const validOutput = `    FULL_PRODUCT_NAME = TestModule.app
    IPHONEOS_DEPLOYMENT_TARGET = 17.0
    PRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule
    PRODUCT_MODULE_NAME = TestModule
    TARGET_NAME = TestModule
`

// slowRunner is an xcodebuild that takes a minute, unless it is canceled.
type slowRunner struct {
	settings time.Duration // how long it takes to print them
	err      error
	app      string // is created at the start of a build, if it is set
	builds   int    // started
}

func (r *slowRunner) FetchBuildSettings(context.Context, []string) ([]byte, error) {
	time.Sleep(r.settings)
	return []byte(validOutput), nil
}

func (r *slowRunner) Build(ctx context.Context, _ []string) ([]byte, error) {
	r.builds++
	if r.app != "" {
		if err := os.MkdirAll(r.app, 0o755); err != nil {
			return nil, err
		}
	}
	select {
	case <-time.After(time.Minute):
		return nil, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newTestPreparer(t *testing.T, r Runner) *Preparer {
	t.Helper()
	pc := ProjectConfig{Project: "/src/TestProject.xcodeproj", Scheme: "TestScheme"}
	return NewPreparer(pc, ProjectDirs{Build: t.TempDir()}, false, r)
}

func TestPreparer_BuildsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &slowRunner{}
		p := newTestPreparer(t, r)
		if got := p.Cached(); got != nil {
			t.Errorf("Cached() before the build = %v, want nothing", got)
		}
		prepare := func(wantBuilt bool, wantBuilds int) *Result {
			t.Helper()
			result, err := p.Prepare(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Settings.ModuleName != "TestModule" || result.Built != wantBuilt || r.builds != wantBuilds {
				t.Errorf("module = %q, Built = %v after %d builds, want TestModule, %v after %d",
					result.Settings.ModuleName, result.Built, r.builds, wantBuilt, wantBuilds)
			}
			return result
		}

		// Every caller changes its result.
		prepare(true, 1).Settings.ModuleName = "Changed"
		prepare(false, 1).Settings.ModuleName = "Changed"
		p.Cached().Settings.ModuleName = "Changed"
		if got := p.Cached(); got.Settings.ModuleName != "TestModule" {
			t.Errorf("module in the cache = %q, want TestModule", got.Settings.ModuleName)
		}
		prepare(false, 1)

		p.Invalidate()
		if got := p.Cached(); got != nil {
			t.Errorf("Cached() after Invalidate = %v, want nothing", got)
		}
		prepare(true, 2)
	})
}

func TestPreparer_TriesAgainAfterAnError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &slowRunner{err: errors.New("exit status 65")}
		p := newTestPreparer(t, r)
		if _, err := p.Prepare(t.Context(), nil); !errors.Is(err, r.err) {
			t.Errorf("error = %v, want %v", err, r.err)
		}
		r.err = nil
		if result, err := p.Prepare(t.Context(), nil); err != nil || !result.Built {
			t.Errorf("Prepare() = %v, %v, want another build", result, err)
		}
	})
}

// A build that fails or is canceled can leave an incomplete app behind.
func TestPreparer_DoesNotReuseABrokenBuild(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		err     error
		timeout time.Duration
	}{
		"failed":   {err: errors.New("exit status 65"), timeout: time.Hour},
		"canceled": {timeout: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &slowRunner{err: tt.err}
				p := newTestPreparer(t, r)
				p.reuse = true
				r.app = filepath.Join(p.dirs.Build, "Build/Products/Debug-iphonesimulator/TestModule.app")

				ctx, cancel := context.WithTimeout(t.Context(), tt.timeout)
				defer cancel()
				if _, err := p.Prepare(ctx, nil); err == nil {
					t.Fatal("the first build did not fail")
				}
				r.err = nil
				if result, err := p.Prepare(t.Context(), nil); err != nil || !result.Built {
					t.Fatalf("Prepare() = %+v, %v, want another build", result, err)
				}
				p.Invalidate()
				if result, err := p.Prepare(t.Context(), nil); err != nil || result.Built {
					t.Errorf("Prepare() = %+v, %v, want the app of the second build", result, err)
				}
			})
		})
	}
}

func TestPreparer_TellsWhenTheBuildStarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newTestPreparer(t, &slowRunner{settings: 5 * time.Second})
		// The first two come before the build, the third during the build and the last one after it.
		arrivals := []time.Duration{0, time.Second, 10 * time.Second, 2 * time.Minute}
		want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 0}

		start := time.Now()
		told := make([]time.Duration, len(arrivals))
		var callers sync.WaitGroup
		for i, arrival := range arrivals {
			callers.Go(func() {
				time.Sleep(arrival)
				if _, err := p.Prepare(t.Context(), func() { told[i] = time.Since(start) }); err != nil {
					t.Error(err)
				}
			})
		}
		callers.Wait()
		if !slices.Equal(told, want) {
			t.Errorf("told of the build after %v, want %v", told, want)
		}
	})
}

// Several streams start at the same time, and some of them can end before the build does.
func TestPreparer_SharesARunningBuild(t *testing.T) {
	t.Parallel()
	buildErr := errors.New("exit status 65")
	type outcome struct {
		after time.Duration
		built bool
		err   error
	}
	// A stream starts each second. The value is how long it runs, 0 for longer than the build.
	tests := []struct {
		name       string
		buildErr   error
		streams    []time.Duration
		want       []outcome
		wantBuilds int
	}{
		{
			"all wait", nil, []time.Duration{0, 0, 0},
			[]outcome{{60 * time.Second, true, nil}, {59 * time.Second, false, nil}, {58 * time.Second, false, nil}}, 1,
		},
		{
			"build fails", buildErr, []time.Duration{0, 0},
			[]outcome{{60 * time.Second, false, buildErr}, {59 * time.Second, false, buildErr}}, 1,
		},
		{
			"waiting stream ends", nil, []time.Duration{0, 5 * time.Second},
			[]outcome{{60 * time.Second, true, nil}, {5 * time.Second, false, context.DeadlineExceeded}}, 1,
		},
		{
			"building stream ends", nil, []time.Duration{10 * time.Second, 0, 0},
			[]outcome{{10 * time.Second, false, context.DeadlineExceeded}, {69 * time.Second, true, nil}, {68 * time.Second, false, nil}}, 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &slowRunner{err: tt.buildErr}
				p := newTestPreparer(t, r)
				outcomes := make([]chan outcome, len(tt.streams))
				for i, lifetime := range tt.streams {
					ctx := t.Context()
					if lifetime > 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, lifetime)
						defer cancel()
					}
					outcomes[i] = make(chan outcome, 1)
					go func() {
						start := time.Now()
						result, err := p.Prepare(ctx, nil)
						if err == nil && (result == nil || result.Settings.ModuleName != "TestModule") {
							t.Errorf("stream %d: result = %v without an error", i, result)
						}
						outcomes[i] <- outcome{time.Since(start), result != nil && result.Built, err}
					}()
					time.Sleep(time.Second)
				}
				rebuilt := 0
				for i, want := range tt.want {
					got := <-outcomes[i]
					if !errors.Is(got.err, want.err) {
						t.Errorf("stream %d: error = %v, want %v", i, got.err, want.err)
					}
					if i > 0 && tt.wantBuilds > 1 { // either of the remaining ones takes over
						if got.built {
							rebuilt++
						}
						continue
					}
					if got.after != want.after || got.built != want.built {
						t.Errorf("stream %d: done after %v, built = %v, want %v, %v", i, got.after, got.built, want.after, want.built)
					}
				}
				if r.builds != tt.wantBuilds || rebuilt != tt.wantBuilds-1 {
					t.Errorf("%d builds, %d by waiting streams, want %d, %d", r.builds, rebuilt, tt.wantBuilds, tt.wantBuilds-1)
				}
			})
		})
	}
}
