package simruntime

import (
	"context"
	"fmt"

	"github.com/k-kohey/axe/internal/idb"
	"github.com/k-kohey/axe/internal/platform"
)

// tools start the programs that act on a simulator. Tests replace them by a simulator in memory.
// An empty setPath stands for Xcode's own device set.
type tools struct {
	// simctl runs xcrun simctl with env on top of the environment of axe, and returns its
	// standard output. Its error contains what simctl printed.
	simctl func(ctx context.Context, env map[string]string, args ...string) ([]byte, error)
	boot   func(ctx context.Context, udid, setPath string) error
	// connect starts an idb_companion. ctx only limits the start.
	connect    func(ctx context.Context, udid, setPath string) (companion, idb.IDBClient, error)
	showWindow func(ctx context.Context, udid, setPath string) error
}

// companion is a running idb_companion.
type companion interface {
	// Done is closed when the process has ended. Err then returns why.
	Done() <-chan struct{}
	Err() error
	Stop() error
}

var macTools = tools{simctl: platform.RunSimctl, boot: idb.Boot, connect: connectCompanion, showWindow: showWindow}

func connectCompanion(ctx context.Context, udid, setPath string) (companion, idb.IDBClient, error) {
	process, err := idb.Start(ctx, udid, setPath)
	if err != nil {
		return nil, nil, fmt.Errorf("starting idb companion: %w", err)
	}
	client, err := idb.NewClient(process.Address())
	if err != nil {
		_ = process.Stop()
		return nil, nil, err
	}
	return process, client, nil
}
