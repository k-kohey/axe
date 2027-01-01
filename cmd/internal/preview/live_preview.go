package preview

import (
	"log/slog"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

// livePreview is a preview in a running app that follows its source, in watch and serve. Only the
// goroutine of its event loop may use it.
type livePreview struct {
	pc     ProjectConfig
	strict bool            // see Options
	bs     *build.Settings // of the last build
	dirs   previewDirs
	runners
	app          AppRunner
	injection    injection      // for the next launch of the app
	networkRules *nethook.Rules // the rules at launch, whose file the loop follows
	ws           *watchState

	device string // UDID of the simulator, for other axe commands
	streamClient
}

// streamClient tells the client of serve about a stream. The zero value, in watch, tells nobody.
type streamClient struct {
	streamID string
	ew       *protocol.EventWriter
}

func (c streamClient) sendStatus(phase string) {
	if c.ew == nil {
		return
	}
	if err := c.ew.Send(&pb.Event{
		StreamId: c.streamID,
		Payload:  &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase}},
	}); err != nil {
		slog.Warn("Failed to send StreamStatus", "streamId", c.streamID, "phase", phase, "err", err)
	}
}

// resultPhase returns the phase after a launch, reload or rebuild. buildFailed means that the
// current code does not compile, so that the preview shows an older version.
func resultPhase(buildFailed bool) string {
	if buildFailed {
		return "build_failed"
	}
	return "running"
}

func (p *livePreview) sendResult(buildFailed bool) {
	p.ws.reportedFailure = buildFailed
	p.sendStatus(resultPhase(buildFailed))
}
