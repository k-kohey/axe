package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

// parsedEvent is a loosely-typed event representation for test assertions.
// We parse the JSON Lines output generically because the EventWriter now uses protojson,
// which differs from encoding/json in zero-value omission.
type parsedEvent struct {
	StreamID      string
	Frame         map[string]any
	StreamStarted map[string]any
	StreamStopped map[string]any
	StreamStatus  map[string]any
	InputStatus   map[string]any
}

// collectEvents parses all JSON Lines from a buffer into parsedEvents.
func collectEvents(t *testing.T, buf *syncBuffer) []parsedEvent {
	t.Helper()
	var events []parsedEvent
	scanner := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for scanner.Scan() {
		var raw map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &raw); err != nil {
			t.Errorf("invalid JSON line: %s", scanner.Text())
			continue
		}
		e := parsedEvent{StreamID: fmt.Sprint(raw["streamId"])}
		if v, ok := raw["frame"].(map[string]any); ok {
			e.Frame = v
		}
		if v, ok := raw["streamStarted"].(map[string]any); ok {
			e.StreamStarted = v
		}
		if v, ok := raw["streamStopped"].(map[string]any); ok {
			e.StreamStopped = v
		}
		if v, ok := raw["streamStatus"].(map[string]any); ok {
			e.StreamStatus = v
		}
		if v, ok := raw["inputStatus"].(map[string]any); ok {
			e.InputStatus = v
		}
		events = append(events, e)
	}
	return events
}

// filterEvents returns events matching the given streamID.
func filterEvents(events []parsedEvent, streamID string) []parsedEvent {
	var filtered []parsedEvent
	for _, e := range events {
		if e.StreamID == streamID {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

// nopRunners returns no-op fakes for all runner interfaces.
func nopRunners() runners {
	return runners{build: &fakeBuildRunner{}, toolchain: &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}, copier: &fakeFileCopier{}, sources: &errSourceLister{}}
}

// newTestStreamManagerWithRunners creates a StreamManager for tests of a single stream's loop, which
// need no project. TestServe_* cover whole streams.
func newTestStreamManagerWithRunners(ew *protocol.EventWriter) *StreamManager {
	tools := nopRunners()
	preparer := build.NewPreparer(ProjectConfig{}, build.ProjectDirs{}, false, tools.build)
	return newStreamManager(newFakeSimRuntimeManager().forAll, ew, Options{MaxThunkFiles: 32}, tools, preparer, &buildLog{}, nil)
}

// syncBuffer is a thread-safe bytes.Buffer wrapper for use as an io.Writer
// shared between goroutines (e.g. EventWriter + test assertions).
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (sb *syncBuffer) Write(p []byte) (int, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return sb.buf.Write(p)
}

func (sb *syncBuffer) Bytes() []byte {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return append([]byte(nil), sb.buf.Bytes()...)
}

// All streams use one build directory, so each has to know what the builds of the others did.
func TestStreamManager_StreamsShareTheirBuilds(t *testing.T) {
	t.Parallel()
	sm := newTestStreamManagerWithRunners(protocol.NewEventWriter(&syncBuffer{}))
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
				var events syncBuffer
				ew := protocol.NewEventWriter(&events)
				sm := newStreamManager(runtime.forAll, ew, Options{PC: pc}, nopRunners(), preparer, &buildLog{}, nil)
				if _, _, err := sm.bootAndBuild(t.Context(), &stream{streamClient: streamClient{streamID: "a", ew: ew}}); err != nil {
					t.Fatal(err)
				}
				var phases []string
				for _, e := range collectEvents(t, &events) {
					phases = append(phases, fmt.Sprint(e.StreamStatus["phase"]))
				}
				if !slices.Equal(phases, tt.want) {
					t.Errorf("phases = %q, want %q", phases, tt.want)
				}
			})
		})
	}
}
