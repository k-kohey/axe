package preview

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/watch"
)

// baseline is the code of source files at one point in time, usually the start of a build. The
// zero value knows no file.
type baseline struct {
	// start is that point in time. The content of files that were modified later, and not read
	// before, is not known.
	start time.Time
	// appBuilt is the same, except for an app described by build info. The files that the preview
	// depends on are assumed to match it, but it may lack other files that were modified later.
	appBuilt time.Time
	// compiled is true for the code of a build, which used all files as they were at start.
	compiled bool
	// listed holds the clean paths of the Swift files of the project at start, or none if that is not known.
	listed []string

	mu sync.Mutex // of the fields below, because streams share the code of builds (see buildLog)
	// files holds the content of the files that were asked for, by clean path. It is nil when it
	// is not known.
	files     map[string][]byte
	snapshots map[string]analysis.Snapshot // of files, taken when needed
}

// readBaseline reads the given files as they are now.
func readBaseline(paths []string) *baseline {
	now := time.Now()
	b := &baseline{start: now, appBuilt: now, files: make(map[string][]byte, len(paths))}
	for _, path := range paths {
		path = filepath.Clean(path)
		b.files[path] = readSource(path)
	}
	return b
}

// readSource returns the content of a source file. A file that does not exist, like those that
// the Index Store remembers from earlier builds, has the same code as an empty one.
func readSource(path string) []byte {
	content, err := os.ReadFile(path)
	if err != nil {
		slog.Debug("Cannot read source file", "path", path, "err", err)
		return []byte{}
	}
	return content
}

// modTime returns the zero time for files that do not exist.
func modTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// content returns the content of the file at path that b stands for, or nil if it is not known.
func (b *baseline) content(path string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if content, ok := b.files[path]; ok {
		return content
	}
	content := readSource(path)
	// Checked after reading, so that the content cannot be newer. A file that b had may be deleted by now.
	if modified := modTime(path); !modified.Before(b.start) || modified.IsZero() && slices.Contains(b.listed, path) {
		content = nil
	}
	b.store(path, content)
	return content
}

func (b *baseline) set(path string, content []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store(path, content)
}

func (b *baseline) store(path string, content []byte) {
	if b.files == nil {
		b.files = make(map[string][]byte)
	}
	b.files[path] = content
	delete(b.snapshots, path)
}

// noteMoved records that the changed file may not have existed yet if it looks older than b. Files
// that are moved keep their modification time, so content would take this one for old code.
func (b *baseline) noteMoved(change watch.Change) {
	if b.compiled && change.At.Before(b.start) {
		return // b has the change, and it was only received late
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	modified := modTime(change.Path)
	if _, known := b.files[change.Path]; !known && !modified.IsZero() && modified.Before(b.start) {
		b.store(change.Path, nil)
	}
}

// hasMoved reports whether the file at path looks older than b, but may not have existed yet.
func (b *baseline) hasMoved(path string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	content, known := b.files[path]
	return known && content == nil && modTime(path).Before(b.start)
}

// deleted returns the files that the project no longer has.
func (b *baseline) deleted() []string {
	return slices.DeleteFunc(slices.Clone(b.listed), func(path string) bool { return !modTime(path).IsZero() })
}

// paths returns the files that b was asked for.
func (b *baseline) paths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Collect(maps.Keys(b.files))
}

// snapshot returns an error if the content of the file at path is not known.
func (b *baseline) snapshot(path string) (analysis.Snapshot, error) {
	content := b.content(path)
	if content == nil {
		return analysis.Snapshot{}, fmt.Errorf("%s may have changed since the build started", path)
	}
	b.mu.Lock()
	snapshot, ok := b.snapshots[path]
	b.mu.Unlock()
	if ok {
		return snapshot, nil
	}
	snapshot, err := analysis.SnapshotOf(content)
	if err != nil {
		return analysis.Snapshot{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.snapshots == nil {
		b.snapshots = make(map[string]analysis.Snapshot)
	}
	b.snapshots[path] = snapshot
	return snapshot, nil
}

// matches reports whether content is known to be that of the file at path.
func (b *baseline) matches(path string, content []byte) bool {
	known := b.content(path)
	return known != nil && bytes.Equal(known, content)
}

// changed reports whether the file at path may have other content now.
func (b *baseline) changed(path string) bool {
	return !b.matches(path, readSource(path))
}

// differsOnlyIn returns an error unless the file at path, which has the given content now, is the
// same as in b apart from #Preview bodies and the bodies of the members at the given positions (see
// analysis.Member).
func (b *baseline) differsOnlyIn(positions map[int]bool, path string, content []byte) error {
	if b.matches(path, content) {
		return nil
	}
	before, err := b.snapshot(path)
	if err != nil {
		return err
	}
	now, err := analysis.TakeSnapshot(path)
	if err != nil {
		return err
	}
	if !now.DiffersOnlyIn(positions, before) {
		return fmt.Errorf("%s has changed in more than the bodies that hot reload replaces", path)
	}
	return nil
}

// sameMembers returns the positions of the members of the file at path (see analysis.Member) that
// have the same code in b as now.
func (b *baseline) sameMembers(path string) map[int]bool {
	before, err := b.snapshot(path)
	if err != nil {
		return nil
	}
	now, err := analysis.TakeSnapshot(path)
	if err != nil {
		return nil
	}
	return now.SameBodies(before)
}

// sameLayout reports whether the types in the file at path are known to have the same memory layout
// in b and other, which is the case if only bodies differ.
func (b *baseline) sameLayout(other *baseline, path string) bool {
	if content := other.content(path); content != nil && b.matches(path, content) {
		return true
	}
	mine, err := b.snapshot(path)
	if err != nil {
		return false
	}
	theirs, err := other.snapshot(path)
	return err == nil && mine.DiffersOnlyInBodies(theirs)
}

// generatedAfter is the number of builds in a row that have to change a file for it to count as
// generated. An edit while a build is running looks the same, so it must not be too small.
const generatedAfter = 3

// buildLog knows what builds have done to the files that streams work with. Streams that share a
// build directory have to share its log, because each of them also sees what the builds of the
// others write.
//
// It tells the files that builds generate from those that the user edits. Reacting to the former
// with a rebuild would write them again, forever. An edit that is undone while the same build is
// still running goes unnoticed.
//
// It also knows which code the app and the modules in the build directory were built from, so all
// builds of this process have to be recorded in it. Those of others only show in the time at which
// the app was written.
type buildLog struct {
	// swiftFiles lists the Swift files of the project. It is nil if nobody asks whether files were deleted.
	swiftFiles func() []string

	mu       sync.Mutex
	previews map[string][]string // dependencies of the files that streams have previewed, by clean path

	running *baseline              // code of the build that is running, if any
	count   int                    // number of finished builds
	end     time.Time              // of the last one
	changes map[string]buildChange // by clean path

	succeeded   *baseline   // code of the last successful build
	succeededAt time.Time   // end of that build
	failed      []*baseline // code of the builds since then
}

// buildChange records that a file changed during consecutive builds.
type buildChange struct {
	builds int // how many
	last   int // buildLog.count after the last of them
}

// loggedBuild is a build that records in log which files change while it is running.
type loggedBuild struct {
	BuildRunner
	log  *buildLog
	code *baseline // read again when the build starts, which can take until another one has finished
}

// runner returns a BuildRunner that records the builds of br.
func (l *buildLog) runner(br BuildRunner) BuildRunner {
	return &loggedBuild{BuildRunner: br, log: l, code: &baseline{}}
}

func (b *loggedBuild) Build(ctx context.Context, args []string) ([]byte, error) {
	b.code = b.log.begin(b.code)
	output, err := b.BuildRunner.Build(ctx, args)
	b.log.finish(b.code, err)
	return output, err
}

// preview records that a stream previews the file at path, which depends on others.
func (l *buildLog) preview(path string, dependencies []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.depend(path, dependencies)
}

// expect records that a stream is going to preview the file at path, before its dependencies are
// known. An edit of the file during the next build can then be hot-reloaded.
func (l *buildLog) expect(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, known := l.previews[filepath.Clean(path)]; !known {
		l.depend(path, []string{path})
	}
}

func (l *buildLog) depend(path string, dependencies []string) {
	if l.previews == nil {
		l.previews = make(map[string][]string)
	}
	l.previews[filepath.Clean(path)] = dependencies
}

// begin returns the current code of the files in code, of those that builds have changed and of
// those that any stream depends on.
func (l *buildLog) begin(code *baseline) *baseline {
	l.mu.Lock()
	defer l.mu.Unlock()
	for path := range l.changes {
		if modTime(path).After(l.end) {
			l.changes[path] = buildChange{} // who saves a file between builds also does so during them
		}
	}
	paths := slices.AppendSeq(code.paths(), maps.Keys(l.changes))
	for _, dependencies := range l.previews {
		paths = append(paths, dependencies...)
	}
	slices.Sort(paths)
	l.running = l.readCode(slices.Compact(paths))
	l.running.compiled = true
	return l.running
}

// readCode reads the given files as they are now, and which files the project has.
func (l *buildLog) readCode(paths []string) *baseline {
	code := readBaseline(paths)
	code.listed = l.existingFiles()
	return code
}

// existingFiles returns the clean paths of the Swift files of the project. Git also lists those that were deleted.
func (l *buildLog) existingFiles() []string {
	if l.swiftFiles == nil {
		return nil
	}
	var paths []string
	for _, path := range l.swiftFiles() {
		if !modTime(path).IsZero() {
			paths = append(paths, filepath.Clean(path))
		}
	}
	return paths
}

// finish records the end of the build of code, which returned err.
func (l *buildLog) finish(code *baseline, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running = nil
	l.count++
	l.end = time.Now()
	if err == nil {
		l.succeeded, l.succeededAt, l.failed = code, l.end, nil
	} else {
		l.failed = append(l.failed, code)
	}
	for _, path := range code.paths() {
		if !code.changed(path) {
			continue
		}
		builds := 1
		if previous := l.changes[path]; previous.last == l.count-1 {
			builds += previous.builds
		}
		if l.changes == nil {
			l.changes = make(map[string]buildChange)
		}
		l.changes[path] = buildChange{builds: builds, last: l.count}
	}
}

// appCode returns the code that the app in the build directory was built from, which was last
// changed at written (zero = there is none).
//
// A build that is running may still replace the app before the stream installs it. That is only
// noticed for the files that the stream depends on, because they are compared with the source. For
// others it would take an edit that is undone after that build, and then a switch to such a file.
func (l *buildLog) appCode(written time.Time) *baseline {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.succeeded != nil && !written.IsZero() && !written.After(l.succeededAt) {
		return l.succeeded
	}
	// An earlier session or another process has built the app, unless a build without success has
	// changed it. Nothing tells which files that build has compiled, so only the code from before the
	// last successful one is certain.
	start := written
	first := l.running
	if len(l.failed) > 0 {
		first = l.failed[0]
	}
	if first != nil && first.start.Before(written) {
		start = first.start
		if l.succeeded != nil {
			start = l.succeeded.start
		}
	}
	// Files that were deleted since that build but before this moment go unnoticed.
	return &baseline{start: start, appBuilt: start, listed: l.existingFiles()}
}

// compiled returns the code that a module was compiled from. A successful build brings all modules up
// to date, but a failed one only some of them, so written is needed, the time when the module was
// last written (zero = unknown). The result is nil if no build in the log has compiled the module.
// It is not noticed if another process has compiled it since, which can cost a rebuild.
func (l *buildLog) compiled(written time.Time) *baseline {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, code := range slices.Backward(l.failed) {
		if written.IsZero() || written.After(code.start) {
			return code
		}
	}
	return l.succeeded
}

// generated reports whether the file at path has its current content from a build that generates it.
//
// Nobody previews a file that builds generate, so a change of a previewed one counts as an edit. The
// price is that rebuilding does not end if every build writes new code to such a file.
func (l *buildLog) generated(path string) bool {
	l.mu.Lock()
	change, count := l.changes[path], l.count
	_, previewed := l.previews[path]
	l.mu.Unlock()
	return !previewed && change.builds >= generatedAfter && change.last == count && !l.savedSinceBuild(path)
}

// savedSinceBuild reports whether the file at path was saved after the last build. While one is
// running, it returns false, because the build may have written the file.
func (l *buildLog) savedSinceBuild(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running == nil && modTime(path).After(l.end)
}

// appBuildTime returns when the app in the build directory was last changed by a build, or the zero
// time if there is none.
//
// Code that was saved while that build was running may have come too late for the compiler. For
// builds of this session, buildLog knows when they started. For those of earlier sessions and other
// processes nothing does, so such an edit passes for the code of the app until the file is saved
// again. Recording the start next to the app would not be enough: what the build itself generates
// is saved in the same time, and every session would have to build the app once more.
func appBuildTime(bs *build.Settings, dirs previewDirs) time.Time {
	app := build.FindAppBundle(bs, dirs.ProjectDirs)
	if app == "" {
		return time.Time{}
	}
	return newestEntry(app)
}

// moduleWriteTime returns when a module in the build directory was last written, or the zero time if
// it is not found.
func moduleWriteTime(bs *build.Settings, name string) time.Time {
	module := name + ".swiftmodule"
	written := newestEntry(filepath.Join(bs.BuiltProductsDir, module))
	framework := newestEntry(filepath.Join(bs.BuiltProductsDir, name+".framework", "Modules", module))
	if framework.After(written) {
		return framework
	}
	return written
}

// newestEntry returns when the last modified entry of a directory was modified.
func newestEntry(dir string) time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}
	}
	var newest time.Time
	for _, entry := range entries {
		if modified := modTime(filepath.Join(dir, entry.Name())); modified.After(newest) {
			newest = modified
		}
	}
	return newest
}

// FilesWithPreviews returns the Swift files of the project that a stream can show. It only looks for
// the word, which can also be in a comment, because parsing a whole project takes too long for a menu.
func FilesWithPreviews(ctx context.Context, pc ProjectConfig) []string {
	files := projectFiles(ctx, defaultRunners().sources, pc.ProjectRoot())
	return slices.DeleteFunc(files, func(file string) bool {
		data, err := os.ReadFile(file)
		return err != nil || !bytes.Contains(data, []byte("#Preview"))
	})
}

// BuiltElsewhereAt returns when another build system has built the app last, or the zero time if there is no such app
// or if axe builds it (see ProjectConfig.BuildInfoPath).
func BuiltElsewhereAt(pc ProjectConfig) time.Time {
	if !pc.UsesBuildInfo() {
		return time.Time{}
	}
	app, err := build.BuildInfoApp(pc.BuildInfoPath, pc.ProjectRoot())
	if err != nil {
		slog.Warn("Cannot find the app", "err", err)
		return time.Time{}
	}
	return newestEntry(app)
}

// SavedAt returns when a Swift file of the project was saved last. It ignores dates in the future, which a file can have
// from an archive or from another clock. They would hide the edits of all other files.
func SavedAt(ctx context.Context, pc ProjectConfig) (last time.Time) {
	for _, path := range projectFiles(ctx, defaultRunners().sources, pc.ProjectRoot()) {
		if saved := modTime(path); saved.After(last) && !saved.After(time.Now()) {
			last = saved
		}
	}
	return last
}

// projectFiles returns the Swift files below root.
func projectFiles(ctx context.Context, sources SourceLister, root string) []string {
	files, err := sources.SwiftFiles(ctx, root)
	if err != nil {
		slog.Debug("git ls-files unavailable, falling back to WalkDir", "err", err)
		if files, err = watch.WalkSwiftFiles(root); err != nil {
			slog.Warn("Cannot list the source files of the project", "root", root, "err", err)
		}
	}
	return files
}
