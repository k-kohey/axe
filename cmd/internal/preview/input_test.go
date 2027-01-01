package preview

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

func moveInput(x float64) *pb.Input {
	return &pb.Input{Event: &pb.Input_TouchMove{TouchMove: &pb.TouchEvent{X: x}}}
}

func TestQueueInput_KeepsRoomForTouchUp(t *testing.T) {
	t.Parallel()
	queue := make(chan *pb.Input, inputQueueSize)
	queueInput(queue, &pb.Input{Event: &pb.Input_TouchDown{TouchDown: &pb.TouchEvent{}}})
	for range 10 * inputQueueSize {
		queueInput(queue, moveInput(0.5))
	}
	queueInput(queue, &pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{}}})

	var last *pb.Input
	for len(queue) > 0 {
		last = <-queue
	}
	if last.GetTouchUp() == nil {
		t.Errorf("last queued event = %v, want the touch up", last)
	}
}

// recordingInputHandler reports each input it is given.
type recordingInputHandler struct {
	inputHandler
	inputs chan *pb.Input
}

func (h *recordingInputHandler) HandleInput(_ context.Context, input *pb.Input) { h.inputs <- input }

func TestForwardInput_KeepsOrderAndStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	queue := make(chan *pb.Input, 3)
	hid := &recordingInputHandler{inputs: make(chan *pb.Input, 3)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		forwardInput(ctx, queue, hid)
	}()

	for _, x := range []float64{1, 2, 3} {
		queue <- moveInput(x)
	}
	for _, want := range []float64{1, 2, 3} {
		select {
		case got := <-hid.inputs:
			if got.GetTouchMove().GetX() != want {
				t.Errorf("x = %v, want %v", got.GetTouchMove().GetX(), want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("input was not forwarded")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("forwardInput did not stop")
	}
}

// blockingBuild is a build that runs until its context is done.
type blockingBuild struct {
	fakeBuildRunner
	started chan struct{}
}

func (b *blockingBuild) Build(ctx context.Context, _ []string) ([]byte, error) {
	close(b.started)
	<-ctx.Done()
	return nil, errors.New("canceled")
}

func TestStreamLoop_ForwardsInputDuringRebuild(t *testing.T) {
	t.Parallel()
	pc, _, _ := setupSimRuntimeStreamTestProject(t, t.TempDir())
	dirs, err := newPreviewDirs(pc.PrimaryPath(), "SIMRUNTIME-UDID")
	if err != nil {
		t.Fatal(err)
	}
	hid := &recordingInputHandler{inputs: make(chan *pb.Input, 1)}
	s := newTestStream("a")
	s.forceRebuildCh = make(chan struct{}, 1)
	s.hid = hid
	s.dirs = dirs
	rebuild := &blockingBuild{started: make(chan struct{})}
	sm := newTestStreamManagerWithRunners(protocol.NewEventWriter(&syncBuffer{}))
	sm.pc = pc
	sm.build = rebuild

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runStreamLoop(ctx, s, sm, &build.Settings{}, nil)
	}()
	defer func() { cancel(); <-done }()

	s.forceRebuildCh <- struct{}{}
	<-rebuild.started
	queueInput(s.inputCh, moveInput(1))
	select {
	case <-hid.inputs:
	case <-time.After(5 * time.Second):
		t.Error("input waits for the rebuild")
	}
}
