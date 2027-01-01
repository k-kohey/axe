package watch

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// SharedWatcher watches the source directories of a project and fans out .swift file
// change events to all registered stream listeners.
// Debounce is the stream's responsibility; the watcher delivers raw events.
type SharedWatcher struct {
	root string
	dirs DirLister

	// watchers hold the directories at an even and an odd depth, see watch. Only the goroutine of
	// loop uses them and the next three fields, once it runs.
	watchers [2]*fsnotify.Watcher
	all      []*fsnotify.Watcher // also those that were in watchers before
	moved    map[string]bool     // directories that were moved away from a path that watchers know
	skipped  map[string]bool     // directories with too many files, of which only those below are watched

	notices chan notice

	mu        sync.Mutex
	listeners map[string]chan<- Change // streamID → fileChangeCh
	cancel    context.CancelFunc
	running   sync.WaitGroup
}

// Change tells that a Swift file was saved, or moved to Path with the content that it had before.
type Change struct {
	Path string
	// At is when the watcher noticed it. Listeners that are busy receive it later.
	At time.Time
}

// notice is an event of SharedWatcher.watchers[watcher].
type notice struct {
	fsnotify.Event
	watcher int
	at      time.Time
}

// noticeBuffer is the number of events that can wait while new directories are examined. More hold
// up fsnotify, but are not lost.
const noticeBuffer = 1000

// maxOtherFiles is the number of files that a new directory without Swift files may have to be
// watched. Each of them takes a file descriptor on macOS, and axe cannot even read the source when
// there are none left. This does not help when a directory is filled after it was created, as cp does:
// fsnotify opens new files by itself, and Remove is no way to stop it (see renewWatchers).
const maxOtherFiles = 1000

// ignoreTimeout limits how long new directories can hold up the events of the others.
const ignoreTimeout = 5 * time.Second

// NewSharedWatcher creates a SharedWatcher that monitors the directories containing
// .swift files under watchRoot, and those that are created later. It uses dl for fast discovery,
// falling back to WalkSwiftDirs for non-git projects.
//
// A directory that exists already and has no .swift file below it stays unwatched until the next
// start, even if it gets one. Each file in a watched directory takes a file descriptor on macOS,
// and directories of assets and test data can have more files than a process may open.
func NewSharedWatcher(ctx context.Context, watchRoot string, dl DirLister) (*SharedWatcher, error) {
	watchDirs, err := dl.SwiftDirs(ctx, watchRoot)
	if err != nil {
		slog.Debug("git ls-files unavailable, falling back to WalkDir", "err", err)
		watchDirs, err = WalkSwiftDirs(watchRoot)
		if err != nil {
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	sw := &SharedWatcher{
		root:      watchRoot,
		dirs:      dl,
		notices:   make(chan notice, noticeBuffer),
		skipped:   make(map[string]bool),
		listeners: make(map[string]chan<- Change),
		cancel:    cancel,
	}
	if err := sw.renewWatchers(ctx); err != nil {
		sw.Close()
		return nil, err
	}
	for _, d := range withParents(watchRoot, watchDirs) {
		if err := sw.watch(d); err != nil {
			slog.Debug("Cannot watch directory", "path", d, "err", err)
		}
	}
	sw.running.Go(func() { sw.loop(ctx) })
	return sw, nil
}

// withParents returns root and everything between it and dirs, which are below it. New directories
// can appear in all of them.
func withParents(root string, dirs []string) []string {
	root = filepath.Clean(root)
	all := []string{root}
	seen := map[string]bool{root: true}
	for _, dir := range dirs {
		for dir = filepath.Clean(dir); !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			all = append(all, dir)
		}
	}
	return all
}

// watch starts to watch dir, if it does not already.
//
// The watcher for dir is never that of its parent: on macOS, fsnotify also watches the
// subdirectories of each directory, but only for their removal. It renews that whenever the parent
// changes, and if this happens while the subdirectory is added to the same watcher, new files in it
// can go unnoticed for good.
func (sw *SharedWatcher) watch(dir string) error {
	return sw.watchers[watcherOf(dir)].Add(dir)
}

func watcherOf(dir string) int {
	return strings.Count(dir, string(filepath.Separator)) % 2
}

// renewWatchers replaces the watchers for directories that are added from now on.
//
// When a directory is moved away, fsnotify keeps watching its files under their old paths, and takes
// those for the ones in a successor at the same path. Its Remove would end that, but must not be
// called while there can be events: it closes files that another thread is waiting for, and now and
// then that call never returns from the kernel of macOS 27. Not even SIGKILL ends the process then.
func (sw *SharedWatcher) renewWatchers(ctx context.Context) error {
	for i := range sw.watchers {
		watcher, err := fsnotify.NewWatcher()
		if err != nil {
			return err
		}
		sw.watchers[i] = watcher
		sw.all = append(sw.all, watcher)
		sw.running.Go(func() { sw.forward(ctx, i, watcher) })
	}
	sw.moved = make(map[string]bool)
	return nil
}

// forward passes on the events of watcher, which is or was sw.watchers[i].
func (sw *SharedWatcher) forward(ctx context.Context, i int, watcher *fsnotify.Watcher) {
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			slog.Warn("Shared watcher error", "err", err)
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			select {
			case sw.notices <- notice{event, i, time.Now()}:
			case <-ctx.Done():
				return
			}
		}
	}
}

// AddListener registers a stream to receive file change paths.
func (sw *SharedWatcher) AddListener(streamID string, ch chan<- Change) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	sw.listeners[streamID] = ch
}

// RemoveListener unregisters a stream.
func (sw *SharedWatcher) RemoveListener(streamID string) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	delete(sw.listeners, streamID)
}

// Close stops the event loop and releases the underlying fsnotify.Watchers. This closes files like
// Remove does (see renewWatchers), but only once, and it has never been seen to hang.
func (sw *SharedWatcher) Close() {
	sw.cancel()
	sw.running.Wait()
	for _, watcher := range sw.all {
		_ = watcher.Close()
	}
}

// loop handles all events that are waiting at once, because looking at new directories one by one
// takes long when there are many.
func (sw *SharedWatcher) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case first := <-sw.notices:
			notices := []notice{first}
			for range len(sw.notices) {
				notices = append(notices, <-sw.notices)
			}
			sw.handle(ctx, notices)
		}
	}
}

// handle filters for .swift Write/Create, and broadcasts the file paths to all listeners
// with non-blocking sends. Then it starts to watch new directories.
func (sw *SharedWatcher) handle(ctx context.Context, notices []notice) {
	var dirs []string
	for _, n := range notices {
		// The watcher of the parent also reports this, maybe much later.
		if n.Has(fsnotify.Rename) && (n.watcher == watcherOf(n.Name) || sw.skipped[n.Name]) {
			sw.moved[n.Name] = true
			delete(sw.skipped, n.Name)
		}
		// A directory that was moved away or removed can have a successor already, for which there
		// may be no event of its own.
		if n.Has(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) && isDir(n.Name) {
			dirs = append(dirs, n.Name)
		} else if isSwift(n.Name) && n.Has(fsnotify.Write|fsnotify.Create) {
			sw.broadcast(Change{n.Name, n.at})
		}
	}
	slices.Sort(dirs)
	sw.watchNew(ctx, slices.Compact(dirs))
}

func isSwift(path string) bool { return strings.HasSuffix(path, ".swift") }

// isDir returns false for symlinks: neither git nor WalkSwiftFiles follows them.
func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// watchNew watches directories that did not exist at the start, and all directories below them: they
// may get their first .swift file later. It reports the files that are already there.
func (sw *SharedWatcher) watchNew(ctx context.Context, dirs []string) {
	for len(dirs) > 0 {
		var below []string
		for _, dir := range sw.withoutIgnored(ctx, dirs) {
			if ctx.Err() != nil {
				return
			}
			if sw.moved[dir] {
				if err := sw.renewWatchers(ctx); err != nil {
					slog.Warn("Cannot watch directory", "path", dir, "err", err)
					continue
				}
			}
			if hasManyOtherFiles(dir) {
				sw.skipped[dir] = true
				slog.Info("New directory has too many files to watch it", "path", dir)
			} else if err := sw.watch(dir); err != nil {
				// Also if a file disappears meanwhile, like the temporary ones that many programs
				// write before they replace a file. That is an event for which fsnotify looks again.
				slog.Debug("Cannot watch directory", "path", dir, "err", err)
			}
			// After it is watched, so that nothing that is created in between is missed.
			entries, err := os.ReadDir(dir)
			if err != nil {
				slog.Debug("Cannot read new directory", "path", dir, "err", err)
			}
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				if entry.IsDir() {
					below = append(below, path)
				} else if isSwift(path) {
					sw.broadcast(Change{path, time.Now()})
				}
			}
		}
		dirs = below
	}
}

func hasManyOtherFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > maxOtherFiles &&
		!slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return isSwift(entry.Name()) })
}

// withoutIgnored returns those of dirs that can have source code of the project. Without git, or
// if it fails, only their names tell.
func (sw *SharedWatcher) withoutIgnored(ctx context.Context, dirs []string) []string {
	dirs = slices.DeleteFunc(dirs, func(dir string) bool { return isArtifactDir(filepath.Base(dir)) })
	if len(dirs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ignoreTimeout)
	defer cancel()
	ignored, err := sw.dirs.IgnoredDirs(ctx, sw.root, dirs)
	if err != nil {
		slog.Debug("git check-ignore unavailable", "err", err)
		return dirs
	}
	return slices.DeleteFunc(dirs, func(dir string) bool { return slices.Contains(ignored, dir) })
}

// broadcast sends a change to all registered listeners.
// Non-blocking: if a listener's channel is full, the event is dropped
// (the stream will pick up the change on the next event).
func (sw *SharedWatcher) broadcast(change Change) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	for _, ch := range sw.listeners {
		select {
		case ch <- change:
		default:
		}
	}
}
