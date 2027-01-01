package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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
	builds        *buildLog
	preThunkDepth int
	strict        bool
	build         BuildRunner
	toolchain     ToolchainRunner

	// justBuilt is false when the app is from an earlier run or another stream, and may not match
	// the source.
	justBuilt bool
	// onStatus reports the phase to serve clients.
	onStatus func(phase string)
}

// launchThunk is a compiled thunk with what is needed to keep it up to date.
type launchThunk struct {
	dylibPath string
	target    *previewTarget
	code      *baseline // what the app was last built from, or failed to
	appStale  bool      // code does not build, so the app is from an earlier build
}

// compileLaunchThunk compiles the thunk to launch the app with. When an app from an earlier
// run does not match the source anymore, it is rebuilt first.
func compileLaunchThunk(ctx context.Context, cfg launchThunkConfig) (*launchThunk, error) {
	written := appBuildTime(cfg.bs, cfg.dirs)
	code := cfg.appCode(written)
	loadIndexCache(ctx, cfg.pc, cfg.bs, cfg.dirs, cfg.indexCache)

	if !cfg.justBuilt {
		thunk, err := cfg.compileForReusedApp(ctx, code, written)
		if err == nil {
			return thunk, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		slog.Info("Previous build does not match the source, rebuilding", "err", err)
		cfg.onStatus("building")
		code, err = rebuildApp(ctx, cfg.pc, cfg.bs, cfg.dirs, cfg.indexCache, cfg.builds, []string{cfg.sourceFile}, cfg.build)
		// An app described by build info is not xcodebuild's to rebuild; make do with it.
		if err != nil && !errors.Is(err, build.ErrRebuildUnsupported) {
			if cfg.strict || ctx.Err() != nil {
				return nil, err
			}
			return cfg.compileForStaleApp(ctx, code, err)
		}
	}

	cfg.onStatus("compiling_thunk")
	job := cfg.job()
	target, err := job.resolveTarget(ctx, cfg.preThunkDepth)
	if err != nil {
		return nil, err
	}
	dylibPath, err := job.compileForNewApp(ctx, target, code)
	if err != nil {
		return nil, err
	}
	return &launchThunk{dylibPath: dylibPath, target: target, code: code}, nil
}

// appCode returns the code that the app in the build directory was built from, which was last
// changed at written.
func (cfg launchThunkConfig) appCode(written time.Time) *baseline {
	if !cfg.pc.UsesBuildInfo() {
		return cfg.builds.appCode(written)
	}
	code := readBaseline([]string{cfg.sourceFile})
	code.appBuilt = written
	return code
}

// compileForReusedApp returns an error if the app, which was built from code and last changed at
// written, may be outdated. It compiles without excluding members, because errors most likely mean
// the same.
func (cfg launchThunkConfig) compileForReusedApp(ctx context.Context, code *baseline, written time.Time) (*launchThunk, error) {
	cfg.onStatus("compiling_thunk")
	job := cfg.job()
	if job.cache == nil || job.cache.FileData(cfg.sourceFile) == nil {
		return nil, fmt.Errorf("%s is not part of the previous build", cfg.sourceFile)
	}
	target, err := job.resolveTarget(ctx, cfg.preThunkDepth)
	if err != nil {
		return nil, err
	}
	// A thunk only contains bodies, so it also compiles when the app lacks other changes. An app
	// described by build info cannot be rebuilt.
	if !cfg.pc.UsesBuildInfo() {
		cfg.builds.preview(cfg.sourceFile, target.sources()) // so that a rebuild reads them when it starts
		for _, path := range target.sources() {
			saved := modTime(path)
			// The code can be the same as before the build again, while the app has what was saved
			// in between.
			undone := !saved.Before(code.start) && !saved.Before(written)
			if (code.changed(path) || undone) && !cfg.builds.generated(path) {
				return nil, fmt.Errorf("%s was modified after the build had started", path)
			}
		}
	}
	dylibPath, err := job.compile(ctx, target.files)
	if err != nil {
		return nil, err
	}
	return &launchThunk{dylibPath: dylibPath, target: target, code: code}, nil
}

// compileForStaleApp previews with the app of the last successful build, after building code failed
// with buildErr. The next change retries the build.
func (cfg launchThunkConfig) compileForStaleApp(ctx context.Context, code *baseline, buildErr error) (*launchThunk, error) {
	cfg.onStatus("compiling_thunk")
	// Replacements would mix the broken source into the old app, so only show its #Preview.
	preview, err := analysis.FindPreview(cfg.sourceFile, cfg.selector)
	if err != nil {
		return nil, buildErr
	}
	dylibPath, err := compileMainOnlyPipeline(ctx, cfg.sourceFile, cfg.bs, cfg.dirs, preview, 0, cfg.toolchain)
	if err != nil {
		slog.Debug("Preview does not compile against the last successful build", "err", err)
		return nil, buildErr
	}
	reportLastBuildShown(buildErr)
	return &launchThunk{
		dylibPath: dylibPath,
		target: &previewTarget{
			sourceFile: cfg.sourceFile,
			files:      []analysis.FileThunkData{{AbsPath: cfg.sourceFile}},
			code:       code,
		},
		code:     code,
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

// rebuildApp builds the app and refreshes bs and indexCache from the result. files are those to
// watch for changes during the build. The returned baseline is the code that was built, also after
// an error.
func rebuildApp(ctx context.Context, pc ProjectConfig, bs *build.Settings, dirs previewDirs, indexCache *sharedIndexCache, builds *buildLog, files []string, br BuildRunner) (*baseline, error) {
	run := &loggedBuild{BuildRunner: br, log: builds, code: readBaseline(files)}
	if err := build.Run(ctx, pc, dirs.ProjectDirs, run); err != nil {
		return run.code, fmt.Errorf("build failed: %w", err)
	}
	build.ExtractCompilerPaths(ctx, bs, dirs.ProjectDirs)
	loadIndexCache(ctx, pc, bs, dirs, indexCache)
	return run.code, nil
}

// loadIndexCache refreshes the shared cache from the Index Store on disk. In multi-stream mode
// this makes the new data visible to all streams. On failure the previous cache is kept.
func loadIndexCache(ctx context.Context, pc ProjectConfig, bs *build.Settings, dirs previewDirs, indexCache *sharedIndexCache) {
	cache, err := analysis.LoadIndexStore(ctx, dirs.IndexStorePath(), analysis.IndexStoreScope{SourceRoot: pc.ProjectRoot(), AppModule: bs.ModuleName})
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("Index store cache unavailable", "err", err)
		}
		return
	}
	indexCache.Set(cache)
}
