// Package remote lets other axe commands find the previews that watch and serve
// show, and have them restart the app.
//
// Every preview listens on a socket in one directory. A connection carries one
// request and one response, each a line of JSON.
package remote

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// socketSuffix tells the sockets of previews from other files in the directory.
const socketSuffix = ".sock"

// patience ends the wait for the other side where only a broken one takes any time.
const patience = 2 * time.Second

// Preview describes a running preview.
type Preview struct {
	Device  string `json:"device"`  // UDID of the simulator
	File    string `json:"file"`    // source file that is shown
	Storage string `json:"storage"` // socket of the app, for storehook.App

	socket string // of the preview itself
}

type request struct {
	Command string `json:"command"`
}

const (
	describe = "describe"
	relaunch = "relaunch"
)

type response struct {
	Preview *Preview `json:"preview,omitempty"` // answers describe
	Error   string   `json:"error,omitempty"`
}

// SocketPath returns the path for the socket of the preview with the given name in dir.
func SocketPath(dir, name string) string { return filepath.Join(dir, name+socketSuffix) }

// Server makes a preview known to other axe commands. All methods also work on
// a nil *Server, which stands for a preview that they cannot reach.
type Server struct {
	listener   net.Listener
	relaunches chan Relaunch
	closed     chan struct{}

	mu      sync.Mutex
	preview Preview
}

// Relaunch is a request to restart the app.
type Relaunch struct {
	result chan<- error
}

// Finish answers the request. It has to be called once.
func (r Relaunch) Finish(err error) { r.result <- err }

// Listen makes p known at socket, a path of SocketPath in an existing directory.
func Listen(socket string, p Preview) (*Server, error) {
	// A preview that was killed leaves its socket behind.
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("removing the old socket: %w", err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	s := &Server{listener: listener, relaunches: make(chan Relaunch), closed: make(chan struct{}), preview: p}
	go s.accept()
	return s, nil
}

// Relaunches returns the channel with the requests to restart the app.
func (s *Server) Relaunches() <-chan Relaunch {
	if s == nil {
		return nil
	}
	return s.relaunches
}

// SetFile changes the source file that is shown.
func (s *Server) SetFile(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.preview.File = path
}

// Close removes the socket. Requests that wait for a restart end without an answer.
func (s *Server) Close() {
	if s == nil {
		return
	}
	close(s.closed)
	_ = s.listener.Close()
}

func (s *Server) accept() {
	for {
		conn, err := s.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			slog.Debug("Failed to accept a remote command", "err", err)
			time.Sleep(100 * time.Millisecond) // e.g. too many open files
			continue
		}
		go s.answer(conn)
	}
}

func (s *Server) answer(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(patience))
	var req request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		slog.Debug("Ignoring a remote command", "err", err)
		return
	}

	var resp response
	switch req.Command {
	case describe:
		s.mu.Lock()
		p := s.preview
		s.mu.Unlock()
		resp.Preview = &p
	case relaunch:
		err, ok := s.requestRelaunch()
		if !ok {
			return
		}
		if err != nil {
			resp.Error = err.Error()
		}
	default:
		resp.Error = fmt.Sprintf("the preview runs another version of axe, which does not know the command %q", req.Command)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(patience))
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		slog.Debug("Failed to answer a remote command", "err", err)
	}
}

// requestRelaunch waits until the app has been restarted, or returns false if the
// preview ends first. It does not matter whether the client still waits: what it
// has changed is to be shown anyway.
func (s *Server) requestRelaunch() (err error, ok bool) {
	result := make(chan error, 1)
	select {
	case s.relaunches <- Relaunch{result}:
	case <-s.closed:
		return nil, false
	}
	select {
	case err := <-result:
		return err, true
	case <-s.closed:
		return nil, false
	}
}

// List returns the previews that are running, by file and device. dir may not exist.
func List(ctx context.Context, dir string) ([]Preview, error) {
	sockets, err := filepath.Glob(filepath.Join(dir, "*"+socketSuffix))
	if err != nil {
		return nil, err
	}
	var previews []Preview
	for _, socket := range sockets {
		ctx, cancel := context.WithTimeout(ctx, patience)
		resp, err := send(ctx, socket, describe)
		cancel()
		if err != nil || resp.Preview == nil {
			slog.Debug("No preview at socket", "path", socket, "err", err)
			continue
		}
		resp.Preview.socket = socket
		previews = append(previews, *resp.Preview)
	}
	slices.SortFunc(previews, func(a, b Preview) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Device, b.Device))
	})
	return previews, nil
}

// Relaunch restarts the app and waits until it shows the preview again. A preview
// that is being built first finishes the build. If ctx ends before, the app is
// still restarted later.
func (p Preview) Relaunch(ctx context.Context) error {
	resp, err := send(ctx, p.socket, relaunch)
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

func send(ctx context.Context, socket, command string) (response, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	err = json.NewEncoder(conn).Encode(request{command})
	var resp response
	if err == nil {
		err = json.NewDecoder(conn).Decode(&resp)
	}
	if ctx.Err() != nil {
		return response{}, ctx.Err()
	}
	if err != nil {
		return response{}, fmt.Errorf("the preview has ended: %w", err)
	}
	return resp, nil
}
