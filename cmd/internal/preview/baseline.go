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
	start time.Time
	// appBuilt is when the app was built. That is before start when the app is reused from an
	// earlier session. The files that the preview depends on are then assumed to match it.
	appBuilt time.Time

	// files holds the content of the files that were asked for, by clean path. It is nil when a
	// file was modified after start and not read before.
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

// content returns the content of the file at path at the start of b, or nil if it is not known.
func (b *baseline) content(path string) []byte {
	if content, ok := b.files[path]; ok {
		return content
	}
	content := readSource(path)
	// Checked after reading, so that the content cannot be newer.
	if b.start.IsZero() || !modTime(path).Before(b.start) {
		content = nil
	}
	b.set(path, content)
	return content
}

func (b *baseline) set(path string, content []byte) {
	if b.files == nil {
		b.files = make(map[string][]byte)
	}
	b.files[path] = content
	delete(b.snapshots, path)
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
// same as in b apart from the bodies of members (Replacement.Member values) and #Preview bodies.
func (b *baseline) differsOnlyIn(members map[int]bool, path string, content []byte) error {
	if b.matches(path, content) {
		return nil
	}
	built := b.content(path)
	if built == nil {
		return fmt.Errorf("%s may have changed since the build started", path)
	}
	before, ok := b.snapshots[path]
	if !ok {
		var err error
		if before, err = analysis.SnapshotOf(built); err != nil {
			return err
		}
		if b.snapshots == nil {
			b.snapshots = make(map[string]analysis.Snapshot)
		}
		b.snapshots[path] = before
	}
	now, err := analysis.TakeSnapshot(path)
	if err != nil {
		return err
	}
	if !now.DiffersOnlyIn(members, before) {
		return fmt.Errorf("%s has changed in more than the bodies that hot reload replaces", path)
	}
	return nil
}

// generatedAfter is the number of builds in a row that have to change a file for it to count as
// generated. An edit while a build is running looks the same, so it must not be too small.
const generatedAfter = 3

// buildLog tells the files that builds generate from those that the user edits. Reacting to the
// former with a rebuild would write them again, forever. An edit that is undone while the same
// build is still running goes unnoticed.
//
// Streams that share a build directory have to share its log, because each of them also sees what
// the builds of the others write.
type buildLog struct {
	mu      sync.Mutex
	running bool
	count   int                    // number of finished builds
	end     time.Time              // of the last one
	changes map[string]buildChange // by clean path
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

func (b *loggedBuild) Build(ctx context.Context, args []string) ([]byte, error) {
	b.code = b.log.begin(b.code)
	defer func() { b.log.finish(b.code) }()
	return b.BuildRunner.Build(ctx, args)
}

// begin returns the current code of the files in code and of those that builds have changed.
func (l *buildLog) begin(code *baseline) *baseline {
	l.mu.Lock()
	defer l.mu.Unlock()
	for path := range l.changes {
		if modTime(path).After(l.end) {
			l.changes[path] = buildChange{} // who saves a file between builds also does so during them
		}
	}
	l.running = true
	return readBaseline(slices.AppendSeq(slices.Collect(maps.Keys(code.files)), maps.Keys(l.changes)))
}

// finish records the end of the build of code.
func (l *buildLog) finish(code *baseline) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running = false
	l.count++
	l.end = time.Now()
	for path := range code.files {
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

// generated reports whether the file at path has its current content from a build that generates it.
func (l *buildLog) generated(path string) bool {
	l.mu.Lock()
	change, count := l.changes[path], l.count
	l.mu.Unlock()
	return change.builds >= generatedAfter && change.last == count && !l.savedSinceBuild(path)
}

// savedSinceBuild reports whether the file at path was saved after the last build. While one is
// running, it returns false, because the build may have written the file.
func (l *buildLog) savedSinceBuild(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.running && modTime(path).After(l.end)
}

// appBuildTime returns when the app in the build directory was last changed by a build.
func appBuildTime(bs *build.Settings, dirs previewDirs) time.Time {
	app, err := resolveAppBundle(bs, dirs)
	if err != nil {
		return time.Time{}
	}
	return newestEntry(app)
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
