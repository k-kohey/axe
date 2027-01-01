package preview

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

func TestRunCommandLoop_DispatchesToStreamManager(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	sm := newTestStreamManager(newFakeSimRuntimeManager(), ew)

	input := `{"streamId":"stream-a","addStream":{"file":"HogeView.swift","deviceType":"iPhone16,1","runtime":"iOS-18-0"}}
`
	ctx := t.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runCommandLoop(ctx, strings.NewReader(input), ew, sm)
	}()

	// Wait for the command to be processed (stream should emit events).
	waitForEvents(t, &buf, 1, time.Minute)

	sm.StopAll()

	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("runCommandLoop did not return after reader was exhausted")
	}

	// Verify the stream was actually created.
	events := filterEvents(collectEvents(t, &buf), "stream-a")
	if len(events) == 0 {
		t.Error("expected events for stream-a from dispatched AddStream")
	}
}

func TestRunCommandLoop_MultipleCommands(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	sm := newTestStreamManagerWithRunners(ew)

	receivedFile := make(chan string, 1)
	sm.StreamLauncher = func(ctx context.Context, sm *StreamManager, s *stream) {
		udid, _ := startTestRuntimeSession(ctx, sm, s)
		s.deviceUDID = udid

		_ = sm.ew.Send(&pb.Event{
			StreamId: s.id,
			Payload:  &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: "running"}},
		})

		select {
		case file := <-s.switchFileCh:
			receivedFile <- file
		case <-ctx.Done():
		}
	}

	input := `{"streamId":"stream-a","addStream":{"file":"HogeView.swift","deviceType":"iPhone16,1","runtime":"iOS-18-0"}}
{"streamId":"stream-a","switchFile":{"file":"FugaView.swift"}}
`
	ctx := t.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runCommandLoop(ctx, strings.NewReader(input), ew, sm)
	}()

	// Wait for stream status event.
	waitForEvents(t, &buf, 1, time.Minute)

	// The SwitchFile command should be delivered to the stream.
	select {
	case file := <-receivedFile:
		if file != "FugaView.swift" {
			t.Errorf("expected FugaView.swift, got %s", file)
		}
	case <-time.After(time.Minute):
		t.Fatal("SwitchFile not received by stream")
	}

	sm.StopAll()

	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("runCommandLoop did not return")
	}
}

func TestRunCommandLoop_SkipsInvalidJSON(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	ew := protocol.NewEventWriter(&buf)

	sm := newTestStreamManager(newFakeSimRuntimeManager(), ew)

	input := `not valid json
{"streamId":"stream-a","addStream":{"file":"HogeView.swift","deviceType":"iPhone16,1","runtime":"iOS-18-0"}}
`
	ctx := t.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runCommandLoop(ctx, strings.NewReader(input), ew, sm)
	}()

	// The valid command should still be dispatched.
	waitForParsedEvent(t, &buf, time.Minute, func(e parsedEvent) bool { return e.StreamID == "stream-a" })

	sm.StopAll()

	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("runCommandLoop did not return")
	}
}

func TestRunCommandLoop_SendsProtocolErrorForInvalidJSON(t *testing.T) {
	t.Parallel()
	var eventBuf syncBuffer
	ew := protocol.NewEventWriter(&eventBuf)

	sm := newTestStreamManagerWithRunners(ew)
	sm.StreamLauncher = func(ctx context.Context, _ *StreamManager, _ *stream) {
		<-ctx.Done()
	}

	input := `{bad json}
{"streamId":"stream-a","addStream":{"file":"HogeView.swift","deviceType":"iPhone16,1","runtime":"iOS-18-0"}}
`
	ctx := t.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runCommandLoop(ctx, strings.NewReader(input), ew, sm)
	}()

	waitForEvents(t, &eventBuf, 1, time.Minute)

	sm.StopAll()

	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("runCommandLoop did not return")
	}

	output := eventBuf.Bytes()
	if !bytes.Contains(output, []byte("protocolError")) {
		t.Errorf("expected ProtocolError event in output, got: %s", output)
	}
}

// silentReader is a terminal in which nobody types.
type silentReader struct{ asked, closed chan struct{} }

func (r silentReader) Read([]byte) (int, error) {
	close(r.asked)
	<-r.closed
	return 0, io.EOF
}

// The extension, or a user in a terminal, ends serve with a signal while it waits for a command.
func TestRunCommandLoop_EndsWhileItWaitsForACommand(t *testing.T) {
	t.Parallel()
	ew := protocol.NewEventWriter(&syncBuffer{})
	in := silentReader{asked: make(chan struct{}), closed: make(chan struct{})}
	defer close(in.closed)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runCommandLoop(ctx, in, ew, newTestStreamManager(newFakeSimRuntimeManager(), ew))
	}()
	<-in.asked
	cancel()
	select {
	case <-ended:
	case <-time.After(time.Minute):
		t.Fatal("still waiting for a command")
	}
}
