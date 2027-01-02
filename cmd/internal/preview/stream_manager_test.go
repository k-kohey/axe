package preview

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// eventLog keeps the events that Serve emits.
type eventLog struct {
	mu     sync.Mutex
	events []*pb.Event
}

func (l *eventLog) emit(event *pb.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

// of returns the events of a stream so far.
func (l *eventLog) of(streamID string) []*pb.Event {
	return slices.DeleteFunc(l.all(), func(e *pb.Event) bool { return e.GetStreamId() != streamID })
}

func (l *eventLog) all() []*pb.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// statuses returns those that were sent about a stream.
func (l *eventLog) statuses(streamID string) []*pb.StreamStatus {
	var statuses []*pb.StreamStatus
	for _, e := range l.of(streamID) {
		if status := e.GetStreamStatus(); status != nil {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

func (l *eventLog) phases(streamID string) []string {
	var phases []string
	for _, status := range l.statuses(streamID) {
		phases = append(phases, status.GetPhase())
	}
	return phases
}

// nopRunners returns no-op fakes for all runner interfaces.
func nopRunners() runners {
	return runners{build: &fakeBuildRunner{}, toolchain: &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}, copier: &fakeFileCopier{}, sources: &errSourceLister{}}
}

// newTestStreamManagerWithRunners creates a StreamManager for tests of a single stream's loop, which
// need no project. TestServe_* cover whole streams.
func newTestStreamManager() *StreamManager {
	tools := nopRunners()
	preparer := build.NewPreparer(ProjectConfig{}, build.ProjectDirs{}, false, tools.build)
	return newStreamManager(newFakeSimRuntimeManager().forAll, func(*pb.Event) {}, Options{MaxThunkFiles: 32}, tools, preparer, &buildLog{}, nil)
}

// All streams use one build directory, so each has to know what the builds of the others did.
func TestStreamManager_StreamsShareTheirBuilds(t *testing.T) {
	t.Parallel()
	sm := newTestStreamManager()
	config := func() launchConfig {
		return sm.launchConfig(&stream{}, "", &build.Settings{}, true)
	}
	first, second := config(), config()
	if first.builds == nil || first.builds != second.builds {
		t.Errorf("build logs = %p and %p, want the same one", first.builds, second.builds)
	}
	if first.indexCache == nil || first.indexCache != second.indexCache {
		t.Errorf("index caches = %p and %p, want the same one", first.indexCache, second.indexCache)
	}
}

func TestStreamManager_TellsWhatTheStartWaitsFor(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		boot, build time.Duration // 0 for no build
		want        []string
	}{
		"build takes longer": {time.Second, time.Minute, []string{"booting", "building"}},
		"boot takes longer":  {2 * time.Minute, time.Minute, []string{"booting", "building", "booting"}},
		"nothing to build":   {time.Minute, 0, []string{"booting", "reusing_build"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				takes := func(d time.Duration) func(context.Context) error {
					return func(context.Context) error { time.Sleep(d); return nil }
				}
				pc := ProjectConfig{Project: "/src/Hoge.xcodeproj"}
				dirs := build.ProjectDirs{Build: t.TempDir()}
				if tt.build == 0 {
					if err := os.MkdirAll(filepath.Join(dirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				runtime := newFakeSimRuntimeManager()
				runtime.onCreate = takes(tt.boot)
				preparer := build.NewPreparer(pc, dirs, true, &stepBuildRunner{
					fakeBuildRunner: fakeBuildRunner{fetchOutput: []byte(testModuleSettings)}, onFetch: nothing, onBuild: takes(tt.build),
				})
				var events eventLog
				sm := newStreamManager(runtime.forAll, events.emit, Options{PC: pc}, nopRunners(), preparer, &buildLog{}, nil)
				if _, _, err := sm.bootAndBuild(t.Context(), &stream{streamClient: streamClient{"a", events.emit}}); err != nil {
					t.Fatal(err)
				}
				phases := events.phases("a")
				if !slices.Equal(phases, tt.want) {
					t.Errorf("phases = %q, want %q", phases, tt.want)
				}
			})
		})
	}
}
