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

	// watchers hold the directories at an even and an odd depth, see watcherOf.
	watchers [2]*fsnotify.Watcher

	mu        sync.Mutex
	listeners map[string]chan<- string // streamID → fileChangeCh
	cancel    context.CancelFunc
	done      chan struct{} // closed when the event loop exits
}

// ignoreTimeout limits how long a new directory can hold up the events of the others.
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

	sw := &SharedWatcher{
		root:      watchRoot,
		dirs:      dl,
		listeners: make(map[string]chan<- string),
		done:      make(chan struct{}),
	}
	for i := range sw.watchers {
		if sw.watchers[i], err = fsnotify.NewWatcher(); err != nil {
			sw.closeWatchers()
			return nil, err
		}
	}
	for _, d := range withParents(watchRoot, watchDirs) {
		if err := sw.watcherOf(d).Add(d); err != nil {
			slog.Debug("Cannot watch directory", "path", d, "err", err)
		}
	}

	loopCtx, cancel := context.WithCancel(ctx)
	sw.cancel = cancel
	go sw.loop(loopCtx)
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

// watcherOf returns the watcher for dir, which is never that of its parent: on macOS, fsnotify also
// watches the subdirectories of each directory, but only for their removal. It renews that whenever
// the parent changes, and if this happens while the subdirectory is added to the same watcher, new
// files in it can go unnoticed for good.
func (sw *SharedWatcher) watcherOf(dir string) *fsnotify.Watcher {
	return sw.watchers[strings.Count(filepath.Clean(dir), string(filepath.Separator))%2]
}

// AddListener registers a stream to receive file change paths.
func (sw *SharedWatcher) AddListener(streamID string, ch chan<- string) {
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

// Close stops the event loop and releases the underlying fsnotify.Watchers.
func (sw *SharedWatcher) Close() {
	sw.cancel()
	<-sw.done
	sw.closeWatchers()
}

func (sw *SharedWatcher) closeWatchers() {
	for _, watcher := range sw.watchers {
		if watcher != nil {
			_ = watcher.Close()
		}
	}
}

// loop handles the events of the watchers, one at a time.
func (sw *SharedWatcher) loop(ctx context.Context) {
	defer close(sw.done)
	for {
		var event fsnotify.Event
		var err error
		ok := true
		select {
		case <-ctx.Done():
			return
		case event, ok = <-sw.watchers[0].Events:
		case event, ok = <-sw.watchers[1].Events:
		case err, ok = <-sw.watchers[0].Errors:
		case err, ok = <-sw.watchers[1].Errors:
		}
		if !ok {
			return
		}
		if err != nil {
			slog.Warn("Shared watcher error", "err", err)
			continue
		}
		sw.handle(ctx, event)
	}
}

// handle filters for .swift Write/Create, and broadcasts the cleaned file path to all listeners
// with non-blocking sends. It also starts to watch new directories.
func (sw *SharedWatcher) handle(ctx context.Context, event fsnotify.Event) {
	// A directory that was moved away or removed can have a successor already, for which there may
	// be no event of its own.
	if event.Has(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) && isDir(event.Name) {
		sw.watchNew(ctx, event.Name)
		return
	}
	if strings.HasSuffix(event.Name, ".swift") && event.Has(fsnotify.Write|fsnotify.Create) {
		sw.broadcast(filepath.Clean(event.Name))
	}
}

// isDir returns false for symlinks: neither git nor WalkSwiftFiles follows them.
func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// watchNew watches a directory that did not exist at the start, and all directories below it: they
// may get their first .swift file later. It reports the files that are already there.
func (sw *SharedWatcher) watchNew(ctx context.Context, dir string) {
	for level := []string{filepath.Clean(dir)}; len(level) > 0; {
		var below []string
		for _, dir := range sw.withoutIgnored(ctx, level) {
			// Before looking into it, so that nothing that is created in between is missed.
			if err := sw.addAgain(dir); err != nil {
				slog.Debug("Cannot watch directory", "path", dir, "err", err)
				continue
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				slog.Debug("Cannot read new directory", "path", dir, "err", err)
			}
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				if entry.IsDir() {
					below = append(below, path)
				} else if strings.HasSuffix(path, ".swift") {
					sw.broadcast(path)
				}
			}
		}
		level = below
	}
}

// addAgain watches dir, even if fsnotify still has watches of a directory that was at this path
// before. When a directory is moved away, fsnotify keeps watching its files under their old paths,
// and takes those for the ones in its successor. Only Remove ends them, but it ignores a directory
// that is not watched itself.
func (sw *SharedWatcher) addAgain(dir string) error {
	watcher := sw.watcherOf(dir)
	var err error
	// Add gives up when a file disappears while it looks at the directory, like the temporary ones
	// that many programs write before they replace a file.
	for range 3 {
		_ = watcher.Add(dir)
		_ = watcher.Remove(dir)
		if err = watcher.Add(dir); err == nil || !isDir(dir) {
			break
		}
	}
	return err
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

// broadcast sends a file path to all registered listeners.
// Non-blocking: if a listener's channel is full, the event is dropped
// (the stream will pick up the change on the next event).
func (sw *SharedWatcher) broadcast(path string) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	for _, ch := range sw.listeners {
		select {
		case ch <- path:
		default:
		}
	}
}
