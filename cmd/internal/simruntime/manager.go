package simruntime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"golang.org/x/sync/errgroup"
	"howett.net/plist"
)

const (
	// bootRetryDelay gives CoreSimulator time to settle after a boot that failed.
	bootRetryDelay = 2 * time.Second

	// reusedTimeout limits each step on a simulator that another session left running,
	// after which it counts as hanging and is restarted. On a busy Mac simulators are slow
	// more often than broken, and a restart takes longer than a slow answer. So this waits
	// for about as long as a restart takes there.
	reusedTimeout = time.Minute

	// stepTimeout limits each step on any other simulator, where no restart is left to try. It
	// only has to catch a simulator that hangs: right after the boot an overloaded Mac needs
	// minutes even for a small app, and a large one takes long to copy.
	stepTimeout = 10 * time.Minute

	// terminateTimeout limits the attempt to end an app that may not even run.
	terminateTimeout = 10 * time.Second

	// writeDefaultsTimeout limits the wait for the UserDefaults to be on disk.
	writeDefaultsTimeout = 30 * time.Second

	shutdownTimeout = 30 * time.Second

	// cleanupTimeout limits the end of a session, whose caller may not wait anymore.
	cleanupTimeout = 30 * time.Second
)

type Option func(*RuntimeManager)

func WithDeviceSetPath(path string) Option {
	return func(m *RuntimeManager) {
		m.deviceSetPath = path
	}
}

func WithSkipOrphanCleanup(skip bool) Option {
	return func(m *RuntimeManager) {
		m.skipOrphanCleanup = skip
	}
}

// WithReuse lets sessions continue with what earlier sessions left: a running simulator, and
// an installed app that is the same as the one to install. nil, the default, makes every
// session boot its simulator and install its app.
func WithReuse(reuse *platform.Reuse) Option {
	return func(m *RuntimeManager) {
		m.reuse = reuse
	}
}

type RuntimeManager struct {
	mu                sync.Mutex
	deviceSetPath     string
	simctl            platform.SimctlRunner
	pool              *platform.DevicePool
	reuse             *platform.Reuse
	sessions          map[string]*Session
	skipOrphanCleanup bool

	tools tools
}

func New(ctx context.Context, opts ...Option) (*RuntimeManager, error) {
	deviceSetPath, err := platform.AxeDeviceSetPath()
	if err != nil {
		return nil, err
	}
	m := &RuntimeManager{
		deviceSetPath: deviceSetPath,
		simctl:        &platform.RealSimctlRunner{},
		sessions:      make(map[string]*Session),
		tools:         macTools,
	}
	for _, opt := range opts {
		opt(m)
	}
	if m.deviceSetPath != "" { // simctl does not create it
		if err := os.MkdirAll(m.deviceSetPath, 0o755); err != nil {
			return nil, fmt.Errorf("creating device set directory: %w", err)
		}
	}
	m.pool = platform.NewDevicePool(m.simctl, m.deviceSetPath, m.reuse)
	if !m.skipOrphanCleanup {
		if err := m.pool.CleanupOrphans(ctx); err != nil {
			slog.Warn("Failed to clean up orphaned simulator devices", "err", err)
		}
	}
	return m, nil
}

func (m *RuntimeManager) ListDevices(ctx context.Context) ([]DeviceType, error) {
	available, err := platform.ListAvailable(m.simctl)
	if err != nil {
		return nil, err
	}
	out := make([]DeviceType, 0, len(available))
	for _, d := range available {
		runtimes := make([]Runtime, 0, len(d.Runtimes))
		for _, r := range d.Runtimes {
			runtimes = append(runtimes, Runtime{Identifier: r.Identifier, Name: r.Name})
		}
		out = append(out, DeviceType{Identifier: d.Identifier, Name: d.Name, Runtimes: runtimes})
	}
	return out, nil
}

func (m *RuntimeManager) CreateSession(ctx context.Context, req CreateSessionRequest) (*SessionInfo, error) {
	if req.DeviceUDID == "" && req.DeviceType == "" {
		return nil, fmt.Errorf("device type is required")
	}
	if req.DeviceUDID == "" && req.Runtime == "" {
		return nil, fmt.Errorf("runtime is required")
	}
	id, err := newSessionID()
	if err != nil {
		return nil, err
	}
	sessionCtx, cancel := context.WithCancel(context.Background())
	s := newSession(sessionCtx, id, req.DeviceType, req.Runtime, cancel)

	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()

	// The session outlives ctx, but its start must not: booting can take minutes.
	detach := context.AfterFunc(ctx, cancel)
	err = m.startSession(sessionCtx, s, req)
	if !detach() && err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = sessionCtx.Err() // Shutdown has ended the session, perhaps before it had everything
	}
	if err != nil {
		cancel()
		m.cleanupSession(context.Background(), s)
		m.mu.Lock()
		delete(m.sessions, id)
		m.mu.Unlock()
		return nil, err
	}
	return s.info(), nil
}

func (m *RuntimeManager) startSession(ctx context.Context, s *Session, req CreateSessionRequest) error {
	if err := m.acquireDevice(ctx, s, req); err != nil {
		return err
	}
	if err := m.startDevice(ctx, s); err != nil {
		return err
	}
	if req.NoHeadless && m.deviceSetPath != "" {
		// The window belongs to the session: it closes with ctx, even if the simulator runs on.
		if err := m.tools.showWindow(ctx, s.deviceUDID, m.deviceSetPath); err != nil {
			slog.Warn("Preview runs without a window", "reason", err)
		}
	}

	bundleID, err := m.prepareLaunchTarget(ctx, s, req.Target)
	if err != nil {
		return err
	}
	if bundleID != "" {
		s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "launching"}})
		if _, err := m.launchApp(ctx, s, bundleID, nil, nil); err != nil {
			return err
		}
	}

	s.setState(SessionRunning)
	s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "running"}})
	return nil
}

func (m *RuntimeManager) acquireDevice(ctx context.Context, s *Session, req CreateSessionRequest) error {
	var device platform.AcquiredDevice
	var err error
	if req.DeviceUDID != "" {
		device, err = m.pool.AcquireUDID(ctx, req.DeviceUDID)
	} else {
		s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "acquiring_device"}})
		device, err = m.pool.Acquire(ctx, req.DeviceType, req.Runtime)
	}
	if err != nil {
		return fmt.Errorf("acquiring device: %w", err)
	}
	s.setDevice(device.UDID, device.Running)
	return nil
}

// startDevice boots the simulator, unless it runs already, and connects idb to it.
func (m *RuntimeManager) startDevice(ctx context.Context, s *Session) error {
	if s.reusesDevice() {
		reusedCtx, cancel := context.WithTimeout(ctx, reusedTimeout)
		err := m.connectIDB(reusedCtx, s)
		if err == nil {
			err = m.checkResponds(reusedCtx, s.deviceUDID)
		}
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("The running simulator does not respond, restarting it", "udid", s.deviceUDID, "err", err)
		return m.restartDevice(ctx, s)
	}

	s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "booting"}})
	if err := m.boot(ctx, s.deviceUDID); err != nil {
		return fmt.Errorf("booting simulator: %w", err)
	}
	return m.connectIDB(ctx, s)
}

// restartDevice replaces a simulator that another session left running by a fresh one.
func (m *RuntimeManager) restartDevice(ctx context.Context, s *Session) error {
	s.disconnectIDB()
	s.setReusedDevice(false)
	if err := m.shutdownDevice(ctx, s.deviceUDID); err != nil {
		return err
	}
	return m.startDevice(ctx, s)
}

func (m *RuntimeManager) shutdownDevice(ctx context.Context, udid string) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	return m.simctl.Shutdown(ctx, udid, m.deviceSetPath)
}

func (m *RuntimeManager) boot(ctx context.Context, udid string) error {
	if m.deviceSetPath == "" {
		ctx, cancel := withLimit(ctx, stepTimeout)
		defer cancel()
		// A device of Xcode's own set may run already.
		return reasonOf(ctx, m.simctl.Boot(ctx, udid))
	}
	return m.bootWithRetry(ctx, udid)
}

// checkResponds notices a simulator that hangs. idb connects to it all the same, but the
// processes that launch and end apps do not answer. So this asks them to end an app that
// does not exist, which a working simulator refuses at once.
func (m *RuntimeManager) checkResponds(ctx context.Context, udid string) error {
	if err := m.terminateApp(ctx, udid, "axe.none", reusedTimeout); errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

func (m *RuntimeManager) connectIDB(ctx context.Context, s *Session) error {
	s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "starting_idb"}})
	companion, client, err := m.tools.connect(ctx, s.deviceUDID, m.deviceSetPath)
	if err != nil {
		return err
	}
	sizeCtx, cancel := withLimit(ctx, stepTimeout)
	defer cancel()
	w, h, err := client.ScreenSize(sizeCtx)
	if err != nil {
		_ = client.Close()
		_ = companion.Stop()
		return fmt.Errorf("asking idb_companion for the screen size: %w", reasonOf(sizeCtx, err))
	}
	s.connectIDB(companion, client, w, h)
	go m.watchCompanion(s, companion)
	return nil
}

func (m *RuntimeManager) prepareLaunchTarget(ctx context.Context, s *Session, target LaunchTarget) (string, error) {
	switch {
	case target.AppBundle != nil:
		if target.AppBundle.Path == "" {
			return "", fmt.Errorf("app bundle path is required")
		}
		s.publish(Event{SessionID: s.id, Time: time.Now(), Status: &StatusEvent{Phase: "installing"}})
		if err := m.installApp(ctx, s, target.AppBundle.Path); err != nil {
			return "", err
		}
		if target.AppBundle.BundleID != "" {
			return target.AppBundle.BundleID, nil
		}
		return bundleIDFromApp(target.AppBundle.Path)
	case target.InstalledApp != nil:
		return target.InstalledApp.BundleID, nil
	default:
		return "", nil
	}
}

func (m *RuntimeManager) GetSession(id string) (*SessionInfo, error) {
	s, err := m.lookup(id)
	if err != nil {
		return nil, err
	}
	return s.info(), nil
}

func (m *RuntimeManager) StopSession(ctx context.Context, id string) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	s.cancel()
	m.cleanupSessionWithTimeout(ctx, s)
	s.setState(SessionStopped)
	s.publish(Event{SessionID: id, Time: time.Now(), Stopped: &StoppedEvent{Reason: "stopped", Message: ""}})
	s.closeEvents()
	return nil
}

func (m *RuntimeManager) InstallApp(ctx context.Context, id, appPath string) error {
	s, err := m.lookup(id)
	if err != nil {
		return err
	}
	if appPath == "" {
		return fmt.Errorf("app path is required")
	}
	s.publish(Event{SessionID: id, Time: time.Now(), Status: &StatusEvent{Phase: "installing"}})
	return m.installApp(ctx, s, appPath)
}

// StartOver replaces what the session reused: it restarts a simulator that was already
// running and installs the app even if it was there. It returns false if the session
// reused nothing, in which case another try would not go differently.
func (m *RuntimeManager) StartOver(ctx context.Context, id string) (bool, error) {
	s, err := m.lookup(id)
	if err != nil {
		return false, err
	}
	reusedApp := s.reusedAppPath()
	if !s.reusesDevice() && reusedApp == "" {
		return false, nil
	}
	if s.reusesDevice() {
		// This also writes the defaults, as every shutdown does.
		if err := m.restartDevice(ctx, s); err != nil {
			return true, fmt.Errorf("restarting simulator: %w", err)
		}
	} else if bundleID, err := bundleIDFromApp(reusedApp); err == nil {
		m.writeDefaults(ctx, s, bundleID)
	}
	if reusedApp != "" {
		if err := m.simctlInstall(ctx, s.deviceUDID, reusedApp); err != nil {
			return true, err
		}
		s.setReusedAppPath("")
	}
	return true, nil
}

func (m *RuntimeManager) LaunchApp(ctx context.Context, id, bundleID string, env map[string]string, args []string) (int, error) {
	s, err := m.lookup(id)
	if err != nil {
		return 0, err
	}
	if bundleID == "" {
		return 0, fmt.Errorf("bundle id is required")
	}
	s.publish(Event{SessionID: id, Time: time.Now(), Status: &StatusEvent{Phase: "launching"}})
	pid, err := m.launchApp(ctx, s, bundleID, env, args)
	if err != nil {
		return 0, err
	}
	s.publish(Event{SessionID: id, Time: time.Now(), Status: &StatusEvent{Phase: "running"}})
	return pid, nil
}

func (m *RuntimeManager) TerminateApp(ctx context.Context, id, bundleID string) error {
	s, err := m.lookup(id)
	if err != nil {
		return err
	}
	if bundleID == "" {
		return fmt.Errorf("bundle id is required")
	}
	return m.terminateApp(ctx, s.deviceUDID, bundleID, terminateTimeout)
}

func (m *RuntimeManager) SendInput(ctx context.Context, id string, input InputEvent) error {
	s, err := m.lookup(id)
	if err != nil {
		return err
	}
	return s.sendInput(ctx, input)
}

func (m *RuntimeManager) Screenshot(ctx context.Context, id string) ([]byte, error) {
	s, err := m.lookup(id)
	if err != nil {
		return nil, err
	}
	client := s.idbClient()
	if client == nil {
		return nil, fmt.Errorf("session is not ready for screenshot")
	}
	ctx, cancel := withLimit(ctx, stepTimeout)
	defer cancel()
	png, err := client.Screenshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("asking idb_companion for a screenshot: %w", reasonOf(ctx, err))
	}
	return png, nil
}

func (m *RuntimeManager) SubscribeEvents(ctx context.Context, id string) (<-chan Event, error) {
	s, err := m.lookup(id)
	if err != nil {
		return nil, err
	}
	return s.subscribe(ctx), nil
}

func (m *RuntimeManager) WatchVideo(ctx context.Context, id string, fps int) (<-chan VideoFrame, error) {
	s, err := m.lookup(id)
	if err != nil {
		return nil, err
	}
	if fps <= 0 {
		fps = 30
	}
	client := s.idbClient()
	if client == nil {
		return nil, fmt.Errorf("session is not ready for video")
	}
	rawCh, err := client.VideoStream(ctx, fps)
	if err != nil {
		return nil, err
	}
	out := make(chan VideoFrame, 2)
	go func() {
		defer close(out)
		var width, height int
		var buf bytes.Buffer
		for {
			select {
			case <-ctx.Done():
				return
			case data, ok := <-rawCh:
				if !ok {
					return
				}
			drain:
				for {
					select {
					case newer, ok := <-rawCh:
						if !ok {
							return
						}
						data = newer
					default:
						break drain
					}
				}
				if width == 0 {
					width, height = detectFrameDimensions(len(data), s.screenWidth, s.screenHeight)
					if width == 0 {
						continue
					}
				}
				if err := validateFrameSize(data, width, height); err != nil {
					slog.Debug("skipping invalid frame", "session", id, "err", err)
					continue
				}
				jpeg, err := encodeBGRAFrame(data, width, height, &buf)
				if err != nil {
					slog.Debug("jpeg encode failed", "session", id, "err", err)
					continue
				}
				select {
				case out <- VideoFrame{SessionID: id, JPEG: jpeg, Width: width, Height: height, Time: time.Now()}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func (m *RuntimeManager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		if err := m.StopSession(ctx, id); err != nil {
			slog.Debug("failed to stop session during shutdown", "session", id, "err", err)
		}
	}
	m.pool.ShutdownAll(ctx)
	m.pool.GarbageCollect(ctx)
}

func (m *RuntimeManager) lookup(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	return s, nil
}

func (m *RuntimeManager) cleanupSession(ctx context.Context, s *Session) {
	works := s.works()
	info := s.info()
	if works && info.BundleID != "" {
		// The simulator may outlive the session, but the app must not.
		if err := m.terminateApp(ctx, info.DeviceUDID, info.BundleID, terminateTimeout); err != nil {
			slog.Debug("terminate app (may not be running)", "session", s.id, "err", err)
			works = !errors.Is(err, context.DeadlineExceeded)
		}
	}
	s.disconnectIDB()
	if info.DeviceUDID == "" {
		return
	}
	if err := m.pool.Release(ctx, info.DeviceUDID, works); err != nil {
		slog.Warn("Failed to release simulator", "session", s.id, "udid", info.DeviceUDID, "err", err)
	}
}

func (m *RuntimeManager) cleanupSessionWithTimeout(parent context.Context, s *Session) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
	defer cancel()
	m.cleanupSession(ctx, s)
}

// watchCompanion reports that idb_companion ended, which it also does when the simulator
// goes away, unless the session is done with it.
func (m *RuntimeManager) watchCompanion(s *Session, companion companion) {
	<-companion.Done()
	if !s.isConnectedTo(companion) {
		return
	}
	message := "idb_companion ended, probably together with the simulator"
	if err := companion.Err(); err != nil {
		message = err.Error()
	}
	s.publish(Event{SessionID: s.id, Time: time.Now(), Error: &ErrorEvent{Message: message}})
}

// installApp installs the app, unless reuse is on and the very same app is there already.
// The first installation after a boot takes over ten seconds, even of an unchanged app.
func (m *RuntimeManager) installApp(ctx context.Context, s *Session, path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	bundleID, err := bundleIDFromApp(path)
	if err != nil {
		return err
	}
	installed := m.installedApp(ctx, s.deviceUDID, bundleID)
	if m.reuse != nil && installed != "" && isSameApp(path, installed) {
		slog.Info("App is already installed", "udid", s.deviceUDID, "app", path)
		s.setReusedAppPath(path)
		return nil
	}
	s.setReusedAppPath("")
	if installed != "" {
		m.writeDefaults(ctx, s, bundleID)
	}
	if !s.reusesDevice() {
		return m.simctlInstall(ctx, s.deviceUDID, path)
	}

	// Another session left the simulator running, and it may not work anymore.
	tryCtx, cancel := context.WithTimeout(ctx, reusedTimeout)
	defer cancel()
	err = m.simctlInstall(tryCtx, s.deviceUDID, path)
	if err == nil || ctx.Err() != nil {
		return err
	}
	slog.Info("Cannot install on the running simulator, restarting it", "udid", s.deviceUDID, "err", err)
	if err := m.restartDevice(ctx, s); err != nil {
		return fmt.Errorf("restarting simulator: %w", err)
	}
	return m.simctlInstall(ctx, s.deviceUDID, path)
}

// installedApp returns where the simulator has the installed version of the app, or "" if there
// is none.
func (m *RuntimeManager) installedApp(ctx context.Context, udid, bundleID string) string {
	path, err := m.appContainer(ctx, udid, bundleID, "app")
	if err != nil {
		slog.Debug("App is not installed yet", "bundleID", bundleID, "err", err)
		return ""
	}
	return path
}

// appContainer returns the directory of an installed app that holds the app itself ("app") or
// its files ("data").
func (m *RuntimeManager) appContainer(ctx context.Context, udid, bundleID, kind string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, reusedTimeout)
	defer cancel()
	out, err := m.runSimctl(ctx, nil, "get_app_container", udid, bundleID, kind)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// isSameApp compares the app with the files on the simulator. A record of what was
// installed would be cheaper, but could be wrong: apps of different checkouts share a
// bundle ID, and other tools can install apps too.
func isSameApp(path, installed string) bool {
	same, err := sameBundle(path, installed)
	if err != nil {
		slog.Debug("Cannot compare the app with the installed one", "app", path, "installed", installed, "err", err)
	}
	return same
}

// writeDefaults makes sure that the UserDefaults of the app are on disk. iOS leaves up to ten
// seconds between two writes, and installing an app again only keeps what is on disk. So without
// this, a rebuild could undo what the app or the user has just stored.
//
// Ending cfprefsd, the process that holds the UserDefaults, is not enough: it writes them when it
// ends, but not those that it is about to write at that moment. So this asks it for them instead.
// The containers of app groups stay in place during an installation, so they need no help.
func (m *RuntimeManager) writeDefaults(ctx context.Context, s *Session, bundleID string) {
	// Only of axe's own simulators is it known when they were booted.
	if m.deviceSetPath != "" && !s.reusesDevice() && s.info().BundleID == "" {
		return // no app has run since the boot
	}
	ctx, cancel := context.WithTimeout(ctx, writeDefaultsTimeout)
	defer cancel()
	if err := m.exportDefaults(ctx, s.deviceUDID, bundleID); err != nil {
		slog.Warn("The latest UserDefaults of the app may get lost", "udid", s.deviceUDID, "err", err)
	}
}

// exportDefaults replaces the files with the UserDefaults of the app by what iOS has in memory.
// What the app stores afterwards is lost, so it should not run anymore.
func (m *RuntimeManager) exportDefaults(ctx context.Context, udid, bundleID string) error {
	container, err := m.appContainer(ctx, udid, bundleID, "data")
	if err != nil {
		return err
	}
	// iOS writes the first value of a suite at once, so every suite has a file.
	directory := filepath.Join(container, "Library", "Preferences")
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var g errgroup.Group // one failure does not keep the other files from being replaced
	g.SetLimit(4)
	for _, entry := range entries {
		// The names of files that belong to no app, like .GlobalPreferences.plist, start with a dot.
		if name := entry.Name(); entry.Type().IsRegular() && filepath.Ext(name) == ".plist" && name[0] != '.' {
			g.Go(func() error {
				return m.exportDefaultsFile(ctx, udid, container, filepath.Join(directory, entry.Name()))
			})
		}
	}
	return g.Wait()
}

func (m *RuntimeManager) exportDefaultsFile(ctx context.Context, udid, container, file string) error {
	if _, err := readDefaults(file); err != nil {
		slog.Debug("Not a file with UserDefaults", "path", file, "err", err)
		return nil
	}
	exported := file + ".axe"
	defer func() { _ = os.Remove(exported) }()
	domain := strings.TrimSuffix(filepath.Base(file), ".plist")
	// The home directory decides whose domain it is. Only since iOS 27 is there an option for it.
	home := map[string]string{"SIMCTL_CHILD_CFFIXED_USER_HOME": container}
	if _, err := m.runSimctl(ctx, home, "spawn", udid, "defaults", "export", domain, exported); err != nil {
		return fmt.Errorf("defaults export %s: %w", domain, err)
	}
	latest, err := readDefaults(exported)
	if err != nil {
		return fmt.Errorf("defaults export %s: %w", domain, err) // it also succeeds without writing the file
	}
	// The command makes iOS write the values too. So if they are still there, the command has not
	// found the domain, which must not delete them.
	if stored, err := readDefaults(file); len(latest) == 0 && (err != nil || len(stored) > 0) {
		return fmt.Errorf("defaults export %s has not found the values in %s", domain, file)
	}
	return os.Rename(exported, file)
}

func readDefaults(file string) (map[string]any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var values map[string]any
	_, err = plist.Unmarshal(data, &values)
	return values, err
}

func (m *RuntimeManager) simctlInstall(ctx context.Context, udid, path string) error {
	ctx, cancel := withLimit(ctx, stepTimeout)
	defer cancel()
	_, err := m.runSimctl(ctx, nil, "install", udid, path)
	return err
}

// runSimctl runs a simctl command on the device set of the manager and returns its standard output.
func (m *RuntimeManager) runSimctl(ctx context.Context, env map[string]string, command string, args ...string) ([]byte, error) {
	var full []string
	if m.deviceSetPath != "" {
		full = append(full, "--set", m.deviceSetPath)
	}
	out, err := m.tools.simctl(ctx, env, append(append(full, command), args...)...)
	if err != nil {
		return nil, fmt.Errorf("simctl %s: %w", command, reasonOf(ctx, err))
	}
	return out, nil
}

// withLimit returns a context for a step that may wait for a simulator that hangs.
func withLimit(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, limit, fmt.Errorf("no answer within %v: %w", limit, context.DeadlineExceeded))
}

// reasonOf returns why ctx has ended, if it has. That says more than the error of the step, such
// as that a process was killed.
func reasonOf(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (m *RuntimeManager) terminateApp(ctx context.Context, udid, bundleID string, timeout time.Duration) error {
	ctx, cancel := withLimit(ctx, timeout)
	defer cancel()
	_, err := m.runSimctl(ctx, nil, "terminate", udid, bundleID)
	return err
}

func (m *RuntimeManager) launchApp(ctx context.Context, s *Session, bundleID string, env map[string]string, args []string) (int, error) {
	limit := stepTimeout
	if s.reusesDevice() {
		limit = reusedTimeout
	}
	ctx, cancel := withLimit(ctx, limit)
	defer cancel()
	launch := append(platform.LaunchArgs(s.deviceUDID, bundleID), args...)
	out, err := m.runSimctl(ctx, env, launch[0], launch[1:]...)
	if err != nil {
		return 0, err
	}
	s.setBundleID(bundleID)
	// A simulator that launches an app works. If the app fails now, a restart of the
	// simulator would only delay the message.
	s.setReusedDevice(false)
	return platform.LaunchedPID(out, bundleID), nil
}

func (m *RuntimeManager) bootWithRetry(ctx context.Context, udid string) error {
	const maxAttempts = 4
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if lastErr = m.tools.boot(ctx, udid, m.deviceSetPath); lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == maxAttempts {
			break
		}
		slog.Warn("Boot attempt failed, retrying", "attempt", attempt, "maxAttempts", maxAttempts, "udid", udid, "err", lastErr)
		// The boot may go on in the background. The next attempt would then report success
		// at once, for a simulator that is not usable yet.
		if err := m.shutdownDevice(ctx, udid); err != nil {
			slog.Warn("Failed to shut down simulator after a failed boot", "udid", udid, "err", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(bootRetryDelay):
		}
	}
	return fmt.Errorf("boot failed after %d attempts: %w", maxAttempts, lastErr)
}

func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
