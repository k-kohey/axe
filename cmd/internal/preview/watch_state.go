package preview

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

// watchState holds mutable state for the watch loop, protected by a mutex.
// Immutable configuration (device, loaderPath, etc.) lives in watchContext.
type watchState struct {
	mu              sync.Mutex
	reloadCounter   int
	previewSelector string
	previewIndex    int                       // current 0-based preview index
	previewCount    int                       // total number of #Preview blocks (0 = unknown)
	building        bool                      // true while rebuildAndRelaunch is running
	trackedFiles    []string                  // target + dependency file paths
	depGraph        *analysis.DependencyGraph // transitive dependency graph (nil = fallback to rebuild)
	indexCache      *sharedIndexCache         // shared Index Store cache (nil = fallback to parser)

	// files holds the members of each tracked file that the thunk replaces, by clean path. All
	// other code needs a rebuild to change. The members were found with the Index Store of the
	// last build, which no longer describes the files once they are edited. From then on their
	// positions identify them (see Replacement.Member).
	files map[string]analysis.FileThunkData
	// snapshots holds the code of each tracked file that the running app corresponds to, by
	// clean path. Bodies of the members in files may be newer.
	snapshots map[string]analysis.Snapshot

	// appStale is true when the running app lacks changes that only a rebuild can bring in,
	// because that rebuild failed. Hot reload would then run new code against old code, so
	// every change retries the rebuild instead.
	appStale bool
	// unbuiltChanges is true when files outside of depGraph changed since the last build. They
	// do not affect the preview until an edit starts to use them, which hot reload cannot compile.
	unbuiltChanges bool

	// Used by writtenByBuild. buildCount, buildStart and buildEnd describe the last rebuild.
	buildCount  int
	buildStart  time.Time
	buildEnd    time.Time
	buildWrites map[string]buildWrite // by clean path

	maxThunkFiles    int // max tracked files for incremental thunk (0 = unlimited)
	preThunkDepth    int // initial thunk generation depth
	incrementalCount int // consecutive incremental reloads since last rebuild

	// LRU eviction state: usageTick is a monotonic counter incremented on each
	// file touch; lastUsed maps cleaned file paths to their last usage tick.
	usageTick int64
	lastUsed  map[string]int64
}

// buildWrite records that a file changed while a build was running.
type buildWrite struct {
	build     int  // watchState.buildCount of that build
	generated bool // whether the change was attributed to the build
}

// newWatchState creates the state for an app that was launched with thunk.
func newWatchState(thunk *launchThunk, selector string, indexCache *sharedIndexCache, maxThunkFiles, preThunkDepth int) *watchState {
	ws := &watchState{
		reloadCounter: 1, // 0 was used for the initial launch
		indexCache:    indexCache,
		maxThunkFiles: maxThunkFiles,
		preThunkDepth: preThunkDepth,
		appStale:      thunk.appStale,
	}
	ws.adopt(thunk.target, selector)
	return ws
}

// adopt records that the app now runs a thunk for target.
func (ws *watchState) adopt(target *previewTarget, selector string) {
	previewCount := 0
	if blocks, err := analysis.PreviewBlocks(target.sourceFile); err == nil {
		previewCount = len(blocks)
	}
	previewIndex, err := strconv.Atoi(selector)
	if err != nil {
		previewIndex = 0 // previews can also be selected by title
	}

	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.previewSelector = selector
	ws.previewIndex = previewIndex
	ws.previewCount = previewCount
	ws.depGraph = target.depGraph
	ws.trackedFiles = target.paths()
	ws.files = make(map[string]analysis.FileThunkData, len(target.files))
	for _, f := range target.files {
		ws.files[filepath.Clean(f.AbsPath)] = f
	}
	ws.snapshots = target.snapshots
	ws.incrementalCount = 0
	ws.lastUsed = make(map[string]int64, len(ws.trackedFiles))
	ws.usageTick = 0
	for _, path := range ws.trackedFiles {
		touchTrackedFile(ws, filepath.Clean(path))
	}
}

// canHotReload reports whether hot reload can bring in everything that changed in the tracked
// files since the app was built.
func (ws *watchState) canHotReload() bool {
	ws.mu.Lock()
	stale := ws.appStale
	tracked := append([]string{}, ws.trackedFiles...)
	files := maps.Clone(ws.files)
	snapshots := maps.Clone(ws.snapshots)
	ws.mu.Unlock()

	if stale {
		return false
	}
	// All files, not only the one that was reported: the debouncer merges changes.
	for _, path := range tracked {
		clean := filepath.Clean(path)
		current, err := analysis.TakeSnapshot(path)
		if err != nil {
			slog.Warn("Cannot read changed file, falling back to rebuild", "path", path, "err", err)
			return false
		}
		if !current.DiffersOnlyIn(files[clean].Members(), snapshots[clean]) {
			slog.Info("Change is not hot-reloadable, performing full rebuild", "path", path)
			return false
		}
		if _, err := files[clean].Update(); err != nil {
			slog.Info("Change is not hot-reloadable, performing full rebuild", "path", path, "err", err)
			return false
		}
	}
	return true
}

// currentFiles returns the given tracked files with the code that their members have now.
func (ws *watchState) currentFiles(paths []string) ([]analysis.FileThunkData, error) {
	ws.mu.Lock()
	mapped := maps.Clone(ws.files)
	ws.mu.Unlock()
	files := make([]analysis.FileThunkData, len(paths))
	for i, path := range paths {
		file, err := mapped[filepath.Clean(path)].Update()
		if err != nil {
			return nil, err
		}
		files[i] = file
	}
	return files, nil
}

// acceptUnbuiltCode makes the tracked files as they are now the ones that later edits are
// compared with, although the running app was built from older ones.
func (ws *watchState) acceptUnbuiltCode(flagsModule string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.snapshots = takeSnapshots(ws.trackedFiles)
	var mapped, kept []analysis.FileThunkData
	for _, path := range ws.trackedFiles {
		clean := filepath.Clean(path)
		file, err := analysis.DependencyFile(path, ws.indexCache.Get(), flagsModule)
		if err != nil {
			continue // has no snapshot either, so the next edit leads here again
		}
		// The compiler may have rejected the other members when the thunk was first compiled.
		file = file.RestrictToNamesIn(ws.files[clean])
		ws.files[clean] = file.Restrict(file.Members())
		mapped, kept = append(mapped, file), append(kept, ws.files[clean])
	}
	reportExcluded(mapped, kept)
}

// relevantChange reports whether a change of the file at cleanPath may affect the preview.
func (ws *watchState) relevantChange(cleanPath string) bool {
	if ws.writtenByBuild(cleanPath) {
		slog.Debug("Ignoring file that the build generates", "path", cleanPath)
		return false
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	// Files outside the dependency graph cannot affect the preview, unless the last build
	// failed: then the error may be in any file.
	if ws.depGraph != nil && !ws.depGraph.Contains(cleanPath) && !ws.appStale {
		slog.Debug("Ignoring file change outside dependency graph", "path", cleanPath)
		ws.unbuiltChanges = true
		return false
	}
	return true
}

// writtenByBuild reports whether the file at cleanPath is generated by the build rather than
// edited. Reacting to such a file with a rebuild would write it again, forever.
//
// The two cannot be told apart for certain. A file counts as generated when it changed during
// two builds in a row, so that an edit made while a build is running still gets through.
func (ws *watchState) writtenByBuild(cleanPath string) bool {
	info, err := os.Stat(cleanPath)
	if err != nil {
		return false
	}

	ws.mu.Lock()
	defer ws.mu.Unlock()
	if info.ModTime().Before(ws.buildStart) || info.ModTime().After(ws.buildEnd) {
		return false
	}
	previous, seen := ws.buildWrites[cleanPath]
	if seen && previous.build == ws.buildCount {
		return previous.generated // another event for the same write
	}
	generated := seen && previous.build == ws.buildCount-1
	if ws.buildWrites == nil {
		ws.buildWrites = make(map[string]buildWrite)
	}
	ws.buildWrites[cleanPath] = buildWrite{build: ws.buildCount, generated: generated}
	if !generated {
		return false
	}
	// The app was built with this content, not with the one from before the build.
	if _, tracked := ws.snapshots[cleanPath]; tracked {
		maps.Copy(ws.snapshots, takeSnapshots([]string{cleanPath}))
	}
	return true
}

func (ws *watchState) hasUnbuiltChanges() bool {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.unbuiltChanges
}

// trackedSet returns the clean paths of the tracked files.
func (ws *watchState) trackedSet() map[string]bool {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return buildTrackedSet(ws.trackedFiles)
}

// buildTrackedSet creates a set of cleaned file paths for efficient lookup.
func buildTrackedSet(files []string) map[string]bool {
	set := make(map[string]bool, len(files))
	for _, f := range files {
		set[filepath.Clean(f)] = true
	}
	return set
}
