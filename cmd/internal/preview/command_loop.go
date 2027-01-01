package preview

import (
	"bufio"
	"context"
	"io"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

// runCommandLoop reads Command JSON Lines from r and dispatches them to sm.
// It returns when the reader is exhausted (EOF) or the context is cancelled.
func runCommandLoop(ctx context.Context, r io.Reader, ew *protocol.EventWriter, sm *StreamManager) {
	commands := make(chan *pb.Command)
	go func() {
		defer close(commands)
		// A read from stdin cannot be interrupted. This goroutine can outlive the loop.
		protocol.ReadCommands(ctx, r, ew, func(cmd *pb.Command) {
			select {
			case commands <- cmd:
			case <-ctx.Done():
			}
		})
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case cmd, ok := <-commands:
			if !ok {
				return
			}
			sm.HandleCommand(ctx, cmd)
		}
	}
}

// cyclePreviews asks for the next preview at every line of in.
func cyclePreviews(in io.Reader, nextPreviewCh chan<- struct{}) {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		select {
		case nextPreviewCh <- struct{}{}:
		default: // the last request is still waiting
		}
	}
}
