// Package web shows previews on a local web page, as the VS Code extension does in the editor.
package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/procgroup"
)

// Options are the parameters of Run.
type Options struct {
	preview.Options
	SourceFile string
	Port       int // 0 for any free port
}

// Run shows the preview of a file on a web page until the user stops it.
func Run(opts Options) error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()

	// Only this Mac can connect, because the server has no authentication.
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
	if err != nil {
		return fmt.Errorf("opening the port of the page: %w", err)
	}
	deviceType, runtime, err := platform.FindDefaultDeviceSpec(ctx, &platform.RealSimctlRunner{})
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("choosing a simulator: %w", err)
	}

	s := newServer(func(ctx context.Context) []file { return previewFiles(ctx, opts.PC) })
	if err := s.handle(&pb.Command{StreamId: rand.Text(), Payload: &pb.Command_AddStream{AddStream: &pb.AddStream{
		File: opts.SourceFile, DeviceType: deviceType, Runtime: runtime,
	}}}); err != nil {
		_ = listener.Close()
		return err
	}
	fmt.Fprintf(os.Stderr, "Preview at http://%s/ (Ctrl+C to stop)\n", listener.Addr())
	return serve(ctx, listener, s, func(ctx context.Context, in io.Reader, out io.Writer) error {
		return preview.Serve(ctx, opts.Options, in, out)
	})
}

// serve runs the web server and run, which stands for preview.Serve, until one of them fails or ctx is
// done.
func serve(ctx context.Context, listener net.Listener, s *server, run func(ctx context.Context, in io.Reader, out io.Writer) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	in, commands := io.Pipe()
	defer func() { _ = in.Close() }()
	go s.forwardCommands(ctx, commands)

	httpServer := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // ends the streams of events
	}
	defer func() { _ = httpServer.Close() }()
	webErr := errors.New("web server")
	go func() {
		if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			cancel(fmt.Errorf("%w: %w", webErr, err))
		}
	}()

	err := run(ctx, in, s)
	if cause := context.Cause(ctx); errors.Is(cause, webErr) {
		return cause
	}
	return err
}

// previewFiles returns the files that the page offers, by their path in the project.
func previewFiles(ctx context.Context, pc preview.ProjectConfig) []file {
	files := []file{} // [] instead of null for the page
	for _, path := range preview.FilesWithPreviews(ctx, pc) {
		name, err := filepath.Rel(pc.ProjectRoot(), path)
		if err != nil {
			name = path
		}
		files = append(files, file{Path: path, Name: name})
	}
	return files
}
