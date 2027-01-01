package preview

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/protocol"
)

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
		runCommandLoop(ctx, in, ew, newTestStreamManagerWithRunners(ew))
	}()
	<-in.asked
	cancel()
	select {
	case <-ended:
	case <-time.After(time.Minute):
		t.Fatal("still waiting for a command")
	}
}
