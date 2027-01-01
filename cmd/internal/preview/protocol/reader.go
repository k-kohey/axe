package protocol

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// ReadCommands reads Command JSON Lines from r and calls handle for each.
// Empty lines are skipped; invalid JSON lines are logged and notified via ew.
// Returns when the reader is exhausted (EOF) or context is cancelled.
func ReadCommands(ctx context.Context, r io.Reader, ew *EventWriter, handle func(*pb.Command)) {
	// Not a bufio.Scanner: it ends at a line that exceeds its limit, which would end all previews.
	reader := bufio.NewReader(r)
	for {
		line, readErr := reader.ReadString('\n')
		if ctx.Err() != nil {
			return
		}
		if line = strings.TrimSpace(line); line != "" {
			handleLine(line, ew, handle)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				slog.Warn("Failed to read commands", "err", readErr)
			}
			return
		}
	}
}

func handleLine(line string, ew *EventWriter, handle func(*pb.Command)) {
	cmd, err := UnmarshalCommand([]byte(line))
	if err != nil {
		slog.Warn("Invalid command JSON, skipping", "err", err, "line", line)
		if ew != nil {
			_ = ew.Send(&pb.Event{
				Payload: &pb.Event_ProtocolError{
					ProtocolError: &pb.ProtocolError{Message: fmt.Sprintf("invalid command: %v", err)},
				},
			})
		}
		return
	}
	handle(cmd)
}
