package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/remote"
)

// serveRemote lets other axe commands find the preview. It returns nil if that
// fails, because the preview works without them.
func serveRemote(dirs previewDirs, device, sourceFile string) *remote.Server {
	if dirs.Remote == "" {
		return nil
	}
	server, err := remote.Listen(dirs.Remote, remote.Preview{Device: device, File: sourceFile, Storage: dirs.Storage})
	if err != nil {
		slog.Warn("axe preview defaults and axe preview keychain will not find this preview", "err", err)
		return nil
	}
	return server
}

// closeRemote makes the preview and its app unreachable for other commands.
func closeRemote(server *remote.Server, dirs previewDirs) {
	server.Close()
	if err := os.Remove(dirs.Storage); err != nil && !os.IsNotExist(err) {
		slog.Debug("Failed to remove socket", "path", dirs.Storage, "err", err)
	}
}

// relaunchOnRequest restarts the app for another axe command, for example because a view
// does not notice that a keychain item has changed. The error is for that command.
func relaunchOnRequest(ctx context.Context, bs *build.Settings, dirs previewDirs, wctx watchContext, ws *watchState) error {
	fmt.Fprintln(os.Stderr, "\nAnother command asked for a restart, relaunching...")
	if err := relaunchCurrent(ctx, bs, dirs, wctx, ws); err != nil {
		slog.Warn("Failed to relaunch", "err", err)
		return err
	}
	if ws.previewFailed {
		return errors.New("the app was restarted but cannot show the preview; the output of the preview tells why")
	}
	return nil
}
