package preview

import (
	"context"
	"log/slog"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

// injection is what every launch of the previewed app adds to its process,
// next to the thunk. It stays the same across relaunches until the network rules change.
type injection struct {
	libraries []string          // dylibs in load order
	env       map[string]string // variables that the libraries read
}

// prepareInjection builds the loader and, when there are rules, nethook. It is
// the only place that knows how nethook is attached to a preview.
func prepareInjection(ctx context.Context, dirs previewDirs, deploymentTarget string, rules *nethook.Rules, tc ToolchainRunner) (injection, error) {
	loader, err := codegen.CompileLoader(ctx, dirs.Loader, deploymentTarget, tc)
	if err != nil {
		return injection{}, err
	}
	if rules == nil {
		return injection{libraries: []string{loader}}, nil
	}

	hook, err := rules.Prepare(ctx, dirs.Nethook, deploymentTarget, tc)
	if err != nil {
		return injection{}, err
	}
	return injection{libraries: []string{loader, hook.Library}, env: hook.Env}, nil
}

// watchRules returns a channel that receives the rules again each time their
// file changes, until ctx ends. It holds only the newest rules, so a slow reader
// skips the ones in between. A mistake in the file is logged.
func watchRules(ctx context.Context, rules *nethook.Rules) <-chan *nethook.Rules {
	if rules == nil {
		return nil
	}
	ch := make(chan *nethook.Rules, 1)
	go rules.Watch(ctx, func(changed *nethook.Rules, err error) {
		if err != nil {
			slog.Warn("Keeping the previous network rules", "err", err)
			return
		}
		select {
		case <-ch:
		default:
		}
		ch <- changed // never blocks: this goroutine is the only sender
	})
	return ch
}
