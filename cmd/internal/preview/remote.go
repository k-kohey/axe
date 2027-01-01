package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/k-kohey/axe/internal/preview/remote"
)

// serveRemote lets other axe commands find the preview. It returns nil if that
// fails, because the preview works without them.
func (p *livePreview) serveRemote() *remote.Server {
	if p.dirs.Remote == "" {
		return nil
	}
	server, err := remote.Listen(p.dirs.Remote, remote.Preview{Device: p.device, File: p.ws.target.sourceFile, Storage: p.dirs.Storage})
	if err != nil {
		slog.Warn("axe preview defaults and axe preview keychain will not find this preview", "err", err)
		return nil
	}
	return server
}

// closeRemote makes the preview and its app unreachable for other commands.
func (p *livePreview) closeRemote(server *remote.Server) {
	server.Close()
	removeSocket(p.dirs.Storage)
}

// relaunchOnRequest restarts the app for another axe command, for example because a view
// does not notice that a keychain item has changed. The error is for that command.
func (p *livePreview) relaunchOnRequest(ctx context.Context) error {
	fmt.Fprintln(os.Stderr, "\nAnother command asked for a restart, relaunching...")
	if err := p.relaunchCurrent(ctx); err != nil {
		slog.Warn("Failed to relaunch", "err", err)
		return err
	}
	if p.ws.previewFailed {
		return errors.New("the app was restarted but cannot show the preview; the output of the preview tells why")
	}
	return nil
}
