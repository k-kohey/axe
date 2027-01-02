package preview

import (
	"context"
	"testing"
	"testing/synctest"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// A signal ends serve while it waits for a command.
func TestRunCommandLoop_EndsWhileItWaitsForACommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		ended := false
		go func() {
			runCommandLoop(ctx, make(chan *pb.Command), newTestStreamManager())
			ended = true
		}()
		synctest.Wait()
		if ended {
			t.Error("the loop ended before the signal")
		}
		cancel()
		synctest.Wait()
		if !ended {
			t.Error("still waiting for a command")
		}
	})
}
