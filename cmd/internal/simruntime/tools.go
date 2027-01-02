package simruntime

import (
	"context"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/simdevice"
)

// tools start the programs that act on a simulator. Tests replace them by a simulator in memory.
// An empty setPath stands for Xcode's own device set.
type tools struct {
	// simctl runs xcrun simctl with env on top of the environment of axe, and returns its
	// standard output. Its error contains what simctl printed.
	simctl func(ctx context.Context, env map[string]string, args ...string) ([]byte, error)
	// boot returns once the simulator is usable, also if it was booted already.
	boot func(ctx context.Context, udid, setPath string) error
	// connect connects to a booted simulator. ctx only limits the start.
	connect    func(ctx context.Context, udid, setPath string) (device, error)
	showWindow func(ctx context.Context, udid, setPath string) error
}

// device is a connection to a booted simulator, see simdevice.Device.
type device interface {
	Size() (width, height int)
	Frame(ctx context.Context, after uint64) (*simdevice.Frame, error)
	Screenshot(ctx context.Context) ([]byte, error)
	Touch(ctx context.Context, phase simdevice.Phase, x, y float64) error
	Type(ctx context.Context, text string) error
	// Done is closed when the connection has ended. Err then returns why.
	Done() <-chan struct{}
	Err() error
	Stop() error
}

var macTools = tools{simctl: platform.RunSimctl, boot: simdevice.Boot, connect: connectDevice, showWindow: showWindow}

func connectDevice(ctx context.Context, udid, setPath string) (device, error) {
	d, err := simdevice.Start(ctx, udid, setPath)
	if err != nil {
		return nil, err // not d, which would be a device that is not nil
	}
	return d, nil
}
