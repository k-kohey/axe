package preview

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/protocol"
	"github.com/k-kohey/axe/internal/preview/remote"
	"github.com/k-kohey/axe/internal/storehook"
)

// ProjectConfig is an alias for build.ProjectConfig, kept here for backward
// compatibility with cmd/axe and other callers that import the preview package.
type ProjectConfig = build.ProjectConfig

// NewProjectConfig is forwarded from build.NewProjectConfig.
func NewProjectConfig(project, workspace, scheme, configuration string) (ProjectConfig, error) {
	return build.NewProjectConfig(project, workspace, scheme, configuration)
}

// RunOptions holds all parameters for a single-stream preview Run invocation.
type RunOptions struct {
	SourceFile      string
	PC              ProjectConfig
	Watch           bool
	PreviewSelector string
	Expr            string // Swift expression to show instead of a #Preview (oneshot only)
	Serve           bool
	PreferredDevice string
	ReuseBuild      bool
	Strict          bool
	NoHeadless      bool
	MaxThunkFiles   int               // max tracked files for incremental thunk (0 = unlimited)
	PreThunkDepth   int               // initial thunk generation depth (0 = target only, 1 = direct deps)
	NetworkRules    *nethook.Rules    // nil leaves the app's network traffic alone
	StoredValues    *storehook.Values // the app starts with them; nil leaves alone what is stored
	Reuse           *platform.Reuse   // nil starts with a fresh simulator and shuts it down

	// Preparer caches FetchSettings results across multiple Run invocations.
	// When set, Run() delegates to Preparer.Prepare() instead of calling
	// build.Prepare() directly. This avoids redundant xcodebuild
	// -showBuildSettings calls in report mode.
	Preparer *build.Preparer

	// DeviceUDID is a pre-acquired simulator UDID.
	// When set, Run() skips ResolveAxeSimulator and uses this device directly.
	// Used by callers that need to bind the preview lifecycle to an existing simulator.
	DeviceUDID    string
	DeviceSetPath string

	// OnReady is called after the preview app has launched and is confirmed ready.
	// Receives the simulator device UDID and device set path.
	// Only invoked in oneshot mode (not watch, not serve).
	// If nil, oneshot returns immediately after verifying readiness.
	OnReady func(ctx context.Context, device, deviceSetPath string) error

	// OnScreenshot is called with a runtime-captured screenshot after the
	// preview is ready. Used by the CLI oneshot path to write PNG bytes.
	OnScreenshot func(ctx context.Context, data []byte) error
}

type inputHandler interface {
	HandleInput(ctx context.Context, input *pb.Input)
	HandleTap(ctx context.Context, x, y float64)
	HandleSwipe(ctx context.Context, startX, startY, endX, endY, duration float64)
}

// compileConfigFromSettings converts build.Settings to codegen.CompileConfig.
func compileConfigFromSettings(s *build.Settings) codegen.CompileConfig {
	return codegen.CompileConfig{
		ModuleName:          s.ModuleName,
		BuiltProductsDir:    s.BuiltProductsDir,
		DeploymentTarget:    s.DeploymentTarget,
		SwiftVersion:        s.SwiftVersion,
		SwiftFlags:          s.SwiftFlags,
		ExtraIncludePaths:   s.ExtraIncludePaths,
		ExtraFrameworkPaths: s.ExtraFrameworkPaths,
		ExtraModuleMapFiles: s.ExtraModuleMapFiles,
	}
}

// sharedIndexCache is a thread-safe wrapper around IndexStoreCache.
// In multi-stream mode a single instance is shared across all streams via
// StreamManager, so that when any stream rebuilds (refreshing the on-disk
// Index Store) the new cache is visible to every other stream.
// In single-stream mode a dedicated instance is created locally.
type sharedIndexCache struct {
	mu    sync.RWMutex
	cache *analysis.IndexStoreCache
}

func newSharedIndexCache(c *analysis.IndexStoreCache) *sharedIndexCache {
	return &sharedIndexCache{cache: c}
}

// Get returns the current cache. It is nil when the Index Store is unavailable.
func (s *sharedIndexCache) Get() *analysis.IndexStoreCache {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cache
}

func (s *sharedIndexCache) Set(c *analysis.IndexStoreCache) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache = c
}

// defaultStaleThreshold is the maximum number of consecutive incremental reloads
// before forcing a full rebuild. This prevents the depGraph from becoming too stale:
// body-only changes can introduce new type references that the stale graph misses.
const defaultStaleThreshold = 5

// watchContext holds the configuration for the watch loop. It is set once during
// initialization, except for injection, which the event loop replaces when the
// network rules change.
type watchContext struct {
	device        string // simulator device identifier for simctl
	deviceSetPath string // custom device set path for simctl --set
	injection     injection
	networkRules  *nethook.Rules // the rules at launch, whose file the loop follows
	streamID      string         // protocol stream id in serve mode
	serve         bool           // true when running in serve mode (IDE integration)
	strict        bool           // true when members that fail in the thunk are an error
	ew            *protocol.EventWriter

	// Injected runners for testability.
	build     build.Runner
	toolchain ToolchainRunner
	app       AppRunner
	copier    FileCopier
	sources   SourceLister
}

// previewDirs manages temp directories scoped per project path.
// Build artifacts (via embedded ProjectDirs) are shared across sessions,
// while session-specific resources live under devices/<udid>/.
type previewDirs struct {
	build.ProjectDirs
	Session   string // Root/devices/<device-udid>
	Thunk     string // Session/thunk
	Loader    string // Session/loader
	Nethook   string // Session/nethook
	Storehook string // Session/storehook
	Staging   string // Session/staging
	Socket    string // Session/loader.sock

	// Sockets in RunningDir: for commands to axe, and to the app's UserDefaults and keychain.
	Remote  string
	Storage string
}

// RunningDir returns the directory with the sockets of all running previews, for remote.List.
func RunningDir() string { return filepath.Join(build.CacheDir(), "running") }

// maxSunPathLen is the maximum length of sockaddr_un.sun_path on macOS.
// connect() returns EINVAL if the path exceeds this limit.
const maxSunPathLen = 104

// newPreviewDirs creates a previewDirs based on a hash of the project/workspace
// path, with session-specific directories scoped by deviceUDID.
//
// The Unix domain socket is placed directly under Root (not under Session)
// because macOS limits sun_path to 104 bytes. The full Session path with a
// UUID device identifier easily exceeds that limit.
func newPreviewDirs(projectPath string, deviceUDID string) (previewDirs, error) {
	pd, err := build.NewProjectDirs(projectPath)
	if err != nil {
		return previewDirs{}, err
	}

	session := filepath.Join(pd.Root, "devices", deviceUDID)

	// Hash the UDID to keep the socket path short while guaranteeing
	// uniqueness per device. 8 bytes (16 hex chars) gives 64-bit space,
	// more than enough for the handful of concurrent devices we support.
	uh := sha256.Sum256([]byte(deviceUDID))
	socketPath := filepath.Join(pd.Root, fmt.Sprintf("%x.sock", uh[:8]))

	if len(socketPath) >= maxSunPathLen {
		return previewDirs{}, fmt.Errorf(
			"socket path exceeds Unix domain socket limit (%d >= %d): %s. "+
				"Consider using a shorter cache directory path",
			len(socketPath), maxSunPathLen, socketPath)
	}

	// Shorter than socketPath, so these two fit as well.
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(session)))[:16]

	return previewDirs{
		ProjectDirs: pd,
		Session:     session,
		Thunk:       filepath.Join(session, "thunk"),
		Loader:      filepath.Join(session, "loader"),
		Nethook:     filepath.Join(session, "nethook"),
		Storehook:   filepath.Join(session, "storehook"),
		Staging:     filepath.Join(session, "staging"),
		Socket:      socketPath,
		Remote:      remote.SocketPath(RunningDir(), name),
		Storage:     filepath.Join(RunningDir(), name+".app"),
	}, nil
}

// removeSocket deletes a socket file, which may not exist.
func removeSocket(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Debug("Failed to remove socket", "path", path, "err", err)
	}
}
