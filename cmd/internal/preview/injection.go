package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/storehook"
)

// injection is what every launch of the previewed app adds to its process,
// next to the thunk. It stays the same across relaunches until the network rules change.
type injection struct {
	libraries []string          // dylibs in load order
	env       map[string]string // variables that the libraries read
	storage   *hookedStorage    // nil without storehook
}

// hookedStorage is what storehook adds to an injection.
type hookedStorage struct {
	storehook.Injection
	socket string // of the app
	values bool   // whether the app stores values at launch
}

// hooks says what to attach to a preview besides the loader.
type hooks struct {
	rules  *nethook.Rules    // nil leaves the app's network traffic alone
	values *storehook.Values // to store at every launch; nil leaves alone what is stored
	live   bool              // the preview keeps running, so that other axe commands can change what is stored
}

// prepareInjection builds the loader and the hooks. It is the only place that knows
// how these are attached to a preview.
func prepareInjection(ctx context.Context, dirs previewDirs, deploymentTarget string, h hooks, tc ToolchainRunner) (injection, error) {
	loader, err := codegen.CompileLoader(ctx, dirs.Loader, deploymentTarget, tc)
	if err != nil {
		return injection{}, err
	}
	inj := injection{libraries: []string{loader}, env: make(map[string]string)}
	attach := func(library string, env map[string]string) {
		inj.libraries = append(inj.libraries, library)
		maps.Copy(inj.env, env)
	}

	if h.rules != nil {
		hook, err := h.rules.Prepare(ctx, dirs.Nethook, deploymentTarget, tc)
		if err != nil {
			return injection{}, err
		}
		attach(hook.Library, hook.Env)
	}
	if h.live || h.values != nil {
		if err := os.MkdirAll(filepath.Dir(dirs.Storage), 0o700); err != nil {
			return injection{}, fmt.Errorf("creating the directory for sockets: %w", err)
		}
		hook, err := storehook.Prepare(ctx, dirs.Storehook, dirs.Storage, deploymentTarget, h.values, tc)
		if err != nil {
			return injection{}, err
		}
		attach(hook.Library, hook.Env)
		inj.storage = &hookedStorage{Injection: hook, socket: dirs.Storage, values: h.values != nil}
	}
	return inj, nil
}

// checkValues returns an error if the app that has just been launched could not store the
// values it was launched with. The preview would then show another state than the user expects.
func (inj injection) checkValues(ctx context.Context) error {
	if inj.storage == nil || !inj.storage.values {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkValuesTimeout)
	defer cancel()
	err := storehook.App{Socket: inj.storage.socket}.CheckValues(ctx)
	if errors.Is(err, storehook.ErrNotRunning) || errors.Is(err, storehook.ErrEnded) {
		return nil // the app has crashed, which is reported elsewhere
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errStoredValues, err)
	}
	return nil
}

var errStoredValues = errors.New("the app cannot store the values that it should start with")

const checkValuesTimeout = 15 * time.Second

// withoutValues returns the injection for relaunches that keep what is stored by then, and
// deletes axe's copy of the values, which may be secrets.
func (inj injection) withoutValues() injection {
	if inj.storage == nil || !inj.storage.values {
		return inj
	}
	hook, err := inj.storage.WithoutValues()
	if err != nil {
		slog.Warn("Failed to delete a copy of the stored values", "err", err)
	}
	inj.env = maps.Clone(inj.env)
	maps.DeleteFunc(inj.env, func(name, _ string) bool {
		_, had := inj.storage.Env[name]
		_, has := hook.Env[name]
		return had && !has
	})
	inj.storage = &hookedStorage{Injection: hook, socket: inj.storage.socket}
	return inj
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
