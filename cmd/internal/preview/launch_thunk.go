package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
)

// launchThunkConfig holds what compileLaunchThunk needs to compile the thunk an app is
// launched with in watch and serve mode.
type launchThunkConfig struct {
	sourceFile    string
	selector      string
	pc            ProjectConfig
	bs            *build.Settings
	dirs          previewDirs
	indexCache    *sharedIndexCache
	preThunkDepth int
	strict        bool
	build         BuildRunner
	toolchain     ToolchainRunner

	// justBuilt is false when the app is reused from an earlier run and may not match the source.
	justBuilt bool
	// onStatus reports the phase to serve clients.
	onStatus func(phase string)
}

// launchThunk is a compiled thunk with what is needed to keep it up to date.
type launchThunk struct {
	dylibPath string
	target    *previewTarget
	appStale  bool // see watchState.appStale
}

// compileLaunchThunk compiles the thunk to launch the app with. When an app from an earlier
// run does not match the source anymore, it is rebuilt first.
func compileLaunchThunk(ctx context.Context, cfg launchThunkConfig) (*launchThunk, error) {
	loadIndexCache(ctx, cfg.pc, cfg.dirs, cfg.indexCache)

	if !cfg.justBuilt {
		thunk, err := cfg.compileForReusedApp(ctx)
		if err == nil {
			return thunk, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		slog.Info("Previous build does not match the source, rebuilding", "err", err)
		cfg.onStatus("building")
		err = rebuildApp(ctx, cfg.pc, cfg.bs, cfg.dirs, cfg.indexCache, cfg.build)
		// An app described by build info is not xcodebuild's to rebuild; make do with it.
		if err != nil && !errors.Is(err, build.ErrRebuildUnsupported) {
			if cfg.strict || ctx.Err() != nil {
				return nil, err
			}
			return cfg.compileForStaleApp(ctx, err)
		}
	}

	cfg.onStatus("compiling_thunk")
	target, err := resolveTarget(ctx, cfg.sourceFile, cfg.preThunkDepth, cfg.indexCache.Get())
	if err != nil {
		return nil, err
	}
	dylibPath, files, err := cfg.job().compileExcludingFailures(ctx, target.files)
	if err != nil {
		return nil, err
	}
	target.files = files
	return &launchThunk{dylibPath: dylibPath, target: target}, nil
}

// compileForReusedApp compiles without excluding members, because errors most likely mean that
// the app is outdated.
func (cfg launchThunkConfig) compileForReusedApp(ctx context.Context) (*launchThunk, error) {
	cfg.onStatus("compiling_thunk")
	cache := cfg.indexCache.Get()
	if cache == nil || cache.FileData(cfg.sourceFile) == nil {
		return nil, fmt.Errorf("%s is not part of the previous build", cfg.sourceFile)
	}
	target, err := resolveTarget(ctx, cfg.sourceFile, cfg.preThunkDepth, cache)
	if err != nil {
		return nil, err
	}
	dylibPath, err := cfg.job().compile(ctx, target.files)
	if err != nil {
		return nil, err
	}
	return &launchThunk{dylibPath: dylibPath, target: target}, nil
}

// compileForStaleApp previews with the app of the last successful build, after building the
// current source failed with buildErr. The next change retries the build.
func (cfg launchThunkConfig) compileForStaleApp(ctx context.Context, buildErr error) (*launchThunk, error) {
	cfg.onStatus("compiling_thunk")
	// Replacements would mix the broken source into the old app, so only show its #Preview.
	dylibPath, err := compileMainOnlyPipeline(ctx, cfg.sourceFile, cfg.bs, cfg.dirs, cfg.selector, 0, cfg.toolchain)
	if err != nil {
		slog.Debug("Preview does not compile against the last successful build", "err", err)
		return nil, buildErr
	}
	fmt.Fprintf(os.Stderr, "\n%v\nShowing the last successful build. Fix the error and save to rebuild.\n", buildErr)
	return &launchThunk{
		dylibPath: dylibPath,
		target: &previewTarget{
			sourceFile: cfg.sourceFile,
			files:      []analysis.FileThunkData{{AbsPath: cfg.sourceFile}},
		},
		appStale: true,
	}, nil
}

func (cfg launchThunkConfig) job() thunkJob {
	return thunkJob{
		sourceFile: cfg.sourceFile,
		selector:   cfg.selector,
		counter:    0,
		cache:      cfg.indexCache.Get(),
		bs:         cfg.bs,
		dirs:       cfg.dirs,
		toolchain:  cfg.toolchain,
		strict:     cfg.strict,
	}
}

// rebuildApp builds the app and refreshes bs and indexCache from the result.
func rebuildApp(ctx context.Context, pc ProjectConfig, bs *build.Settings, dirs previewDirs, indexCache *sharedIndexCache, br BuildRunner) error {
	if err := build.Run(ctx, pc, dirs.ProjectDirs, br); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	build.ExtractCompilerPaths(ctx, bs, dirs.ProjectDirs)
	loadIndexCache(ctx, pc, dirs, indexCache)
	return nil
}

// loadIndexCache refreshes the shared cache from the Index Store on disk. In multi-stream mode
// this makes the new data visible to all streams. On failure the previous cache is kept.
func loadIndexCache(ctx context.Context, pc ProjectConfig, dirs previewDirs, indexCache *sharedIndexCache) {
	cache, err := analysis.LoadIndexStore(ctx, dirs.IndexStorePath(), pc.ProjectRoot())
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("Index store cache unavailable", "err", err)
		}
		return
	}
	indexCache.Set(cache)
}
