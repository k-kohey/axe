package preview

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

func moveInput(x float64) *pb.Input {
	return &pb.Input{Event: &pb.Input_TouchMove{TouchMove: &pb.TouchEvent{X: x}}}
}

var (
	downInput = &pb.Input{Event: &pb.Input_TouchDown{TouchDown: &pb.TouchEvent{}}}
	upInput   = &pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{}}}
	textInput = &pb.Input{Event: &pb.Input_Text{Text: &pb.TextEvent{Value: "a"}}}
)

func TestInputQueue_KeepsRoomForTouchUp(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		input  *pb.Input
		isLost bool
	}{
		"moves": {moveInput(0.5), false}, // the next one replaces it
		"text":  {textInput, true},
		"taps":  {downInput, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			queue := newInputQueue()
			queue.put(downInput)
			for range 10 * inputQueueSize {
				queue.put(tt.input)
			}
			queue.put(upInput)

			var last *pb.Input
			for len(queue.events) > 0 {
				last = <-queue.events
			}
			if last.GetTouchUp() == nil {
				t.Errorf("last queued event = %v, want the touch up", last)
			}
			if got := len(queue.lost) > 0; got != tt.isLost {
				t.Errorf("lost = %t, want %t", got, tt.isLost)
			}
		})
	}
}

// What was typed before the loss still arrives, which must not hide that the rest is missing.
func TestForwardInput_ReportsLostInput(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		queue := newInputQueue()
		for range inputQueueSize + 1 {
			queue.put(textInput)
		}
		var reported []error
		go forwardInput(t.Context(), queue, &scriptedInputHandler{make([]error, inputQueueSize)}, func(err error) { reported = append(reported, err) })
		synctest.Wait()
		if want := []error{errInputLost}; !slices.Equal(reported, want) {
			t.Errorf("reported %v, want %v", reported, want)
		}
		queue.put(textInput)
		synctest.Wait()
		if want := []error{errInputLost, nil}; !slices.Equal(reported, want) {
			t.Errorf("after more text, reported %v, want %v", reported, want)
		}

		// put can find the queue full just before the last events are sent.
		queue.lost <- struct{}{}
		synctest.Wait()
		if want := []error{errInputLost, nil, errInputLost}; !slices.Equal(reported, want) {
			t.Errorf("without more text, reported %v, want %v", reported, want)
		}
	})
}

// Where the finger has gone decides whether a drag scrolls.
func TestInputQueue_KeepsTheLastMoveOfADrag(t *testing.T) {
	t.Parallel()
	queue := newInputQueue() // whose simulator does not answer yet
	const moves = inputQueueSize
	for i := range moves {
		queue.put(moveInput(float64(i)))
	}
	queue.put(upInput)
	queue.put(upInput) // of another touch, which has not moved
	var got []*pb.Input
	for len(queue.events) > 0 {
		got = append(got, <-queue.events)
	}
	if n := len(got); n >= moves || got[n-3].GetTouchMove().GetX() != moves-1 || got[n-2] != upInput || got[n-1] != upInput {
		t.Errorf("the queue has %d events that end with %v", n, got[max(0, n-3):])
	}
}

// recordingInputHandler reports each input it is given.
type recordingInputHandler struct {
	inputs chan *pb.Input
}

func (h *recordingInputHandler) HandleInput(_ context.Context, input *pb.Input) error {
	h.inputs <- input
	return nil
}

func TestForwardInput_KeepsOrderAndStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	queue := newInputQueue()
	hid := &recordingInputHandler{inputs: make(chan *pb.Input, 3)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		forwardInput(ctx, queue, hid, func(err error) { t.Errorf("reported %v", err) })
	}()

	for _, x := range []float64{1, 2, 3} {
		queue.put(moveInput(x))
	}
	for _, want := range []float64{1, 2, 3} {
		select {
		case got := <-hid.inputs:
			if got.GetTouchMove().GetX() != want {
				t.Errorf("x = %v, want %v", got.GetTouchMove().GetX(), want)
			}
		case <-time.After(time.Minute):
			t.Fatal("input was not forwarded")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Minute):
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
	rebuild := &blockingBuild{started: make(chan struct{})}
	p := newTestPreview(s)
	p.dirs = dirs
	p.pc = pc
	p.build = rebuild

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runStreamLoop(ctx, s, p, nil)
	}()
	defer func() { cancel(); <-done }()

	s.forceRebuildCh <- struct{}{}
	<-rebuild.started
	s.inputs.put(moveInput(1))
	select {
	case <-hid.inputs:
	case <-time.After(time.Minute):
		t.Error("input waits for the rebuild")
	}
}

// scriptedInputHandler fails for the events that the test names.
type scriptedInputHandler struct{ errs []error }

func (h *scriptedInputHandler) HandleInput(context.Context, *pb.Input) error {
	err := h.errs[0]
	h.errs = h.errs[1:]
	return err
}

// The client shows an error until input works again.
func TestForwardInput_ReportsWhetherInputArrives(t *testing.T) {
	t.Parallel()
	down, move, up, text := downInput, moveInput(0.5), upInput, textInput
	refused, other := errors.New("refused"), errors.New("refused as well")
	for name, tt := range map[string]struct {
		inputs []*pb.Input
		errs   []error
		want   []error
	}{
		"all arrives":                    {[]*pb.Input{down, up, text}, []error{nil, nil, nil}, nil},
		"once per touch":                 {[]*pb.Input{down, move, up, down, up}, []error{nil, refused, other, nil, other}, []error{refused, other}},
		"every text":                     {[]*pb.Input{text, text}, []error{refused, refused}, []error{refused, refused}},
		"a touch arrives again":          {[]*pb.Input{down, up, down, up, down, up}, []error{nil, refused, nil, nil, nil, nil}, []error{refused, nil}},
		"text arrives":                   {[]*pb.Input{down, up, text}, []error{nil, refused, nil}, []error{refused, nil}},
		"without a finger on the screen": {[]*pb.Input{down, move, up}, []error{refused, nil, nil}, []error{refused}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				queue := newInputQueue()
				for _, input := range tt.inputs {
					queue.put(input)
				}
				var reported []error
				go forwardInput(t.Context(), queue, &scriptedInputHandler{tt.errs}, func(err error) { reported = append(reported, err) })
				synctest.Wait()
				if !slices.Equal(reported, tt.want) {
					t.Errorf("reported %v, want %v", reported, tt.want)
				}
			})
		})
	}
}
