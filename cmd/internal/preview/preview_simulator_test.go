package preview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
)

// --- Fake AppRunner ---

type fakeAppRunner struct {
	terminateErr error
	installErr   error
	launchErr    error

	// Captured args for assertions.
	terminateDevice    string
	terminateBundleID  string
	terminateDeviceSet string
	installDevice      string
	installAppPath     string
	installDeviceSet   string
	launchDevice       string
	launchBundleID     string
	launchDeviceSet    string
	launchEnv          map[string]string
	launchArgs         []string

	// Optional callback invoked on Launch for test observation.
	onLaunch func()

	// startOver is called by StartOver; nil means that nothing was reused.
	startOver func() (bool, error)
}

func (f *fakeAppRunner) StartOver(context.Context) (bool, error) {
	if f.startOver == nil {
		return false, nil
	}
	return f.startOver()
}

func (f *fakeAppRunner) Terminate(_ context.Context, device, bundleID, deviceSetPath string) error {
	f.terminateDevice = device
	f.terminateBundleID = bundleID
	f.terminateDeviceSet = deviceSetPath
	return f.terminateErr
}

func (f *fakeAppRunner) Install(_ context.Context, device, appPath, deviceSetPath string) error {
	f.installDevice = device
	f.installAppPath = appPath
	f.installDeviceSet = deviceSetPath
	return f.installErr
}

func (f *fakeAppRunner) Launch(_ context.Context, device, bundleID, deviceSetPath string, env map[string]string, args []string) (int, error) {
	f.launchDevice = device
	f.launchBundleID = bundleID
	f.launchDeviceSet = deviceSetPath
	f.launchEnv = env
	f.launchArgs = args
	if f.onLaunch != nil {
		f.onLaunch()
	}
	return 0, f.launchErr
}

// --- Fake FileCopier ---

type fakeFileCopier struct {
	copyDirErr error
	copySrc    string
	copyDst    string
}

func (f *fakeFileCopier) CopyDir(_ context.Context, src, dst string) error {
	f.copySrc = src
	f.copyDst = dst
	if f.copyDirErr != nil {
		return f.copyDirErr
	}
	// Simulate a real copy by creating the destination directory.
	return os.MkdirAll(dst, 0o755)
}

// --- terminateApp tests ---

func TestTerminateApp_Success(t *testing.T) {
	t.Parallel()

	ar := &fakeAppRunner{}
	bs := &build.Settings{BundleID: "axe.com.example.TestModule"}

	terminateApp(context.Background(), bs, "device-uuid", "/device/set", ar)

	if ar.terminateDevice != "device-uuid" {
		t.Errorf("terminateDevice = %q, want %q", ar.terminateDevice, "device-uuid")
	}
	if ar.terminateBundleID != "axe.com.example.TestModule" {
		t.Errorf("terminateBundleID = %q, want %q", ar.terminateBundleID, "axe.com.example.TestModule")
	}
	if ar.terminateDeviceSet != "/device/set" {
		t.Errorf("terminateDeviceSet = %q, want %q", ar.terminateDeviceSet, "/device/set")
	}
}

func TestTerminateApp_ErrorDoesNotPanic(t *testing.T) {
	t.Parallel()

	// terminateApp logs errors but does not return them (app may not be running).
	ar := &fakeAppRunner{terminateErr: errors.New("app not running")}
	bs := &build.Settings{BundleID: "axe.com.example.TestModule"}

	// Should not panic or fail.
	terminateApp(context.Background(), bs, "device-uuid", "", ar)
}

// --- stageAppBundle tests ---

func TestStageAppBundle_Success(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	productsDir := filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator")
	appDir := filepath.Join(productsDir, "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bs := &build.Settings{
		ModuleName:       "TestModule",
		AppBundleName:    "TestModule.app",
		BuiltProductsDir: productsDir,
	}
	stagingDir := filepath.Join(t.TempDir(), "staging")
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     stagingDir,
	}
	fc := &fakeFileCopier{}

	stagedPath, err := stageAppBundle(context.Background(), bs, dirs, fc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify staged path is under staging dir.
	if !strings.HasPrefix(stagedPath, stagingDir) {
		t.Errorf("stagedPath = %q, want prefix %q", stagedPath, stagingDir)
	}

	// Verify the app name is preserved.
	if filepath.Base(stagedPath) != "TestModule.app" {
		t.Errorf("stagedPath base = %q, want %q", filepath.Base(stagedPath), "TestModule.app")
	}

	// Verify FileCopier was called with correct src.
	if fc.copySrc != appDir {
		t.Errorf("copySrc = %q, want %q", fc.copySrc, appDir)
	}
}

func TestStageAppBundle_AppNotFound(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	bs := &build.Settings{
		ModuleName:       "NoSuchModule",
		AppBundleName:    "NoSuchModule.app",
		BuiltProductsDir: filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator"),
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     filepath.Join(t.TempDir(), "staging"),
	}
	fc := &fakeFileCopier{}

	_, err := stageAppBundle(context.Background(), bs, dirs, fc)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "app bundle not found") {
		t.Errorf("error = %q, want to contain 'app bundle not found'", err.Error())
	}
}

func TestStageAppBundle_CopyError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	productsDir := filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator")
	appDir := filepath.Join(productsDir, "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bs := &build.Settings{
		ModuleName:       "TestModule",
		AppBundleName:    "TestModule.app",
		BuiltProductsDir: productsDir,
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     filepath.Join(t.TempDir(), "staging"),
	}
	fc := &fakeFileCopier{copyDirErr: errors.New("disk full")}

	_, err := stageAppBundle(context.Background(), bs, dirs, fc)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "copying app bundle to staging") {
		t.Errorf("error = %q, want to contain 'copying app bundle to staging'", err.Error())
	}
}

// --- installApp tests ---

func TestInstallApp_Success(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	productsDir := filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator")
	appDir := filepath.Join(productsDir, "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bs := &build.Settings{
		ModuleName:       "TestModule",
		AppBundleName:    "TestModule.app",
		BundleID:         "axe.com.example.TestModule",
		BuiltProductsDir: productsDir,
	}
	stagingDir := filepath.Join(t.TempDir(), "staging")
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     stagingDir,
	}
	ar := &fakeAppRunner{}
	fc := &fakeFileCopier{}

	stagedAppPath, err := installApp(context.Background(), bs, dirs, "device-uuid", "/device/set", ar, fc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify install was called with the staged path.
	if ar.installAppPath != stagedAppPath {
		t.Errorf("installAppPath = %q, want %q", ar.installAppPath, stagedAppPath)
	}
	if ar.installDevice != "device-uuid" {
		t.Errorf("installDevice = %q, want %q", ar.installDevice, "device-uuid")
	}
	if ar.installDeviceSet != "/device/set" {
		t.Errorf("installDeviceSet = %q, want %q", ar.installDeviceSet, "/device/set")
	}
}

func TestInstallApp_InstallError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	productsDir := filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator")
	appDir := filepath.Join(productsDir, "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bs := &build.Settings{
		ModuleName:       "TestModule",
		AppBundleName:    "TestModule.app",
		BundleID:         "axe.com.example.TestModule",
		BuiltProductsDir: productsDir,
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     filepath.Join(t.TempDir(), "staging"),
	}
	ar := &fakeAppRunner{installErr: errors.New("simctl install failed")}
	fc := &fakeFileCopier{}

	_, err := installApp(context.Background(), bs, dirs, "device-uuid", "", ar, fc)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "install") {
		t.Errorf("error = %q, want to contain 'install'", err.Error())
	}
}

func TestInstallApp_StageError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	// No app bundle exists -> stageAppBundle will fail.
	bs := &build.Settings{
		ModuleName:       "MissingModule",
		AppBundleName:    "MissingModule.app",
		BuiltProductsDir: filepath.Join(tmpDir, "Build", "Products", "Debug-iphonesimulator"),
	}
	dirs := previewDirs{
		ProjectDirs: build.ProjectDirs{Build: tmpDir},
		Staging:     filepath.Join(t.TempDir(), "staging"),
	}
	ar := &fakeAppRunner{}
	fc := &fakeFileCopier{}

	_, err := installApp(context.Background(), bs, dirs, "device-uuid", "", ar, fc)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	// Install should not have been called since staging failed.
	if ar.installAppPath != "" {
		t.Error("Install should not be called when staging fails")
	}
}

// --- showPreview tests ---

func TestShowPreview_StartsOver(t *testing.T) {
	t.Parallel()

	launchErr := errors.New("simctl launch failed")
	tests := []struct {
		name         string
		launchErrs   []error  // per launch
		responses    []string // of the loader, per mount request
		reused       bool
		startOverErr error

		wantLaunches   int
		wantStartOvers int
		wantLaunched   bool
		wantErr        string
		wantHangs      bool // the error says that the simulator does not answer now
	}{
		{
			name:         "shown at once",
			responses:    []string{"OK"},
			reused:       true,
			wantLaunches: 1, wantLaunched: true,
		},
		{
			name:         "simulator cannot launch the app",
			launchErrs:   []error{launchErr},
			responses:    []string{"OK"},
			reused:       true,
			wantLaunches: 2, wantStartOvers: 1, wantLaunched: true,
		},
		{
			name:         "app fails",
			responses:    []string{"ERR:symbol not found", "OK"},
			reused:       true,
			wantLaunches: 2, wantStartOvers: 1, wantLaunched: true,
		},
		{
			name:         "preview cannot be shown, which fresh ones would not change",
			responses:    []string{"PREVIEW_ERR:not available"},
			reused:       true,
			wantLaunches: 1, wantLaunched: true, wantErr: "not available",
		},
		{
			name:         "nothing was reused",
			launchErrs:   []error{launchErr},
			wantLaunches: 1, wantStartOvers: 1, wantErr: "simctl launch failed",
		},
		{
			name:         "fails again",
			responses:    []string{"ERR:first", "ERR:second"},
			reused:       true,
			wantLaunches: 2, wantStartOvers: 1, wantLaunched: true, wantErr: "second",
		},
		{
			name:         "simulator does not come back",
			launchErrs:   []error{launchErr},
			reused:       true,
			startOverErr: errors.New("boot failed"),
			wantLaunches: 1, wantStartOvers: 1, wantErr: "boot failed",
		},
		{
			name:         "simulator that hung comes back, but the installation fails",
			launchErrs:   []error{simruntime.ErrNoAnswer},
			reused:       true,
			startOverErr: errors.New("install failed"),
			wantLaunches: 1, wantStartOvers: 1, wantErr: "install failed",
		},
		{
			name:         "simulator hangs again",
			launchErrs:   []error{launchErr},
			reused:       true,
			startOverErr: simruntime.ErrNoAnswer,
			wantLaunches: 1, wantStartOvers: 1, wantErr: "no answer", wantHangs: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// A Unix socket path must be short, so t.TempDir() is not usable.
			dir, err := os.MkdirTemp("", "axe")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			socket := filepath.Join(dir, "s.sock")
			responses := make(chan string, len(tt.responses))
			for _, response := range tt.responses {
				responses <- response
			}
			startFakeSocketCustom(t, socket, func(conn net.Conn) {
				if bufio.NewScanner(conn).Scan() {
					_, _ = fmt.Fprintln(conn, <-responses)
				}
			})

			launches, startOvers := 0, 0
			app := &fakeAppRunner{}
			app.onLaunch = func() {
				app.launchErr = nil
				if launches < len(tt.launchErrs) {
					app.launchErr = tt.launchErrs[launches]
				}
				launches++
			}
			app.startOver = func() (bool, error) {
				startOvers++
				return tt.reused, tt.startOverErr
			}

			launched, err := showPreview(t.Context(), &build.Settings{}, injection{}, "/tmp/thunk.dylib", socket, "", "", app)
			if launched != tt.wantLaunched || launches != tt.wantLaunches || startOvers != tt.wantStartOvers {
				t.Errorf("launched = %v, launches = %d, start overs = %d; want %v, %d, %d",
					launched, launches, startOvers, tt.wantLaunched, tt.wantLaunches, tt.wantStartOvers)
			}
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			if hangs := errors.Is(err, simruntime.ErrNoAnswer); hangs != tt.wantHangs {
				t.Errorf("error = %v: blames the simulator = %v, want %v", err, hangs, tt.wantHangs)
			}
		})
	}
}

// Without this, the user would get a picture of the logged-out app and no explanation.
func TestShowPreview_ReportsValuesThatTheAppCannotStore(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("", "axe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	loader, storage := filepath.Join(dir, "s.sock"), filepath.Join(dir, "s.app")
	startFakeWatchSocket(t, loader)
	startFakeSocketCustom(t, storage, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
		_, _ = fmt.Fprint(conn, `<plist version="1.0"><dict><key>error</key><string>keychain[0]: no entitlement</string></dict></plist>`)
	})

	app := &fakeAppRunner{startOver: func() (bool, error) {
		t.Error("started over, which cannot help")
		return true, nil
	}}
	for values, wantErr := range map[bool]string{true: "keychain[0]: no entitlement", false: ""} {
		inj := injection{libraries: []string{"loader.dylib"}, storage: &hookedStorage{socket: storage, values: values}}
		launched, err := showPreview(t.Context(), &build.Settings{}, inj, "/tmp/thunk.dylib", loader, "", "", app)
		if wantErr == "" {
			if !launched || err != nil {
				t.Errorf("without values: launched = %v, %v", launched, err)
			}
		} else if launched || err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("launched = %v, %v, want %q", launched, err, wantErr)
		}
	}
}

// --- launchWithHotReload tests ---

func TestLaunchWithHotReload_Success(t *testing.T) {
	t.Parallel()

	ar := &fakeAppRunner{}
	bs := &build.Settings{BundleID: "axe.com.example.TestModule"}

	_, err := launchWithHotReload(
		context.Background(), bs,
		injection{libraries: []string{"/path/to/loader.dylib"}}, "/path/to/thunk.dylib", "/path/to/socket.sock",
		"device-uuid", "/device/set",
		ar,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify device and bundle ID.
	if ar.launchDevice != "device-uuid" {
		t.Errorf("launchDevice = %q, want %q", ar.launchDevice, "device-uuid")
	}
	if ar.launchBundleID != "axe.com.example.TestModule" {
		t.Errorf("launchBundleID = %q, want %q", ar.launchBundleID, "axe.com.example.TestModule")
	}
	if ar.launchDeviceSet != "/device/set" {
		t.Errorf("launchDeviceSet = %q, want %q", ar.launchDeviceSet, "/device/set")
	}

	// Verify DYLD_INSERT_LIBRARIES contains both loader and thunk.
	insertLibs := ar.launchEnv["SIMCTL_CHILD_DYLD_INSERT_LIBRARIES"]
	if !strings.Contains(insertLibs, "/path/to/loader.dylib") {
		t.Errorf("DYLD_INSERT_LIBRARIES = %q, want to contain loader path", insertLibs)
	}
	if !strings.Contains(insertLibs, "/path/to/thunk.dylib") {
		t.Errorf("DYLD_INSERT_LIBRARIES = %q, want to contain thunk path", insertLibs)
	}

	// Verify socket path env var.
	socketPath := ar.launchEnv["SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH"]
	if socketPath != "/path/to/socket.sock" {
		t.Errorf("socket path = %q, want %q", socketPath, "/path/to/socket.sock")
	}

	// Verify SwiftUI debug flag.
	debugFlag := ar.launchEnv["SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG"]
	if debugFlag != "287" {
		t.Errorf("SWIFTUI_VIEW_DEBUG = %q, want %q", debugFlag, "287")
	}
}

func TestLaunchWithHotReload_Error(t *testing.T) {
	t.Parallel()

	ar := &fakeAppRunner{launchErr: errors.New("simctl launch failed")}
	bs := &build.Settings{BundleID: "axe.com.example.TestModule"}

	_, err := launchWithHotReload(
		context.Background(), bs,
		injection{libraries: []string{"/path/to/loader.dylib"}}, "/path/to/thunk.dylib", "/path/to/socket.sock",
		"device-uuid", "",
		ar,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestLaunchWithHotReload_Environment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		inj  injection
		want map[string]string
	}{
		{
			name: "loader only",
			inj:  injection{libraries: []string{"/loader.dylib"}},
			want: map[string]string{
				"SIMCTL_CHILD_DYLD_INSERT_LIBRARIES":   "/loader.dylib:/thunk.dylib",
				"SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH": "/socket.sock",
				"SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG":      "287",
			},
		},
		{
			name: "a second library with a variable",
			inj:  injection{libraries: []string{"/loader.dylib", "/hoge.dylib"}, env: map[string]string{"HOGE": "1"}},
			want: map[string]string{
				"SIMCTL_CHILD_DYLD_INSERT_LIBRARIES":   "/loader.dylib:/hoge.dylib:/thunk.dylib",
				"SIMCTL_CHILD_AXE_PREVIEW_SOCKET_PATH": "/socket.sock",
				"SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG":      "287",
				"SIMCTL_CHILD_HOGE":                    "1",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ar := &fakeAppRunner{}
			bs := &build.Settings{BundleID: "axe.com.example.TestModule"}
			if _, err := launchWithHotReload(context.Background(), bs, tt.inj, "/thunk.dylib", "/socket.sock", "device-uuid", "", ar); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !maps.Equal(ar.launchEnv, tt.want) {
				t.Errorf("launch env = %v, want %v", ar.launchEnv, tt.want)
			}
		})
	}
}

// --- rewriteInfoPlist tests ---

func TestRewriteInfoPlist_OverwritesBundleFields(t *testing.T) {
	t.Parallel()

	// plist.Marshal is used in production; we test with a minimal XML plist.
	tmpDir := t.TempDir()
	plistPath := filepath.Join(tmpDir, "Info.plist")

	// Write a minimal valid plist.
	plistContent := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>com.example.original</string>
	<key>CFBundleDisplayName</key>
	<string>OriginalApp</string>
	<key>CFBundleVersion</key>
	<string>1.0</string>
</dict>
</plist>`
	if err := os.WriteFile(plistPath, []byte(plistContent), 0o600); err != nil {
		t.Fatal(err)
	}

	rewriteInfoPlist(plistPath, "axe.com.example.TestModule", "axe TestModule")

	// Read back and verify.
	data, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("failed to read plist: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "axe.com.example.TestModule") {
		t.Error("plist should contain rewritten bundle ID")
	}
	if !strings.Contains(content, "axe TestModule") {
		t.Error("plist should contain rewritten display name")
	}
	// Original bundle version should be preserved.
	if !strings.Contains(content, "1.0") {
		t.Error("plist should preserve other keys like CFBundleVersion")
	}
}

func TestRewriteInfoPlist_MissingFile(t *testing.T) {
	t.Parallel()

	// rewriteInfoPlist logs warnings but does not panic on missing file.
	plistPath := filepath.Join(t.TempDir(), "nonexistent.plist")
	rewriteInfoPlist(plistPath, "axe.com.example.TestModule", "axe TestModule")
	// No assertion needed -- we just verify it doesn't panic.
}

func TestRewriteInfoPlist_InvalidPlist(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	plistPath := filepath.Join(tmpDir, "Info.plist")
	if err := os.WriteFile(plistPath, []byte("not a valid plist"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Should not panic on invalid plist.
	rewriteInfoPlist(plistPath, "axe.com.example.TestModule", "axe TestModule")
}

func TestRewriteEmbeddedAppExtensionBundleIDs(t *testing.T) {
	t.Parallel()

	appDir := filepath.Join(t.TempDir(), "TestModule.app")
	shareExtensionDir := filepath.Join(appDir, "PlugIns", "ShareExtension.appex")
	unrelatedExtensionDir := filepath.Join(appDir, "PlugIns", "Unrelated.appex")
	if err := os.MkdirAll(shareExtensionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unrelatedExtensionDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sharePlistPath := filepath.Join(shareExtensionDir, "Info.plist")
	unrelatedPlistPath := filepath.Join(unrelatedExtensionDir, "Info.plist")
	sharePlist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>com.example.TestModule.ShareExtension</string>
</dict>
</plist>`
	unrelatedPlist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>com.other.UnrelatedExtension</string>
</dict>
</plist>`
	if err := os.WriteFile(sharePlistPath, []byte(sharePlist), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelatedPlistPath, []byte(unrelatedPlist), 0o600); err != nil {
		t.Fatal(err)
	}

	rewriteEmbeddedAppExtensionBundleIDs(appDir, "com.example.TestModule", "axe.com.example.TestModule")

	shareData, err := os.ReadFile(sharePlistPath)
	if err != nil {
		t.Fatalf("failed to read share extension plist: %v", err)
	}
	unrelatedData, err := os.ReadFile(unrelatedPlistPath)
	if err != nil {
		t.Fatalf("failed to read unrelated extension plist: %v", err)
	}

	if !strings.Contains(string(shareData), "axe.com.example.TestModule.ShareExtension") {
		t.Error("share extension bundle ID should be rewritten with axe prefix")
	}
	if !strings.Contains(string(unrelatedData), "com.other.UnrelatedExtension") {
		t.Error("unrelated extension bundle ID should be preserved")
	}
}
