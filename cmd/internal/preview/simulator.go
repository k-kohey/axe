package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/buildlock"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"howett.net/plist"
)

func terminateApp(ctx context.Context, bs *build.Settings, device, deviceSetPath string, ar AppRunner) {
	if err := ar.Terminate(ctx, device, bs.BundleID, deviceSetPath); err != nil {
		slog.Debug("terminate app (may not be running)", "err", err)
	}
}

// resolveAppBundle locates the .app bundle in the build products directory.
// It first checks BuiltProductsDir (configuration-specific), then falls back
// to a glob across all configuration directories.
func resolveAppBundle(bs *build.Settings, dirs previewDirs) (string, error) {
	appName := bs.ModuleName + ".app"
	srcAppPath := filepath.Join(bs.BuiltProductsDir, appName)

	if _, err := os.Stat(srcAppPath); err != nil {
		pattern := filepath.Join(dirs.Build, "Build", "Products", "*", appName)
		matches, _ := filepath.Glob(pattern)
		if len(matches) == 0 {
			return "", fmt.Errorf("app bundle not found: %s", srcAppPath)
		}
		srcAppPath = matches[0]
		slog.Debug("Found app bundle via glob", "path", srcAppPath)
	}
	return srcAppPath, nil
}

// stageAppBundle copies the .app bundle from dirs.Build to dirs.Staging
// under LOCK_SH to protect against concurrent xcodebuild writes.
func stageAppBundle(ctx context.Context, bs *build.Settings, dirs previewDirs, fc FileCopier) (string, error) {
	lock := buildlock.New(dirs.Build)
	if err := lock.RLock(ctx); err != nil {
		return "", fmt.Errorf("acquiring read lock: %w", err)
	}
	defer lock.RUnlock()

	srcAppPath, err := resolveAppBundle(bs, dirs)
	if err != nil {
		return "", err
	}

	// Copy the app bundle to the session-specific staging directory so we
	// can modify Info.plist without touching the original build artifacts
	// and without colliding with other preview sessions.
	if err := os.MkdirAll(dirs.Staging, 0o755); err != nil {
		return "", fmt.Errorf("creating staging directory: %w", err)
	}
	stagedAppPath := filepath.Join(dirs.Staging, filepath.Base(srcAppPath))
	_ = os.RemoveAll(stagedAppPath)
	if err := fc.CopyDir(ctx, srcAppPath, stagedAppPath); err != nil {
		return "", fmt.Errorf("copying app bundle to staging: %w", err)
	}
	// Build systems such as Bazel produce read-only outputs; the staged copy is rewritten below.
	makeWritable(stagedAppPath)

	return stagedAppPath, nil
}

func installApp(ctx context.Context, bs *build.Settings, dirs previewDirs, device, deviceSetPath string, ar AppRunner, fc FileCopier) (string, error) {
	// Stage the app bundle under shared lock (reads dirs.Build).
	stagedAppPath, err := stageAppBundle(ctx, bs, dirs, fc)
	if err != nil {
		return "", err
	}

	// Remaining operations only touch dirs.Staging — no lock needed.
	// Rewrite BundleID and display name so the preview app doesn't
	// overwrite the original app on the simulator.
	rewriteInfoPlist(
		filepath.Join(stagedAppPath, "Info.plist"),
		bs.BundleID,
		"axe "+bs.ModuleName,
	)
	rewriteEmbeddedAppExtensionBundleIDs(stagedAppPath, bs.OriginalBundleID, bs.BundleID)

	if err := ar.Install(ctx, device, stagedAppPath, deviceSetPath); err != nil {
		return "", fmt.Errorf("install: %w", err)
	}

	return stagedAppPath, nil
}

// rewriteInfoPlist overwrites CFBundleIdentifier and CFBundleDisplayName
// in the given Info.plist file. Errors are logged as warnings without
// failing the build — the subsequent simctl install/launch will simply
// use the original values.
func rewriteInfoPlist(plistPath, bundleID, displayName string) {
	data, err := os.ReadFile(plistPath)
	if err != nil {
		slog.Warn("Failed to read Info.plist", "path", plistPath, "err", err)
		return
	}

	var info map[string]any
	if _, err := plist.Unmarshal(data, &info); err != nil {
		slog.Warn("Failed to decode Info.plist", "path", plistPath, "err", err)
		return
	}

	info["CFBundleIdentifier"] = bundleID
	info["CFBundleDisplayName"] = displayName

	out, err := plist.Marshal(info, plist.XMLFormat)
	if err != nil {
		slog.Warn("Failed to encode Info.plist", "err", err)
		return
	}

	if err := os.WriteFile(plistPath, out, 0o600); err != nil {
		slog.Warn("Failed to write Info.plist", "path", plistPath, "err", err)
	}
}

func rewriteEmbeddedAppExtensionBundleIDs(appPath, originalBundleID, bundleID string) {
	if originalBundleID == "" || bundleID == "" {
		return
	}

	plistPaths, err := filepath.Glob(filepath.Join(appPath, "PlugIns", "*.appex", "Info.plist"))
	if err != nil {
		slog.Warn("Failed to find app extension Info.plist files", "app", appPath, "err", err)
		return
	}

	for _, plistPath := range plistPaths {
		rewriteEmbeddedAppExtensionBundleID(plistPath, originalBundleID, bundleID)
	}
}

func rewriteEmbeddedAppExtensionBundleID(plistPath, originalBundleID, bundleID string) {
	data, err := os.ReadFile(plistPath)
	if err != nil {
		slog.Warn("Failed to read app extension Info.plist", "path", plistPath, "err", err)
		return
	}

	var info map[string]any
	if _, err := plist.Unmarshal(data, &info); err != nil {
		slog.Warn("Failed to decode app extension Info.plist", "path", plistPath, "err", err)
		return
	}

	extensionBundleID, ok := info["CFBundleIdentifier"].(string)
	if !ok {
		return
	}

	prefix := originalBundleID + "."
	if !strings.HasPrefix(extensionBundleID, prefix) {
		return
	}
	info["CFBundleIdentifier"] = bundleID + strings.TrimPrefix(extensionBundleID, originalBundleID)

	out, err := plist.Marshal(info, plist.XMLFormat)
	if err != nil {
		slog.Warn("Failed to encode app extension Info.plist", "path", plistPath, "err", err)
		return
	}

	if err := os.WriteFile(plistPath, out, 0o600); err != nil {
		slog.Warn("Failed to write app extension Info.plist", "path", plistPath, "err", err)
	}
}

// launchWithHotReload launches the app with the injected libraries and the
// initial thunk dylib, plus the socket path for hot-reload communication.
func launchWithHotReload(ctx context.Context, bs *build.Settings, inj injection, thunkPath, socketPath string, device, deviceSetPath string, ar AppRunner) error {
	libraries := slices.Concat(inj.libraries, []string{thunkPath})

	env := map[string]string{
		"SIMCTL_CHILD_DYLD_INSERT_LIBRARIES":   strings.Join(libraries, ":"),
		"SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH": socketPath,
		"SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG":      "287",
	}
	for name, value := range inj.env {
		env["SIMCTL_CHILD_"+name] = value
	}

	return ar.Launch(ctx, device, bs.BundleID, deviceSetPath, env, nil)
}

// showPreview launches the app and waits until it shows the preview of the thunk at
// thunkPath. If that fails with a simulator or an app that was reused, it tries once more
// with fresh ones. launched reports whether the app started; any error is then about the
// preview.
func showPreview(ctx context.Context, bs *build.Settings, inj injection, thunkPath, socketPath string, device, deviceSetPath string, ar AppRunner) (launched bool, err error) {
	attempt := func() (bool, error) {
		if err := launchWithHotReload(ctx, bs, inj, thunkPath, socketPath, device, deviceSetPath, ar); err != nil {
			return false, fmt.Errorf("launch: %w", err)
		}
		return true, waitForPreview(ctx, socketPath, thunkPath)
	}

	launched, err = attempt()
	var previewErr *codegen.PreviewError
	if err == nil || errors.As(err, &previewErr) || ctx.Err() != nil {
		return launched, err
	}
	reused, startOverErr := ar.StartOver(ctx)
	if startOverErr != nil {
		return false, errors.Join(err, fmt.Errorf("starting over: %w", startOverErr))
	}
	if !reused {
		return launched, err
	}
	slog.Warn("The preview did not come up, trying again without reusing anything", "err", err)
	terminateApp(ctx, bs, device, deviceSetPath, ar)
	return attempt()
}

// waitForPreview waits until the launched app shows the preview of the thunk at thunkPath.
// The explicit request makes the first mount deterministic, and its answer is the only
// way to learn that the app crashed or that the preview cannot be shown.
func waitForPreview(ctx context.Context, socketPath, thunkPath string) error {
	if err := codegen.WaitForReady(ctx, socketPath); err != nil {
		return fmt.Errorf("wait for ready: %w", err)
	}
	if err := codegen.SendReloadCommand(ctx, socketPath, thunkPath); err != nil {
		return fmt.Errorf("initial reload: %w", err)
	}
	return nil
}

// reportPreviewFailure tells the user of watch and serve that the preview is not shown.
// The session goes on, because the user fixes the cause by editing the source.
func reportPreviewFailure(ctx context.Context, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Preview failed: %v\n", err)
}

// makeWritable adds owner write permission to every file and directory under root.
func makeWritable(root string) {
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.Mode().Perm()&0o200 == 0 {
			_ = os.Chmod(path, info.Mode().Perm()|0o200)
		}
		return nil
	})
}
