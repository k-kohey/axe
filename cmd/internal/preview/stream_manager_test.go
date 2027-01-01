package preview

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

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
func nopRunners() (BuildRunner, ToolchainRunner, FileCopier, SourceLister) {
	return &fakeBuildRunner{}, &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}, &fakeFileCopier{}, &errSourceLister{}
}

// newTestStreamManagerWithRunners creates a StreamManager for tests of a single stream's loop, which
// need no project. TestServe_* cover whole streams.
func newTestStreamManagerWithRunners(ew *protocol.EventWriter) *StreamManager {
	br, tc, fc, sl := nopRunners()
	pc := ProjectConfig{}
	preparer := build.NewPreparer(pc, build.ProjectDirs{}, false, br)
	return newStreamManager(newFakeSimRuntimeManager(), ew, pc, "", preparer, &buildLog{}, br, tc, fc, sl, false, 32, 0)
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
	config := func() launchThunkConfig {
		return sm.launchThunkConfig(&stream{}, &build.Settings{}, true, func(string) {})
	}
	first, second := config(), config()
	if first.builds == nil || first.builds != second.builds {
		t.Errorf("build logs = %p and %p, want the same one", first.builds, second.builds)
	}
	if first.indexCache == nil || first.indexCache != second.indexCache {
		t.Errorf("index caches = %p and %p, want the same one", first.indexCache, second.indexCache)
	}
}
