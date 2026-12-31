package preview

import (
	"context"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

// injection is what every launch of the previewed app adds to its process,
// next to the thunk. It stays the same across relaunches.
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
