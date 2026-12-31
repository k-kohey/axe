package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

// watchState holds mutable state for the watch loop. Only the goroutine of the loop may use it.
// Immutable configuration (device, loaderPath, etc.) lives in watchContext.
type watchState struct {
	reloadCounter   int
	previewSelector string
	previewIndex    int               // current 0-based preview index
	previewCount    int               // total number of #Preview blocks (0 = unknown)
	indexCache      *sharedIndexCache // shared Index Store cache (nil = fallback to parser)

	// target is the current preview with the members that the thunk replaces. All other code needs
	// a rebuild to change. The members were found with the Index Store of the last build, which no
	// longer describes the files once they are edited. From then on their positions identify them
	// (see Replacement.Member).
	target *previewTarget

	// built is the code that the running app was built from.
	built *baseline
	// shown holds the code of the files that hot reload has changed in the app, by clean path. It
	// is nil when the app has some of the current code of a file, but not all.
	shown map[string][]byte
	// seen is the code that the loop last tried to show, which the app lacks after an error.
	seen *baseline

	builds *buildLog

	maxThunkFiles    int // max tracked files for incremental thunk (0 = unlimited)
	preThunkDepth    int // initial thunk generation depth
	incrementalCount int // consecutive incremental reloads since last rebuild

	// LRU eviction state: usageTick is a monotonic counter incremented on each
	// file touch; lastUsed maps cleaned file paths to their last usage tick.
	usageTick int64
	lastUsed  map[string]int64
}

// newWatchState creates the state for an app that was launched with thunk.
func newWatchState(thunk *launchThunk, selector string, indexCache *sharedIndexCache, builds *buildLog, maxThunkFiles, preThunkDepth int) *watchState {
	ws := &watchState{
		reloadCounter: 1, // 0 was used for the initial launch
		indexCache:    indexCache,
		builds:        builds,
		maxThunkFiles: maxThunkFiles,
		preThunkDepth: preThunkDepth,
	}
	if thunk.appStale {
		ws.replaceApp(&baseline{})
		ws.seen = thunk.code
	} else {
		ws.replaceApp(thunk.code)
	}
	ws.adopt(thunk.target, selector)
	return ws
}

// replaceApp records that an app that was built from code runs now.
func (ws *watchState) replaceApp(code *baseline) {
	ws.built = code
	ws.shown = make(map[string][]byte)
	ws.seen = &baseline{} // what has changed during the build is still to be shown
}

// adopt records that the app now runs a thunk for target.
func (ws *watchState) adopt(target *previewTarget, selector string) {
	for _, path := range ws.sources(target) {
		ws.built.content(path) // remembers it, before the file can change
	}
	for _, path := range target.paths() {
		if !ws.built.matches(path, target.code.content(path)) {
			ws.shown[path] = nil
		}
	}
	previewCount := 0
	if blocks, err := analysis.PreviewBlocks(target.sourceFile); err == nil {
		previewCount = len(blocks)
	}
	previewIndex, err := strconv.Atoi(selector)
	if err != nil {
		previewIndex = 0 // previews can also be selected by title
	}

	ws.previewSelector = selector
	ws.previewIndex = previewIndex
	ws.previewCount = previewCount
	ws.target = target
	ws.incrementalCount = 0
	ws.lastUsed = make(map[string]int64, len(target.files))
	ws.usageTick = 0
	for _, path := range target.paths() {
		touchTrackedFile(ws, path)
	}
}

// sources returns the clean paths of all files that target may depend on.
func (ws *watchState) sources(target *previewTarget) []string {
	paths := target.paths()
	if target.depGraph != nil {
		paths = append(paths, target.depGraph.Files()...)
	} else {
		// Any file may be a dependency. Those that were reported as changed are in built.
		paths = slices.AppendSeq(paths, maps.Keys(ws.built.files))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// knownFiles returns the clean paths of the files that matter for target or did for earlier ones.
func (ws *watchState) knownFiles(target *previewTarget) []string {
	paths := ws.sources(target)
	for _, b := range []*baseline{ws.built, ws.seen} {
		paths = slices.AppendSeq(paths, maps.Keys(b.files))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// readCode reads the current code of target.
func (ws *watchState) readCode(target *previewTarget) *baseline {
	return readBaseline(ws.knownFiles(target))
}

// outdated reports whether the app shows other code of the file at path than it has now.
func (ws *watchState) outdated(path string) bool {
	content := readSource(path)
	if shown, ok := ws.shown[path]; ok {
		if shown != nil && bytes.Equal(shown, content) {
			return false
		}
	} else if ws.built.matches(path, content) {
		return false
	}
	return !ws.builds.generated(path)
}

func (ws *watchState) upToDate() bool {
	return !slices.ContainsFunc(ws.sources(ws.target), ws.outdated)
}

// relevantChange reports whether the loop has to react to a change of the file at path.
func (ws *watchState) relevantChange(path string) bool {
	if ws.target.depGraph == nil {
		ws.built.content(path) // makes it one of the sources
	}
	if ws.upToDate() {
		slog.Debug("Ignoring file change that does not affect the preview", "path", path)
		return false
	}
	// The app lacks changes, so the cause may be in any file. Saving a file is enough to try
	// again, but builds write files too, and reacting to those would never end.
	return ws.builds.savedSinceBuild(path) || ws.changedSinceSeen(path)
}

func (ws *watchState) changedSinceSeen(path string) bool {
	return ws.seen.changed(path) && !ws.builds.generated(path)
}

// missedChanges returns the files that have changed since the loop last tried to show them. The
// watcher drops events while the loop is busy.
func (ws *watchState) missedChanges() []string {
	if ws.upToDate() {
		return nil
	}
	return slices.DeleteFunc(ws.knownFiles(ws.target), func(path string) bool { return !ws.changedSinceSeen(path) })
}

// reloadPlan is what hot reload can do to show the current code of a preview.
type reloadPlan struct {
	target  *previewTarget    // with the current code of its files
	added   int               // number of files that the last thunk did not replace
	changes map[string][]byte // additions to watchState.shown

	// missing is a change that only a rebuild can bring in. target leaves it out.
	missing error
}

// plan finds out how to show the preview of target with the given code, which has just been read.
func (ws *watchState) plan(job thunkJob, target *previewTarget, code *baseline) *reloadPlan {
	next := *target
	next.files = nil
	p := &reloadPlan{target: &next, changes: make(map[string][]byte)}
	reject := func(path string, err error) {
		if !ws.builds.generated(path) {
			p.missing = err
		}
	}

	for _, file := range target.files {
		path := filepath.Clean(file.AbsPath)
		content := code.content(path)
		current, err := file.Update()
		if err == nil {
			err = ws.built.differsOnlyIn(file.Members(), path, content)
		}
		if err != nil {
			reject(path, err)
			if file.AbsPath == target.sourceFile {
				next.files = append(next.files, file.Restrict(nil)) // for its #Preview
				p.changes[path] = nil
			}
			continue
		}
		next.files = append(next.files, current)
		if !ws.built.matches(path, content) {
			p.changes[path] = content
		}
	}

	tracked := target.paths()
	var added []analysis.FileThunkData
	for _, path := range ws.sources(target) {
		content := code.content(path)
		_, replaced := ws.shown[path]
		if slices.Contains(tracked, path) || !replaced && ws.built.matches(path, content) {
			continue
		}
		file, err := analysis.DependencyFile(path, job.cache, job.bs.SwiftFlagsModule)
		if err == nil {
			err = ws.built.differsOnlyIn(file.Members(), path, content)
		}
		if err == nil && codegen.HasBaseNameCollision(path, tracked) {
			err = fmt.Errorf("another file is called like %s", path)
		}
		if err != nil {
			reject(path, err)
			continue
		}
		p.changes[path] = content
		if len(file.Types) > 0 && (replaced || ws.built.differsOnlyIn(nil, path, content) != nil) {
			added = append(added, file)
			tracked = append(tracked, path)
		}
	}

	next.files = append(ws.makeRoom(next.files, len(added), target.sourceFile, p.changes), added...)
	if p.added = len(added); p.added > 0 && ws.maxThunkFiles > 0 && len(next.files) > ws.maxThunkFiles {
		p.missing = errors.New("too many files have changed since the last build")
	}
	return p
}

// makeRoom removes the least recently used files, so that count can be added without exceeding
// maxThunkFiles. Files that the app was built with other code of have to stay.
func (ws *watchState) makeRoom(files []analysis.FileThunkData, count int, sourceFile string, changes map[string][]byte) []analysis.FileThunkData {
	excess := len(files) + count - ws.maxThunkFiles
	if ws.maxThunkFiles == 0 || count == 0 || excess <= 0 {
		return files
	}
	var spare []string
	for _, f := range files {
		path := filepath.Clean(f.AbsPath)
		_, changed := changes[path]
		_, replaced := ws.shown[path]
		if !changed && !replaced || f.AbsPath == sourceFile {
			spare = append(spare, path)
		}
	}
	kept := evictLRU(spare, sourceFile, excess, ws.lastUsed)
	return slices.DeleteFunc(files, func(f analysis.FileThunkData) bool {
		path := filepath.Clean(f.AbsPath)
		return slices.Contains(spare, path) && !slices.Contains(kept, path)
	})
}

// reloaded records that the app now shows what p describes.
func (ws *watchState) reloaded(p *reloadPlan) {
	ws.target = p.target
	if p.added > 0 {
		ws.incrementalCount++
	}
	for _, path := range p.target.paths() {
		delete(ws.shown, path)
		touchTrackedFile(ws, path)
	}
	maps.Copy(ws.shown, p.changes)
}

// acceptUnbuiltCode makes the code in ws.seen the one that later edits are compared with,
// although the running app was built from an older one.
func (ws *watchState) acceptUnbuiltCode(flagsModule string) {
	for _, path := range ws.sources(ws.target) {
		ws.built.set(path, ws.seen.content(path))
		delete(ws.shown, path)
	}

	var mapped, kept []analysis.FileThunkData
	for i, old := range ws.target.files {
		file, err := analysis.DependencyFile(old.AbsPath, ws.indexCache.Get(), flagsModule)
		if err != nil {
			slog.Warn("Cannot parse source file", "path", old.AbsPath, "err", err)
			continue
		}
		// The compiler may have rejected the other members when the thunk was first compiled.
		file = file.RestrictToNamesIn(old)
		ws.target.files[i] = file.Restrict(file.Members())
		mapped, kept = append(mapped, file), append(kept, ws.target.files[i])
	}
	reportExcluded(mapped, kept)
}

// otherFilesChanged reports whether Swift files of the project that the preview does not depend on
// have changed since the app was built. The preview may have started to use them.
func (ws *watchState) otherFilesChanged(ctx context.Context, sources SourceLister, root string) bool {
	dependencies := make(map[string]bool)
	for _, path := range ws.sources(ws.target) {
		dependencies[resolveSymlinks(path)] = true
	}
	return slices.ContainsFunc(projectFiles(ctx, sources, root), func(path string) bool {
		path = filepath.Clean(path)
		modified := modTime(path)
		if modified.Before(ws.built.appBuilt) || dependencies[resolveSymlinks(path)] {
			return false
		}
		return modified.Before(ws.built.start) || ws.built.changed(path) && !ws.builds.generated(path)
	})
}

// resolveSymlinks returns path unchanged if the file does not exist.
func resolveSymlinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// trackedSet returns the clean paths of the files that the thunk replaces.
func (ws *watchState) trackedSet() map[string]bool {
	set := make(map[string]bool, len(ws.target.files))
	for _, path := range ws.target.paths() {
		set[path] = true
	}
	return set
}
