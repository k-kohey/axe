package preview

import (
	"bufio"
	"context"
	"io"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// runCommandLoop passes commands on to sm until ctx is done.
func runCommandLoop(ctx context.Context, commands <-chan *pb.Command, sm *StreamManager) {
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-commands:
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
