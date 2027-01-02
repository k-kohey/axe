// Package web shows previews over HTTP: on a page, to the VS Code extension and to AI agents.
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
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/procgroup"
)

// protocolVersion is for programs that start axe. Version 1 were commands and events as JSON Lines on stdin and
// stdout.
const protocolVersion = 2

// whenUnused is for how long axe stays when nobody ends it. Agents start it in the background, and a page that nobody looks
// at anymore can stay open for days. The browser does not tell a page whether the panel that contains it is hidden.
var whenUnused = limits{unused: 10 * time.Minute, idle: time.Hour}

// Options are the parameters of Run.
type Options struct {
	preview.Options
	SourceFile string // to show at once, if not empty
	// PreferredDevice is the UDID of the simulator for previews whose client names no device. If empty,
	// platform.ChooseDevice chooses.
	PreferredDevice string
	RequireDevice   bool // fail at once if PreferredDevice cannot be used
	Port            int  // 0 for any free port
}

// Run shows previews until the user stops it, or nobody uses them anymore.
func Run(opts Options) error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()
	// A program that has started axe may be gone, and with it the other end of stderr. By default, the next line there
	// would end axe before it has given the simulators back. Unlike with Ignore, other programs that axe starts
	// do not inherit this.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	// Only this Mac can connect.
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
	if err != nil {
		return fmt.Errorf("opening the port: %w", err)
	}
	simctl := &platform.RealSimctlRunner{}
	s := newServer(sources{
		files: func(ctx context.Context) []file { return previewFiles(ctx, opts.PC) },
		devices: func(context.Context) ([]platform.AvailableDeviceType, error) {
			all, err := platform.ListAvailable(simctl)
			return iOSDevices(all), err
		},
		choose:  func() (platform.DeviceChoice, error) { return platform.ChooseDevice(ctx, simctl, opts.PreferredDevice) },
		savedAt: func(ctx context.Context) time.Time { return preview.SavedAt(ctx, opts.PC) },
		builtAt: func() time.Time { return preview.BuiltElsewhereAt(opts.PC) },
	})
	if opts.RequireDevice {
		if _, err := s.sources.choose(); err != nil {
			_ = listener.Close()
			return fmt.Errorf("choosing a simulator: %w", err)
		}
	}
	if opts.SourceFile != "" {
		s.create(&pb.PreviewRequest{File: opts.SourceFile})
	}

	prefix := ""
	if opts.Port == 0 {
		// Other users of this Mac can connect, too, and a preview runs the code of any file as this user. So the address
		// contains a password, except with a port that the user has chosen to know the address beforehand.
		prefix = "/" + strings.ToLower(rand.Text())
	}
	url := fmt.Sprintf("http://%s%s/", listener.Addr(), prefix)
	isWatched := term.IsTerminal(int(os.Stderr.Fd())) // the user sees what axe prints there
	greet(os.Stdout, os.Stderr, url, term.IsTerminal(int(os.Stdout.Fd())), isWatched)

	allowed := whenUnused
	if isWatched {
		allowed = limits{}
	}
	return serve(ctx, listener, s, prefix, allowed, func(ctx context.Context, commands <-chan *pb.Command) error {
		return preview.Serve(ctx, opts.Options, commands, s.handle)
	})
}

// greet tells the address to the program that has started axe, on stdout, and to a person in a terminal. What does not
// go to a terminal may be kept as a log, where the password in the address does not belong.
func greet(stdout, stderr io.Writer, url string, outIsTerminal, errIsTerminal bool) {
	text := fmt.Sprintf("Previews at %s (Ctrl+C to stop)\n", url)
	if errIsTerminal {
		_, _ = fmt.Fprint(stderr, text)
	}
	if !outIsTerminal {
		_, _ = fmt.Fprintf(stdout, `{"hello":%s}`+"\n", toJSON(&pb.Hello{ProtocolVersion: protocolVersion, Url: url}))
	} else if !errIsTerminal {
		_, _ = fmt.Fprint(stdout, text)
	}
}

// Reasons for serve to end without an error.
var (
	errOwnerGone = errors.New("the program that has started axe is gone")
	errUnused    = errors.New("nobody uses the previews anymore") // see serveEvents
)

// lastAnswers is how much time the web server has for them when axe ends.
const lastAnswers = time.Second

// serve runs the web server and run, which stands for preview.Serve, until one of them fails, ctx is done or
// nobody has used the previews for as long as limits tells.
func serve(ctx context.Context, listener net.Listener, s *server, prefix string, limits limits, run func(context.Context, <-chan *pb.Command) error) error {
	ctx, cancel := context.WithCancelCause(ctx)

	commands := make(chan *pb.Command)
	go s.forwardCommands(ctx, commands)
	if limits.unused > 0 {
		go func() {
			if reason := s.waitUntilUnused(ctx, limits); reason != "" {
				fmt.Fprintf(os.Stderr, "%s, so axe ends.\n", reason)
				cancel(errUnused)
			}
		}()
	}

	httpServer := &http.Server{
		Handler:           s.handler(prefix, func() { cancel(errOwnerGone) }),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // ends the streams of events
	}
	isClosed := make(chan struct{})
	go func() {
		defer close(isClosed)
		<-ctx.Done()
		// At once, not after run: a page would connect again while the simulators shut down, and seem to work.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastAnswers)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
		_ = httpServer.Close()
	}()
	defer func() {
		cancel(nil)
		<-isClosed
	}()
	webErr := errors.New("web server")
	go func() {
		if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			cancel(fmt.Errorf("%w: %w", webErr, err))
		}
	}()

	err := run(ctx, commands)
	if cause := context.Cause(ctx); errors.Is(cause, webErr) {
		return cause
	}
	return err
}

// previewFiles returns the files that the page offers, by their path in the project.
func previewFiles(ctx context.Context, pc preview.ProjectConfig) []file {
	files := []file{} // [] instead of null for clients
	for _, path := range preview.FilesWithPreviews(ctx, pc) {
		name, err := filepath.Rel(pc.ProjectRoot(), path)
		if err != nil {
			name = path
		}
		files = append(files, file{Path: path, Name: name})
	}
	return files
}

// iOSDevices leaves out the devices and runtimes that cannot show a preview, such as a watch.
func iOSDevices(all []platform.AvailableDeviceType) []platform.AvailableDeviceType {
	devices := []platform.AvailableDeviceType{}
	for _, device := range all {
		device.Runtimes = slices.DeleteFunc(slices.Clone(device.Runtimes), func(r platform.AvailableRuntime) bool {
			return !strings.Contains(r.Identifier, ".SimRuntime.iOS-")
		})
		if len(device.Runtimes) > 0 {
			devices = append(devices, device)
		}
	}
	return devices
}
