package simruntime

import (
	"bytes"
	"context"
	"fmt"
	"os"

	"github.com/k-kohey/axe/internal/idb"
	"github.com/k-kohey/axe/internal/procgroup"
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

var macTools = tools{simctl: runSimctl, boot: idb.Boot, connect: connectCompanion, showWindow: showWindow}

func runSimctl(ctx context.Context, env map[string]string, args ...string) ([]byte, error) {
	cmd := procgroup.Command(ctx, "xcrun", append([]string{"simctl"}, args...)...)
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w\n%s%s", err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.Bytes(), nil
}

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
