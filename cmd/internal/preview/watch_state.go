package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// watchState is what a livePreview knows about the code in its app and the preview to show.
type watchState struct {
	reloadCounter   int
	thunkDylib      string // matches the installed app: what it runs, or has to be launched with
	previewSelector string
	previewIndex    int               // current 0-based preview index
	previewTitles   []string          // of all #Preview blocks, "" for one without a title
	indexCache      *sharedIndexCache // shared Index Store cache (nil = fallback to parser)

	// target is the current preview with the members that the thunk replaces. All other code needs
	// a rebuild to change. The members were found with the Index Store of the last build, which no
	// longer describes the files once they are edited. From then on their positions identify them
	// (see analysis.Member).
	target *previewTarget

	// built is the code that the running app was built from.
	built *baseline
	// unbuilt holds the files for which built has code that the app lacks (see acceptUnbuiltCode), by clean
	// path, with what the app was really built from.
	unbuilt map[string]builtFile
	// mustRestart is true when earlier thunks may have replaced members that the next one does not. Only a restart
	// of the app brings back the code that it was built from.
	mustRestart bool
	// buildErr is why the last build has failed, if one has since then. It can have replaced modules
	// that thunks are compiled against.
	buildErr error
	// previewFailed is true when the app does not show the current preview, for example because it
	// crashed. The cause may be outside of the source, so saving any file tries again.
	previewFailed bool
	// previewErr is why the app last failed to show a preview. Unlike previewFailed, it does not count
	// a preview that axe has yet to compile.
	previewErr error
	// previewMissing is true when the thunk of the app was compiled for another preview.
	previewMissing bool
	// shown holds the code of the files that hot reload has changed in the app, by clean path. It
	// is nil when that is not known, for example because the app has only some of the current code.
	shown map[string][]byte
	// seen is the code that the loop last tried to show, which the app lacks after an error.
	seen *baseline
	// failure is why the code does not compile, as serve clients were told last, or nil.
	failure error
	// failedUnedited is true when that was a build while the app showed the current code, because the user has
	// asked for it or because of files that are no dependencies. Undoing an edit does not end such a failure.
	failedUnedited bool

	builds *buildLog

	maxThunkFiles    int // max tracked files for incremental thunk (0 = unlimited)
	preThunkDepth    int // initial thunk generation depth
	incrementalCount int // consecutive incremental reloads since last rebuild

	// LRU eviction state: usageTick is a monotonic counter incremented on each
	// file touch; lastUsed maps cleaned file paths to their last usage tick.
	usageTick int64
	lastUsed  map[string]int64
}

// newWatchState creates the state for an app that was launched with thunk. previewErr tells why it
// does not show its preview.
func newWatchState(thunk *launchThunk, previewErr error, selector string, indexCache *sharedIndexCache, builds *buildLog, maxThunkFiles, preThunkDepth int) *watchState {
	ws := &watchState{
		reloadCounter: 1, // 0 was used for the initial launch
		failure:       thunk.buildErr,
		indexCache:    indexCache,
		builds:        builds,
		maxThunkFiles: maxThunkFiles,
		preThunkDepth: preThunkDepth,
	}
	ws.runs(thunk.dylibPath, previewErr)
	if thunk.buildErr != nil {
		ws.replaceApp(&baseline{})
		ws.buildErr = thunk.buildErr // the app is from the build before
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
	ws.unbuilt = make(map[string]builtFile)
	ws.buildErr = nil
	ws.shown = make(map[string][]byte)
	if ws.previewFailed {
		ws.seen = code // the same code would fail again
	} else {
		ws.seen = &baseline{} // what has changed during the build is still to be shown
	}
}

// runs records that the app runs a thunk for the current preview. previewErr tells why it does not
// show it.
func (ws *watchState) runs(dylibPath string, previewErr error) {
	ws.thunkDylib = dylibPath
	ws.previewFailed, ws.previewErr = previewErr != nil, previewErr
	ws.previewMissing = false
}

// choosePreview changes the preview to show. The app shows the one before until a thunk for the new
// one has been compiled, also after a relaunch.
func (ws *watchState) choosePreview(index int) {
	ws.previewIndex = index
	ws.previewSelector = strconv.Itoa(index)
	ws.previewFailed = true
	ws.previewMissing = true
}

// updatePreviews re-parses the #Preview blocks of the source file, because an edit can have added,
// moved or removed some. A title that is gone stays selected, as it can be back after the next save.
// Until then, compiling the thunk reports it.
func (ws *watchState) updatePreviews() {
	blocks, err := analysis.PreviewBlocks(ws.target.sourceFile)
	if err != nil {
		return
	}
	ws.previewTitles = titles(blocks)
	if len(blocks) == 0 {
		return
	}
	if i, err := analysis.PreviewIndex(blocks, ws.previewSelector); err == nil {
		ws.previewIndex = i
	} else if ws.previewSelector == strconv.Itoa(ws.previewIndex) { // it was chosen by its index
		ws.choosePreview(0)
	}
}

func titles(blocks []analysis.PreviewBlock) []string {
	all := make([]string, len(blocks))
	for i, b := range blocks {
		all[i] = b.Title
	}
	return all
}

// adopt records that the app now runs a thunk for target.
func (ws *watchState) adopt(target *previewTarget, selector string) {
	sources := ws.sources(target)
	ws.builds.preview(target.sourceFile, sources)
	for _, path := range sources {
		ws.built.content(path) // remembers it, before the file can change
	}
	for _, path := range target.paths() {
		if !ws.built.matches(path, target.code.content(path)) {
			ws.shown[path] = nil
		}
	}
	for _, path := range slices.Sorted(slices.Values(target.code.paths())) {
		if !ws.built.changed(path) {
			analysis.WarnAboutUnread(path)
		}
	}
	ws.loseMembers()
	ws.previewSelector, ws.previewIndex, ws.previewTitles = selector, 0, nil
	if blocks, err := analysis.PreviewBlocks(target.sourceFile); err == nil {
		ws.previewTitles = titles(blocks)
		if i, err := analysis.PreviewIndex(blocks, selector); err == nil {
			ws.previewIndex = i
		} else if i, err := strconv.Atoi(selector); err == nil {
			ws.previewIndex = i // was just edited away, which updatePreviews notices
		}
	}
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
	paths := target.sources()
	if target.depGraph == nil {
		// Any file may be a dependency. Those that were reported as changed are in built.
		paths = append(paths, ws.built.paths()...)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// knownFiles returns the clean paths of the files that matter for target or did for earlier ones.
func (ws *watchState) knownFiles(target *previewTarget) []string {
	paths := ws.sources(target)
	for _, b := range []*baseline{ws.built, ws.seen} {
		paths = append(paths, b.paths()...)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// readCode reads the current code of target.
func (ws *watchState) readCode(target *previewTarget) *baseline {
	return ws.builds.readCode(ws.knownFiles(target))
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

// reportGenerated tells the user which changes during the build of code are ignored.
func (ws *watchState) reportGenerated(code *baseline) {
	for _, path := range slices.Sorted(slices.Values(code.paths())) {
		if code.changed(path) && ws.builds.generated(path) {
			fmt.Fprintf(os.Stderr, "\n%s changed during at least %d builds in a row, so it seems to be generated. "+
				"If you edited it, save it again to rebuild.\n", path, generatedAfter)
		}
	}
}

func (ws *watchState) upToDate() bool {
	return !ws.previewFailed && !ws.mustRestart && !slices.ContainsFunc(ws.sources(ws.target), ws.outdated)
}

// relevantChanges returns the paths of those changes that the loop has to react to.
func (ws *watchState) relevantChanges(changes []watch.Change) []string {
	paths := make([]string, len(changes))
	for i, change := range changes {
		paths[i] = change.Path
		ws.built.noteMoved(change)
		ws.seen.noteMoved(change)
		if ws.target.depGraph == nil {
			ws.built.content(change.Path) // makes it one of the sources
		}
	}
	if ws.upToDate() {
		slog.Debug("Ignoring file changes that do not affect the preview", "paths", paths)
		return nil
	}
	// The app lacks changes, so the cause may be in any file. Saving a file is enough to try
	// again, but builds write files too, and reacting to those would never end.
	return slices.DeleteFunc(paths, func(path string) bool {
		return !ws.builds.savedSinceBuild(path) && !ws.changedSinceSeen(path)
	})
}

// noticeChanges does what relevantChanges does without a dependency graph, for changes that the watcher has yet to
// report: it makes those of the given files sources of the preview that have changed, and those that were deleted. It
// returns whether there are any. Those that a build generates are among them until a few builds in a row have changed
// them.
func (ws *watchState) noticeChanges(files []string) bool {
	known := ws.built.paths()
	found := false
	for _, path := range files {
		path = filepath.Clean(path)
		if !slices.Contains(known, path) && !modTime(path).Before(ws.built.start) && !ws.builds.generated(path) {
			ws.built.content(path)
			found = true
		}
	}
	for _, path := range ws.built.deleted() {
		if !slices.Contains(known, path) {
			ws.built.content(path)
			ws.seen.set(path, nil) // it may have been read after that, but nothing has been tried
			found = true
		}
	}
	return found
}

func (ws *watchState) changedSinceSeen(path string) bool {
	return ws.seen.changed(path) && !ws.builds.generated(path)
}

// missedChanges returns the files that have changed since the loop last tried to show them. The
// watcher drops events while the loop is busy.
func (ws *watchState) missedChanges() []string {
	code := ws.readCode(ws.target) // before the comparison, or an edit in between would pass for shown
	if ws.target.depGraph == nil {
		ws.noticeChanges(nil) // code no longer has the files that were deleted
	}
	if ws.upToDate() {
		if !ws.failedUnedited {
			ws.seen = code
		}
		return nil
	}
	return ws.changesSinceTry()
}

// changesSinceTry is missedChanges for a preview that is not up to date.
func (ws *watchState) changesSinceTry() []string {
	return slices.DeleteFunc(ws.knownFiles(ws.target), func(path string) bool { return !ws.changedSinceSeen(path) })
}

// changedSinceTry reports whether files that the preview depends on, or any of the given ones, have changed
// since the loop last tried to show them, or others were deleted, so that another try can have a better result.
func (ws *watchState) changedSinceTry(files []string) bool {
	if len(ws.changesSinceTry()) > 0 || slices.ContainsFunc(ws.seen.deleted(), ws.changedSinceSeen) {
		return true
	}
	return slices.ContainsFunc(files, func(path string) bool {
		path = filepath.Clean(path)
		return !modTime(path).Before(ws.seen.start) && ws.changedSinceSeen(path)
	})
}

// reloadPlan is what hot reload can do to show the current code of a preview.
type reloadPlan struct {
	target *previewTarget // that the app has afterwards
	// files are those that the thunk replaces, with their current code.
	files   []analysis.FileThunkData
	added   int               // number of files that the last thunk did not replace
	changes map[string][]byte // additions to watchState.shown

	// missing is a change that only a rebuild can bring in. files leaves it out.
	missing error
	// wrongModule is an error if thunks would be compiled for another memory layout than that of the
	// running app. files must not be shown then.
	wrongModule error
	// rejected holds the clean paths of the files with such changes.
	rejected []string
	// needsRebuild is set if other changes were given up, which the user has to know.
	needsRebuild bool
}

// plan finds out how to show the preview of target with the given code, which has just been read.
// Unless the plan is wanted even with changes missing, it is only complete without any.
func (ws *watchState) plan(job thunkJob, target *previewTarget, code *baseline, evenIfMissing bool) *reloadPlan {
	next := *target
	next.files = nil
	p := &reloadPlan{target: &next, changes: make(map[string][]byte)}
	p.wrongModule = ws.findWrongModule(job, target)
	p.missing = p.wrongModule
	reject := func(path string, err error) {
		if !ws.builds.generated(path) {
			p.missing = err
			p.rejected = append(p.rejected, path)
		}
	}

	tracked := target.paths()
	var changed []string // that the last thunk did not replace
	for _, path := range ws.sources(target) {
		content := code.content(path)
		_, replaced := ws.shown[path]
		if !slices.Contains(tracked, path) && (replaced || !ws.built.matches(path, content)) && !ws.builds.generated(path) {
			changed = append(changed, path)
		}
	}
	// Checked before parsing, which would block the loop after a large change like a checkout.
	if ws.maxThunkFiles > 0 && len(changed) >= ws.maxThunkFiles {
		p.missing = errors.New("too many files have changed since the last build")
	}

	for _, file := range target.files {
		if p.missing != nil && !evenIfMissing {
			return p
		}
		path := filepath.Clean(file.AbsPath)
		content := code.content(path)
		current, err := file.Update()
		if err == nil {
			err = ws.built.differsOnlyIn(file.Positions(), path, content)
		}
		if err != nil {
			reject(path, err)
			next.files = append(next.files, file) // for when the change is undone
			if file.AbsPath == target.sourceFile {
				p.files = append(p.files, file.Restrict(nil)) // for its #Preview
				p.changes[path] = nil
			}
			continue
		}
		p.files = append(p.files, current)
		if !ws.built.matches(path, content) {
			p.changes[path] = content
		}
	}

	var added []analysis.FileThunkData
	for _, path := range changed {
		if p.missing != nil && !evenIfMissing {
			return p
		}
		content := code.content(path)
		_, replaced := ws.shown[path]
		file, err := analysis.DependencyFile(path, job.cache, job.bs.SwiftFlagsModule)
		if err == nil {
			err = ws.built.differsOnlyIn(file.Positions(), path, content)
		}
		if err != nil {
			reject(path, err)
			continue
		}
		p.changes[path] = content
		if len(file.Types) > 0 && (replaced || ws.built.differsOnlyIn(nil, path, content) != nil) {
			// The ambiguous members have not changed since the build, or there would be an error.
			added = append(added, file.Restrict(file.Positions()))
		}
	}

	p.files = append(ws.makeRoom(p.files, len(added), target.sourceFile, p.changes), added...)
	if p.added = len(added); p.added > 0 && ws.maxThunkFiles > 0 && len(p.files) > ws.maxThunkFiles {
		p.missing = errors.New("too many files have changed since the last build")
	}
	for _, file := range p.files {
		if !slices.ContainsFunc(next.files, func(f analysis.FileThunkData) bool { return f.AbsPath == file.AbsPath }) {
			next.files = append(next.files, file)
		}
	}
	return p
}

// unreplacedMembers returns the positions of the members of the file at path (see analysis.Member)
// whose current code the app was built from. No thunk has replaced them, so the app shows that code.
func (ws *watchState) unreplacedMembers(path string) map[int]bool {
	path = filepath.Clean(path)
	if _, replaced := ws.shown[path]; replaced {
		return nil
	}
	if _, lacks := ws.unbuilt[path]; lacks {
		return nil
	}
	return ws.built.sameMembers(path)
}

// findWrongModule returns an error if a module that target depends on was compiled from code with
// another memory layout than the running app has. Builds that failed or that another stream started
// leave such modules behind.
func (ws *watchState) findWrongModule(job thunkJob, target *previewTarget) error {
	compiled := make(map[string]*baseline) // by module
	for _, path := range ws.sources(target) {
		module := moduleNameForSource(path, job.bs.ModuleName, job.cache)
		code, ok := compiled[module]
		if !ok {
			code = ws.builds.compiled(moduleWriteTime(job.bs, module))
			compiled[module] = code
		}
		if code != nil && code != ws.built && !ws.built.sameLayout(code, path) {
			return fmt.Errorf("the module %s does not fit the running app because of %s", module, path)
		}
	}
	return nil
}

// savedDuringBuild reports whether files of the thunk were saved during the last build. Those of
// their members that thunks cannot replace are then still to be found.
func (ws *watchState) savedDuringBuild() bool {
	return slices.ContainsFunc(ws.target.paths(), func(path string) bool {
		shown, ok := ws.shown[path]
		return ok && shown == nil
	})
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
	for path := range ws.shown {
		ws.shown[path] = nil // an earlier thunk brought it in, which is gone once the app restarts
	}
	for _, file := range p.files {
		path := filepath.Clean(file.AbsPath)
		delete(ws.shown, path)
		touchTrackedFile(ws, path)
	}
	maps.Copy(ws.shown, p.changes)
}

// acceptUnbuiltCode makes code the one that later edits of the files at paths are compared with,
// although the running app was built from an older one. Files that hot reload can show again, because
// the user has undone edits, are compared with the code of the app instead. Thunks still replace some of it, so
// upToDate is false then.
func (ws *watchState) acceptUnbuiltCode(paths []string, code *baseline, flagsModule string) {
	var mapped, kept []analysis.FileThunkData
	for _, path := range paths {
		i := slices.Index(ws.target.paths(), path) // -1 if thunks do not replace the file now
		original, lacks := ws.unbuilt[path]
		if lacks && ws.restore(path, original, code.content(path), flagsModule) {
			ws.shown[path] = nil
			if original.hasLostMembers || i < 0 {
				delete(ws.shown, path)
				ws.mustRestart = true
			}
			delete(ws.unbuilt, path)
			continue
		}
		if !lacks {
			original.content = ws.built.content(path)
			if i >= 0 {
				file := ws.target.files[i]
				original.members = &file
			}
		}
		ws.built.set(path, code.content(path))
		delete(ws.shown, path)
		if i >= 0 {
			old := ws.target.files[i]
			if file, err := analysis.DependencyFile(old.AbsPath, ws.indexCache.Get(), flagsModule); err != nil {
				slog.Warn("Cannot parse source file", "path", old.AbsPath, "err", err)
			} else {
				// The compiler may have rejected the other members when the thunk was first compiled.
				file = file.RestrictToNamesIn(old)
				ws.target.files[i] = file.Restrict(file.Positions())
				mapped, kept = append(mapped, file), append(kept, ws.target.files[i])
				if len(ws.target.files[i].Positions()) < len(old.Positions()) {
					original.hasLostMembers = true
				}
			}
		}
		ws.unbuilt[path] = original
	}
	reportExcluded(mapped, kept)
}

// builtFile is a file as it was when the app was built.
type builtFile struct {
	content []byte // nil if not known
	// members are those that thunks could replace before the first edit that needs a rebuild, or nil if the
	// preview has not tracked the file then.
	members *analysis.FileThunkData
	// hasLostMembers is true if thunks may have replaced members since then that they no longer replace.
	hasLostMembers bool
}

// loseMembers records that thunks for an earlier target may have replaced other members than those for this one.
func (ws *watchState) loseMembers() {
	for path, original := range ws.unbuilt {
		original.hasLostMembers = true
		ws.unbuilt[path] = original
	}
}

// restore compares later edits of the file at path with original again, if hot reload can get from there to
// content, the current code. If not, it changes nothing and returns false.
func (ws *watchState) restore(path string, original builtFile, content []byte, flagsModule string) bool {
	if original.content == nil {
		return false
	}
	var candidates []analysis.FileThunkData
	if original.members != nil {
		candidates = append(candidates, *original.members)
	}
	// Otherwise, or if the members were those of an edited file, the Index Store tells what is in the app.
	if file, err := analysis.DependencyFile(path, ws.indexCache.Get(), flagsModule); err == nil {
		candidates = append(candidates, file.Restrict(file.Positions()))
	}
	code := &baseline{}
	code.set(path, original.content)
	for _, file := range candidates {
		if _, err := file.Update(); err != nil || code.differsOnlyIn(file.Positions(), path, content) != nil {
			continue
		}
		ws.built.set(path, original.content)
		if i := slices.Index(ws.target.paths(), path); i >= 0 {
			ws.target.files[i] = file
		}
		return true
	}
	return false
}

// mayUseOtherFiles reports whether the preview may use files that are not among its sources, because hot reload
// has changed it since the build that told them.
func (ws *watchState) mayUseOtherFiles() bool {
	return slices.ContainsFunc(ws.sources(ws.target), func(path string) bool {
		_, replaced := ws.shown[path]
		return replaced
	})
}

// noticeUndone looks for files that the preview may use although they are no sources of it, and whose code is that of
// the app again. The app has to restart for those that thunks have replaced. It returns whether there are any.
func (ws *watchState) noticeUndone(flagsModule string) bool {
	if !ws.mayUseOtherFiles() {
		return false
	}
	found := false
	for _, path := range ws.replacedElsewhere() {
		if _, lacks := ws.unbuilt[path]; !lacks && ws.built.matches(path, readSource(path)) {
			delete(ws.shown, path)
			ws.mustRestart, found = true, true
		}
	}
	sources := ws.sources(ws.target)
	var paths []string
	for path, original := range ws.unbuilt {
		if !slices.Contains(sources, path) && original.content != nil && bytes.Equal(original.content, readSource(path)) {
			paths = append(paths, path)
		}
	}
	before := len(ws.unbuilt)
	ws.acceptUnbuiltCode(paths, readBaseline(paths), flagsModule)
	return found || len(ws.unbuilt) < before
}

// lacksUnbuiltCode reports whether the app lacks code that the preview uses or may use, and that only a build can
// bring in.
func (ws *watchState) lacksUnbuiltCode() bool {
	if len(ws.unbuilt) > 0 && ws.mayUseOtherFiles() {
		return true
	}
	return slices.ContainsFunc(ws.sources(ws.target), func(path string) bool {
		_, lacks := ws.unbuilt[path]
		return lacks
	})
}

// replacedElsewhere returns the paths of files that are no sources of the preview, that thunks for an earlier one have
// replaced, and that the app shows other code of than they have now.
func (ws *watchState) replacedElsewhere() []string {
	sources := ws.sources(ws.target)
	return slices.DeleteFunc(slices.Collect(maps.Keys(ws.shown)), func(path string) bool {
		return slices.Contains(sources, path) || !ws.outdated(path)
	})
}

// otherFilesChanged reports whether Swift files of the project that the preview does not depend on
// have changed since the app was built. The preview may have started to use them.
func (ws *watchState) otherFilesChanged(ctx context.Context, sources SourceLister, root string) bool {
	dependencies := make(map[string]bool)
	for _, path := range ws.sources(ws.target) {
		dependencies[resolveSymlinks(path)] = true
	}
	isOther := func(path string) bool { return !dependencies[resolveSymlinks(path)] }
	if slices.ContainsFunc(ws.built.deleted(), isOther) {
		return true
	}
	return slices.ContainsFunc(projectFiles(ctx, sources, root), func(path string) bool {
		path = filepath.Clean(path)
		if ws.built.hasMoved(path) {
			return true
		}
		modified := modTime(path)
		if modified.Before(ws.built.appBuilt) || !isOther(path) {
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
