package simruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/simdevice"
)

const textWithoutKeys = "あ"

// fakeDevice is a connection to a simulator with a screen of 390 x 844 points.
type fakeDevice struct {
	udid    string
	stopErr error // of Stop

	once sync.Once
	done chan struct{}
	err  error

	mu       sync.Mutex
	hangs    bool // gives no answers
	inputs   []string
	inputErr error // of the next input, which arrives all the same
	frame    simdevice.Frame
	frameErr error         // of the next frame
	changed  chan struct{} // closed by the next change of the screen
}

func newFakeDevice(udid string) *fakeDevice {
	return &fakeDevice{udid: udid, done: make(chan struct{}), changed: make(chan struct{})}
}

// set changes how the device behaves while others may use it.
func (d *fakeDevice) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

func (d *fakeDevice) Done() <-chan struct{} { return d.done }
func (d *fakeDevice) Err() error            { <-d.done; return d.err }

func (d *fakeDevice) Stop() error {
	if !d.isRunning() {
		return nil
	}
	d.end(nil)
	return d.stopErr
}

func (d *fakeDevice) end(err error) {
	d.once.Do(func() {
		d.err = err
		close(d.done)
	})
}

func (d *fakeDevice) isRunning() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

func (d *fakeDevice) Size() (width, height int) { return 390, 844 }

// answer waits for the end of ctx if the simulator hangs. Otherwise it is faster than that.
func (d *fakeDevice) answer(ctx context.Context) error {
	d.mu.Lock()
	hangs := d.hangs
	d.mu.Unlock()
	if !hangs {
		return nil
	}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-d.done:
		return errors.New("the connection is closed")
	}
}

func (d *fakeDevice) input(ctx context.Context, format string, args ...any) error {
	if !d.isRunning() {
		return errors.New("the connection is closed")
	}
	d.mu.Lock()
	d.inputs = append(d.inputs, fmt.Sprintf(format, args...))
	err := d.inputErr
	d.inputErr = nil
	d.mu.Unlock()
	if err != nil {
		return err
	}
	return d.answer(ctx)
}

func (d *fakeDevice) Touch(ctx context.Context, phase simdevice.Phase, x, y float64) error {
	return d.input(ctx, "%s %.4g,%.4g", phase, x, y)
}

func (d *fakeDevice) Type(ctx context.Context, text string) error {
	if text == textWithoutKeys {
		return fmt.Errorf("cannot type: %w", simdevice.ErrNoKey)
	}
	return d.input(ctx, "text %s", text)
}

func (d *fakeDevice) arrived() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.inputs)
}

func (d *fakeDevice) Screenshot(ctx context.Context) ([]byte, error) {
	if err := d.answer(ctx); err != nil {
		return nil, err
	}
	return []byte("png"), nil
}

// show changes the screen.
func (d *fakeDevice) show(jpeg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.frame = simdevice.Frame{Number: d.frame.Number + 1, JPEG: []byte(jpeg), Width: 195, Height: 422}
	close(d.changed)
	d.changed = make(chan struct{})
}

// Frame waits for a change like the real one.
func (d *fakeDevice) Frame(ctx context.Context, after uint64) (*simdevice.Frame, error) {
	if err := d.answer(ctx); err != nil {
		return nil, err
	}
	timeout := time.After(200 * time.Millisecond)
	for {
		d.mu.Lock()
		frame, err, changed := d.frame, d.frameErr, d.changed
		d.frameErr = nil
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if frame.Number > after {
			return &frame, nil
		}
		select {
		case <-changed:
		case <-timeout:
			return nil, nil
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-d.done:
			return nil, errors.New("the connection is closed")
		}
	}
}
