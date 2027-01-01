package protocol

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

func TestReadCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, input string
		want        []string // stream IDs of the commands
		wantErrors  int      // events that tell the client about a bad line
	}{
		{"commands", `{"streamId":"a","nextPreview":{}}` + "\n" + `{"streamId":"b","removeStream":{}}` + "\n", []string{"a", "b"}, 0},
		{"last line without newline", `{"streamId":"a","nextPreview":{}}`, []string{"a"}, 0},
		{"Windows line endings", `{"streamId":"a","nextPreview":{}}` + "\r\n", []string{"a"}, 0},
		{"blank lines", "\n  \n" + `{"streamId":"a","nextPreview":{}}` + "\n\n", []string{"a"}, 0},
		{"invalid lines", "hello\n" + `{"streamId":"a","nextPreview":{}}` + "\n{bad}\n", []string{"a"}, 2},
		{
			"long line",
			`{"streamId":"a","input":{"text":{"value":"` + strings.Repeat("x", 100_000) + `"}}}` + "\n" + `{"streamId":"b","nextPreview":{}}` + "\n",
			[]string{"a", "b"}, 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got []string
			var events bytes.Buffer
			ReadCommands(t.Context(), strings.NewReader(tt.input), NewEventWriter(&events), func(cmd *pb.Command) {
				got = append(got, cmd.GetStreamId())
			})
			if !slices.Equal(got, tt.want) {
				t.Errorf("commands of streams %q, want %q", got, tt.want)
			}
			lines := slices.Collect(strings.Lines(events.String()))
			if len(lines) != tt.wantErrors {
				t.Fatalf("events = %q, want %d", lines, tt.wantErrors)
			}
			for _, line := range lines {
				event, err := UnmarshalEvent([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				if event.GetProtocolError().GetMessage() == "" {
					t.Errorf("event = %s, want a protocol error with a message", line)
				}
			}
		})
	}
}

func TestReadCommands_WithoutEventWriter(t *testing.T) {
	t.Parallel()
	ReadCommands(t.Context(), strings.NewReader("hello\n"), nil, func(cmd *pb.Command) {
		t.Errorf("unexpected command %v", cmd)
	})
}

func TestReadCommands_EndsWhenCanceled(t *testing.T) {
	t.Parallel()

	// More input keeps coming, so only the context can end it.
	r, w := io.Pipe()
	defer func() { _ = r.Close() }()
	go func() {
		for {
			if _, err := w.Write([]byte(`{"streamId":"a","nextPreview":{}}` + "\n")); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	commands := 0
	ReadCommands(ctx, r, nil, func(*pb.Command) {
		commands++
		cancel()
	})
	if commands != 1 {
		t.Errorf("handled %d commands, want none after the cancellation", commands-1)
	}
}
