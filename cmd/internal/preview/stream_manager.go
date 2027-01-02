package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/simruntime"
)

// stream represents a single preview stream's state.
type stream struct {
	streamClient
	file             string
	deviceType       string
	runtime          string
	deviceUDID       string // of the simulator to use, or "" for any one of deviceType and runtime
	previewIndex     int    // see selector
	runtimeSessionID string
	cancel           context.CancelFunc
	done             chan struct{} // closed when stream goroutine exits

	// Per-stream command channels (buffered size 1).
	switchFileCh   chan string
	nextPreviewCh  chan struct{}
	forceRebuildCh chan struct{}
	checkCh        chan int64
	inputs         *inputQueue
	fileChangeCh   chan watch.Change // from shared watcher

	// Runtime state (set during stream initialization in the launcher).
	simulators simruntime.Manager
	deviceSet  string
	dirs       previewDirs
	hid        inputHandler
	appRunner  AppRunner

	// Prevents duplicate StreamStopped events.
	stoppedOnce sync.Once
}

// sendStopped sends a StreamStopped event exactly once per stream.
// Safe to call multiple times (from launcher error and from RemoveStream).
func (s *stream) sendStopped(reason, message, diagnostic string) {
	s.stoppedOnce.Do(func() {
		if message != "" { // in full, because the client gets a shortened text
			fmt.Fprintf(os.Stderr, "\nThe preview has ended: %s\n", strings.TrimSpace(message+"\n"+diagnostic))
		}
		s.send(&pb.Event{Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{
			Reason:     reason,
			Message:    limitDiagnostic(message), // some contain the output of the compiler
			Diagnostic: limitDiagnostic(diagnostic),
		}}})
	})
}

// sendFailed reports why the stream ends by itself. Once ctx is canceled, whatever the stream does
// fails as well, but that is not why it ends. Whoever canceled it reports the end, if needed.
func (s *stream) sendFailed(ctx context.Context, reason, message, diagnostic string) {
	if ctx.Err() == nil {
		s.sendStopped(reason, message, diagnostic)
	}
}

// sendStartError is sendFailed for a *startError.
func (s *stream) sendStartError(ctx context.Context, err error) {
	var failed *startError
	errors.As(err, &failed)
	reason := failed.reason
	if errors.Is(err, platform.ErrDeviceUnavailable) {
		reason = "device_unavailable"
	}
	s.sendFailed(ctx, reason, err.Error(), "")
}

// StreamManager manages multiple preview streams.
// It routes commands to the appropriate stream and coordinates shared resources.
type StreamManager struct {
	mu         sync.Mutex
	streams    map[string]*stream // those that take commands
	running    sync.WaitGroup     // for all streams, also those that still give their simulators back
	runtimeFor runtimeFunc
	emit       func(*pb.Event)
	// opts are for every stream. Each one follows changes of the network rules by itself, so streams
	// share nothing that changes.
	opts Options
	runners

	// Preparer caches the build pipeline result (FetchSettings + Build +
	// ExtractCompilerPaths) so only the first stream pays the cost.
	preparer *build.Preparer

	// Shared Index Store cache across all streams.
	// When any stream rebuilds, it updates this cache so other streams
	// see fresh type/reference data without a stale in-memory snapshot.
	indexCache *sharedIndexCache

	// builds is shared like indexCache, because all streams use the same build directory. It also
	// records the builds of preparer.
	builds *buildLog

	watcher *watch.SharedWatcher // of the files of all streams
}

// stopAllTimeout is for streams that hang, so that Ctrl+C still ends axe. Streams run at the same time, and
// cleanupStreamResources has two steps of up to 30 seconds.
const stopAllTimeout = time.Minute

// runtimeFunc returns the runtime for the simulator udid, or for any simulator if that is empty, and the path
// of its device set.
type runtimeFunc func(ctx context.Context, udid string) (runtime simruntime.Manager, deviceSet string, err error)

// newStreamManager creates a StreamManager backed by simruntime.Manager.
func newStreamManager(runtimeFor runtimeFunc, emit func(*pb.Event), opts Options, tools runners,
	preparer *build.Preparer, builds *buildLog, watcher *watch.SharedWatcher) *StreamManager {
	return &StreamManager{
		streams:    make(map[string]*stream),
		runtimeFor: runtimeFor,
		emit:       emit,
		opts:       opts,
		runners:    tools,
		preparer:   preparer,
		indexCache: newSharedIndexCache(nil),
		builds:     builds,
		watcher:    watcher,
	}
}

// HandleCommand dispatches a Command to the appropriate stream.
func (sm *StreamManager) HandleCommand(ctx context.Context, cmd *pb.Command) {
	switch {
	case cmd.GetAddStream() != nil:
		sm.handleAddStream(ctx, cmd.GetStreamId(), cmd.GetAddStream())
	case cmd.GetRemoveStream() != nil:
		sm.handleRemoveStream(cmd.GetStreamId())
	case cmd.GetSwitchFile() != nil:
		sm.handleSwitchFile(cmd.GetStreamId(), cmd.GetSwitchFile())
	case cmd.GetNextPreview() != nil:
		sm.handleNextPreview(cmd.GetStreamId())
	case cmd.GetForceRebuild() != nil:
		sm.handleForceRebuild(cmd.GetStreamId())
	case cmd.GetInput() != nil:
		sm.handleInput(cmd.GetStreamId(), cmd.GetInput())
	case cmd.GetCheck() != nil:
		sm.handleCheck(cmd.GetStreamId(), cmd.GetCheck())
	default:
		slog.Warn("Command has no payload", "streamId", cmd.GetStreamId())
	}
}

func (sm *StreamManager) handleAddStream(ctx context.Context, streamID string, add *pb.AddStream) {
	sm.mu.Lock()
	if _, exists := sm.streams[streamID]; exists {
		sm.mu.Unlock()
		slog.Warn("Duplicate streamId in AddStream, ignoring", "streamId", streamID)
		return
	}

	streamCtx, cancel := context.WithCancel(ctx)
	s := &stream{
		streamClient:   streamClient{streamID, sm.emit},
		file:           add.GetFile(),
		deviceType:     add.GetDeviceType(),
		runtime:        add.GetRuntime(),
		deviceUDID:     add.GetDeviceUdid(),
		previewIndex:   int(add.GetPreviewIndex()),
		cancel:         cancel,
		done:           make(chan struct{}),
		switchFileCh:   make(chan string, 1),
		nextPreviewCh:  make(chan struct{}, 1),
		forceRebuildCh: make(chan struct{}, 1),
		checkCh:        make(chan int64, 1),
		inputs:         newInputQueue(),
		fileChangeCh:   make(chan watch.Change, fileChangeBuffer),
	}
	sm.streams[streamID] = s
	sm.mu.Unlock()

	sm.running.Go(func() { sm.runStream(streamCtx, s) })
}

func (sm *StreamManager) handleRemoveStream(streamID string) {
	sm.mu.Lock()
	s, exists := sm.streams[streamID]
	if !exists {
		sm.mu.Unlock()
		slog.Warn("RemoveStream for unknown streamId", "streamId", streamID)
		return
	}
	delete(sm.streams, streamID)
	sm.mu.Unlock()

	// Cancel the stream goroutine and wait for cleanup to finish.
	// Resource cleanup (device release, companion stop, etc.) is handled by
	// runStream's defer chain, not here.
	// A 30-second timeout prevents a hung stream from blocking the command loop.
	s.cancel()
	select {
	case <-s.done:
	case <-time.After(30 * time.Second):
		slog.Error("Stream cleanup timed out, proceeding without waiting", "streamId", streamID)
	}

	s.sendStopped("removed", "", "")
}

func (sm *StreamManager) handleSwitchFile(streamID string, sf *pb.SwitchFile) {
	sm.mu.Lock()
	s, ok := sm.streams[streamID]
	sm.mu.Unlock()
	if !ok {
		slog.Warn("SwitchFile for unknown streamId", "streamId", streamID)
		return
	}
	replace(s.switchFileCh, sf.GetFile())
}

// replace puts value into ch, where only the last one counts. Nothing else may send to ch, which has room
// for one.
func replace[T any](ch chan T, value T) {
	select {
	case <-ch:
	default:
	}
	ch <- value
}

func (sm *StreamManager) handleCheck(streamID string, check *pb.Check) {
	sm.mu.Lock()
	s, ok := sm.streams[streamID]
	sm.mu.Unlock()
	if !ok {
		slog.Debug("Check for unknown streamId", "streamId", streamID) // StreamStopped is the answer
		return
	}
	replace(s.checkCh, check.GetNumber())
}

func (sm *StreamManager) handleNextPreview(streamID string) {
	sm.mu.Lock()
	s, ok := sm.streams[streamID]
	sm.mu.Unlock()
	if !ok {
		slog.Warn("NextPreview for unknown streamId", "streamId", streamID)
		return
	}
	select {
	case s.nextPreviewCh <- struct{}{}:
	default:
		slog.Warn("NextPreview command dropped (stream busy)", "streamId", streamID)
	}
}

func (sm *StreamManager) handleForceRebuild(streamID string) {
	sm.mu.Lock()
	s, ok := sm.streams[streamID]
	sm.mu.Unlock()
	if !ok {
		slog.Warn("ForceRebuild for unknown streamId", "streamId", streamID)
		return
	}
	select {
	case s.forceRebuildCh <- struct{}{}:
	default:
		slog.Warn("ForceRebuild command dropped (stream busy)", "streamId", streamID)
	}
}

func (sm *StreamManager) handleInput(streamID string, input *pb.Input) {
	sm.mu.Lock()
	s, ok := sm.streams[streamID]
	sm.mu.Unlock()
	if !ok {
		slog.Warn("Input for unknown streamId", "streamId", streamID)
		return
	}
	s.inputs.put(input)
}

// runStream executes the stream lifecycle in a goroutine with panic recovery
// and coordinated cleanup.
func (sm *StreamManager) runStream(ctx context.Context, s *stream) {
	defer close(s.done)
	defer s.cancel() // Ensure launcher goroutines stop on normal return.
	defer sm.cleanupStreamResources(s)
	defer func() {
		// Self-remove from map. If handleRemoveStream already deleted us,
		// this is a no-op.
		sm.mu.Lock()
		delete(sm.streams, s.streamID)
		sm.mu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Stream panicked", "streamId", s.streamID, "panic", r)
			s.sendStopped("internal_error", fmt.Sprintf("%v", r), "")
		}
	}()

	sm.simruntimeStreamLauncher(ctx, s)
}

// cleanupStreamResources releases what the stream has acquired before it ended.
func (sm *StreamManager) cleanupStreamResources(s *stream) {
	sm.watcher.RemoveListener(s.streamID)
	if s.runtimeSessionID == "" {
		return
	}
	if p := sm.preparer.Cached(); p != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		terminateApp(ctx, p.Settings, s.appRunner)
		cancel()
	}
	if s.dirs.Socket != "" {
		removeSocket(s.dirs.Socket)
	}
	// An app that does not end must not use up the time for this.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.simulators.StopSession(ctx, s.runtimeSessionID); err != nil {
		slog.Warn("Failed to stop simruntime session", "streamId", s.streamID, "sessionId", s.runtimeSessionID, "err", err)
	}
}

// StopAll stops all active streams. It also waits for those that have ended by themselves, and may still
// have to end the app and the simulator helper. No stream may start anymore.
func (sm *StreamManager) StopAll() {
	sm.mu.Lock()
	for _, s := range sm.streams {
		s.cancel()
	}
	sm.streams = make(map[string]*stream)
	sm.mu.Unlock()

	finished := make(chan struct{})
	go func() {
		sm.running.Wait() // cleanup happens in runStream defer
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(stopAllTimeout):
		slog.Error("Stream cleanup timed out during StopAll")
	}
}
