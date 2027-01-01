package protocol

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// slowWriter writes each byte on its own, so that writes at the same time would mix.
type slowWriter struct{ strings.Builder }

func (w *slowWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		_ = w.WriteByte(b)
	}
	return len(p), nil
}

func TestEventWriter_WritesOneLinePerEvent(t *testing.T) {
	t.Parallel()

	var out slowWriter
	ew := NewEventWriter(&out)
	var want []string
	var wg sync.WaitGroup
	for i := range 50 {
		id := fmt.Sprintf("s%02d", i)
		want = append(want, id)
		wg.Go(func() {
			if err := ew.Send(&pb.Event{StreamId: id, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: "line\nbreak"}}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	var got []string
	for line := range strings.Lines(out.String()) {
		event, err := UnmarshalEvent([]byte(line))
		if err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		got = append(got, event.GetStreamId())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("events of streams %q, want %q", got, want)
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

func TestEventWriter_ReportsThatTheClientIsGone(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken pipe")
	if err := NewEventWriter(brokenWriter{broken}).Send(&pb.Event{StreamId: "a"}); !errors.Is(err, broken) {
		t.Errorf("Send() = %v, want %v", err, broken)
	}
}
