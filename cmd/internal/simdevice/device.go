// Package simdevice boots simulators, shows their screens, and passes touches and keys on to them.
package simdevice

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/procgroup"
)

const (
	// readyTimeout only has to catch a helper that hangs, because one that ends is noticed at once.
	// Right after the first boot of a simulator an overloaded Mac needs more than a minute.
	readyTimeout = 3 * time.Minute

	// stopTimeout is how long Stop lets the helper lift the finger. It gives up by itself before.
	stopTimeout = 5 * time.Second

	// maxAnswerSize is far more than the screenshot of any device has.
	maxAnswerSize = 256 << 20
)

// Device is a connection to a booted simulator, by a helper process. Its methods can be called at the
// same time. Their context only limits the wait for the answer. What they have asked for happens all the
// same, unless the connection ends before.
type Device struct {
	process       *os.Process
	stopTimeout   time.Duration
	width, height int

	writing sync.Mutex // one request at a time
	stdin   io.WriteCloser

	mu      sync.Mutex
	lastID  uint64
	waiting map[uint64]chan<- answer

	done    chan struct{} // closed when the process has ended
	exitErr error         // set before done is closed; read only after <-done
}

// request is a line that the helper reads, see helper/main.m.
type request struct {
	ID    uint64     `json:"id"`
	Do    string     `json:"do"`
	Phase Phase      `json:"phase,omitempty"`
	X     float64    `json:"x"`
	Y     float64    `json:"y"`
	Keys  []keyEvent `json:"keys,omitempty"`
	After uint64     `json:"after"`
}

// answer is a line that the helper writes, and the data that follows it.
type answer struct {
	ID     uint64 `json:"id"`
	Error  string `json:"error"`
	Number uint64 `json:"number"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int    `json:"size"`
	data   []byte
}

// Phase is what a finger does.
type Phase string

const (
	TouchDown Phase = "down"
	TouchMove Phase = "move"
	TouchUp   Phase = "up"
	// TouchCancel takes the finger away without the effects of lifting it: it presses no button, and a list stops at
	// once instead of rolling on.
	TouchCancel Phase = "cancel"
)

// Frame is a picture of the screen in half of its resolution.
type Frame struct {
	Number        uint64 // grows with every frame
	JPEG          []byte
	Width, Height int
}

// Start connects to a booted simulator. An empty setPath stands for Xcode's own device set. ctx only
// limits the start: the connection lasts until Stop, or until the simulator goes away.
func Start(ctx context.Context, udid, setPath string) (*Device, error) {
	helper, err := helperPath(ctx)
	if err != nil {
		return nil, err
	}
	developerDir, err := platform.DeveloperDir(ctx)
	if err != nil {
		return nil, err
	}
	return start(ctx, exec.Command(helper, developerDir, setPath, udid))
}

func start(ctx context.Context, cmd *exec.Cmd) (*Device, error) {
	procgroup.Setup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("creating a pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating a pipe: %w", err)
	}
	stderr := &messages{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the simulator helper: %w", err)
	}
	ready := make(chan answer, 1)
	d := &Device{
		process: cmd.Process, stopTimeout: stopTimeout, stdin: stdin,
		waiting: map[uint64]chan<- answer{0: ready}, done: make(chan struct{}),
	}
	go func() {
		defer close(d.done)
		readErr := d.readAnswers(stdout)
		if readErr != nil {
			_ = procgroup.KillProcess(cmd.Process)
		}
		err := cmd.Wait() // only now, because it closes stdout
		d.exitErr = readErr
		if readErr == nil && err != nil {
			d.exitErr = stderr.explain(err)
		}
	}()

	ctx, cancel := context.WithTimeoutCause(ctx, readyTimeout, fmt.Errorf("no picture within %v", readyTimeout))
	defer cancel()
	size, err := d.await(ctx, 0, ready)
	if err != nil {
		_ = procgroup.KillProcess(cmd.Process)
		<-d.done
		return nil, fmt.Errorf("connecting to the simulator: %w", err)
	}
	d.width, d.height = size.Width, size.Height
	return d, nil
}

// readAnswers passes the answers on until the helper closes its stdout. It never waits for those who
// have asked, so a big or a late answer does not hold up the others.
func (d *Device) readAnswers(stdout io.Reader) error {
	reader := bufio.NewReader(stdout)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return nil // the exit status tells more
		}
		var a answer
		if err := json.Unmarshal(line, &a); err != nil || a.Size < 0 || a.Size > maxAnswerSize {
			return fmt.Errorf("unexpected answer of the simulator helper: %.200q", line)
		}
		if a.Size > 0 {
			a.data = make([]byte, a.Size)
			if _, err := io.ReadFull(reader, a.data); err != nil {
				return nil
			}
		}
		d.mu.Lock()
		asked := d.waiting[a.ID]
		delete(d.waiting, a.ID)
		d.mu.Unlock()
		if asked != nil {
			asked <- a // has room for it
		}
	}
}

// ask sends a request and waits for its answer, until ctx ends.
func (d *Device) ask(ctx context.Context, r request) (answer, error) {
	answers := make(chan answer, 1)
	d.mu.Lock()
	d.lastID++
	r.ID = d.lastID
	d.waiting[r.ID] = answers
	d.mu.Unlock()
	line, err := json.Marshal(r)
	if err != nil {
		d.forget(r.ID)
		return answer{}, err // a coordinate that is no number
	}
	if err := d.send(line); err != nil {
		d.forget(r.ID)
		select {
		case <-d.done:
			return answer{}, d.ended()
		case <-time.After(time.Second): // it has closed its stdin, so it ends right now
			return answer{}, err
		}
	}
	return d.await(ctx, r.ID, answers)
}

// send has no context, because the helper always reads what it gets, also if the simulator hangs.
func (d *Device) send(line []byte) error {
	d.writing.Lock()
	defer d.writing.Unlock()
	if _, err := d.stdin.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("writing to the simulator helper: %w", err)
	}
	return nil
}

func (d *Device) await(ctx context.Context, id uint64, answers <-chan answer) (answer, error) {
	var a answer
	select {
	case a = <-answers:
	case <-ctx.Done():
		d.forget(id)
		return answer{}, context.Cause(ctx)
	case <-d.done:
		select {
		case a = <-answers: // the last thing that the helper has done
		default:
			return answer{}, d.ended()
		}
	}
	if a.Error != "" {
		return answer{}, errors.New(a.Error)
	}
	return a, nil
}

func (d *Device) forget(id uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.waiting, id)
}

func (d *Device) ended() error {
	if err := d.Err(); err != nil {
		return err
	}
	return errors.New("the connection to the simulator is closed")
}

// Size returns the size of the screen in points.
func (d *Device) Size() (width, height int) { return d.width, d.height }

// Touch moves the only finger. x and y are fractions of the screen. Without a down before, the other phases do
// nothing.
func (d *Device) Touch(ctx context.Context, phase Phase, x, y float64) error {
	_, err := d.ask(ctx, request{Do: "touch", Phase: phase, X: x, Y: y})
	return err
}

// Type types text as on a US keyboard.
func (d *Device) Type(ctx context.Context, text string) error {
	keys, err := keysFor(text)
	if err != nil {
		return err
	}
	_, err = d.ask(ctx, request{Do: "keys", Keys: keys})
	return err
}

// Frame returns a frame that is newer than the one with the number after, or nil if the screen does
// not change for a moment. A number of 0 asks for any frame.
func (d *Device) Frame(ctx context.Context, after uint64) (*Frame, error) {
	a, err := d.ask(ctx, request{Do: "frame", After: after})
	if err != nil || a.Size == 0 {
		return nil, err
	}
	return &Frame{Number: a.Number, JPEG: a.data, Width: a.Width, Height: a.Height}, nil
}

// Screenshot returns the screen in its full resolution as a PNG.
func (d *Device) Screenshot(ctx context.Context) ([]byte, error) {
	a, err := d.ask(ctx, request{Do: "screenshot"})
	return a.data, err
}

// Done returns a channel that is closed when the connection has ended, which it also does together
// with the simulator.
func (d *Device) Done() <-chan struct{} { return d.done }

// Err waits for the end of the connection, and returns why it has ended without Stop, if it has.
func (d *Device) Err() error {
	<-d.done
	return d.exitErr
}

// Stop ends the connection. An error means that the simulator may not be usable anymore, for example
// because a finger is still on its screen, or that it was gone before.
func (d *Device) Stop() error {
	_ = d.stdin.Close()
	select {
	case <-d.done:
	case <-time.After(d.stopTimeout):
		slog.Debug("The simulator helper did not end, killing it")
		_ = procgroup.KillProcess(d.process)
		<-d.done
	}
	return d.exitErr
}

// messages keeps the last line of a stderr, and logs all of them.
type messages struct {
	lines lineSplitter
	last  string
}

func (m *messages) Write(data []byte) (int, error) {
	for line := range m.lines.split(data) {
		m.last = line
		slog.Debug("Simulator helper", "message", line)
	}
	return len(data), nil
}

// explain returns what the helper has written before it ended with an error.
func (m *messages) explain(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() && m.last != "" {
		return errors.New(m.last)
	}
	return fmt.Errorf("the simulator helper has ended: %w", err)
}
