package build

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// --- Fake Runner ---

type fakeRunner struct {
	fetchOutput []byte
	fetchErr    error
	buildOutput []byte
	buildErr    error

	// Captured args for assertions.
	fetchArgs []string
	buildArgs []string
}

func (f *fakeRunner) FetchBuildSettings(_ context.Context, args []string) ([]byte, error) {
	f.fetchArgs = args
	return f.fetchOutput, f.fetchErr
}

func (f *fakeRunner) Build(_ context.Context, args []string) ([]byte, error) {
	f.buildArgs = args
	return f.buildOutput, f.buildErr
}

// --- FetchSettings tests ---

func TestFetchSettings_ParsesAllFields(t *testing.T) {
	t.Parallel()

	output := `Build settings for action build and target Test-Module:
    FULL_PRODUCT_NAME = Test Module.app
    PRODUCT_MODULE_NAME = TestModule
    PRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule
    IPHONEOS_DEPLOYMENT_TARGET = 17.0
    SWIFT_VERSION = 5.0
    TARGET_NAME = Test-Module
    OTHER_SETTING = ignored
`
	r := &fakeRunner{fetchOutput: []byte(output)}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	bs, err := FetchSettings(context.Background(), pc, dirs, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if bs.TargetName != "Test-Module" {
		t.Errorf("TargetName = %q, want %q", bs.TargetName, "Test-Module")
	}
	if bs.ModuleName != "TestModule" {
		t.Errorf("ModuleName = %q, want %q", bs.ModuleName, "TestModule")
	}
	if bs.AppBundleName != "Test Module.app" {
		t.Errorf("AppBundleName = %q, want %q", bs.AppBundleName, "Test Module.app")
	}
	if bs.OriginalBundleID != "com.example.TestModule" {
		t.Errorf("OriginalBundleID = %q, want %q", bs.OriginalBundleID, "com.example.TestModule")
	}
	if bs.BundleID != "axe.com.example.TestModule" {
		t.Errorf("BundleID = %q, want %q", bs.BundleID, "axe.com.example.TestModule")
	}
	if bs.DeploymentTarget != "17.0" {
		t.Errorf("DeploymentTarget = %q, want %q", bs.DeploymentTarget, "17.0")
	}
	if bs.SwiftVersion != "5.0" {
		t.Errorf("SwiftVersion = %q, want %q", bs.SwiftVersion, "5.0")
	}
}

func TestFetchSettings_SwiftFlags(t *testing.T) {
	t.Parallel()

	const required = "TARGET_NAME = TestModule\nFULL_PRODUCT_NAME = TestModule.app\nPRODUCT_MODULE_NAME = TestModule\nPRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule\nIPHONEOS_DEPLOYMENT_TARGET = 17.0\n"
	const noRegex = "SWIFT_ENABLE_BARE_SLASH_REGEX = NO\n"
	tests := []struct {
		name     string
		settings string
		want     []string
	}{
		{"defaults", "", []string{"-enable-bare-slash-regex"}},
		{
			"custom", "SWIFT_ACTIVE_COMPILATION_CONDITIONS = DEBUG HOGE\nOTHER_SWIFT_FLAGS = -DFUGA -Xfrontend -debug\nSWIFT_ENABLE_BARE_SLASH_REGEX = NO\n",
			[]string{"-D", "DEBUG", "-D", "HOGE", "-DFUGA"},
		},
		{
			"approachable concurrency", noRegex + "SWIFT_APPROACHABLE_CONCURRENCY = YES\nSWIFT_DEFAULT_ACTOR_ISOLATION = MainActor\n",
			[]string{
				"-enable-upcoming-feature", "DisableOutwardActorInference",
				"-enable-upcoming-feature", "GlobalActorIsolatedTypesUsability",
				"-enable-upcoming-feature", "InferSendableFromCaptures",
				"-enable-upcoming-feature", "InferIsolatedConformances",
				"-enable-upcoming-feature", "NonisolatedNonsendingByDefault",
				"-default-isolation", "MainActor",
			},
		},
		{
			"features override approachable concurrency", noRegex + `SWIFT_APPROACHABLE_CONCURRENCY = YES
SWIFT_UPCOMING_FEATURE_DISABLE_OUTWARD_ACTOR_ISOLATION = NO
SWIFT_UPCOMING_FEATURE_GLOBAL_ACTOR_ISOLATED_TYPES_USABILITY = NO
SWIFT_UPCOMING_FEATURE_INFER_SENDABLE_FROM_CAPTURES = NO
SWIFT_UPCOMING_FEATURE_NONISOLATED_NONSENDING_BY_DEFAULT = MIGRATE
`,
			[]string{"-enable-upcoming-feature", "InferIsolatedConformances"},
		},
		{
			"single features", noRegex + `SWIFT_APPROACHABLE_CONCURRENCY = NO
SWIFT_UPCOMING_FEATURE_NONISOLATED_NONSENDING_BY_DEFAULT = YES
SWIFT_UPCOMING_FEATURE_FORWARD_TRAILING_CLOSURES = YES
OTHER_SWIFT_FLAGS = -enable-upcoming-feature ImplicitOpenExistentials
`,
			[]string{
				"-enable-upcoming-feature", "NonisolatedNonsendingByDefault",
				"-enable-upcoming-feature", "ForwardTrailingClosures",
				"-enable-upcoming-feature", "ImplicitOpenExistentials",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{fetchOutput: []byte(required + tt.settings)}
			pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
			bs, err := FetchSettings(context.Background(), pc, ProjectDirs{Build: t.TempDir()}, r)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(bs.SwiftFlags, tt.want) {
				t.Errorf("SwiftFlags = %v, want %v", bs.SwiftFlags, tt.want)
			}
			if bs.SwiftFlagsModule != "TestModule" {
				t.Errorf("SwiftFlagsModule = %q, want TestModule", bs.SwiftFlagsModule)
			}
		})
	}
}

func TestFetchSettings_BuiltProductsDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		configuration string
		wantSuffix    string
	}{
		{
			name:          "default configuration",
			configuration: "",
			wantSuffix:    "Build/Products/Debug-iphonesimulator",
		},
		{
			name:          "explicit configuration",
			configuration: "Release",
			wantSuffix:    "Build/Products/Release-iphonesimulator",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeRunner{fetchOutput: []byte(validOutput)}
			pc := ProjectConfig{
				Project:       "/tmp/TestProject.xcodeproj",
				Scheme:        "TestScheme",
				Configuration: tt.configuration,
			}
			dirs := ProjectDirs{Build: "/tmp/build"}

			bs, err := FetchSettings(context.Background(), pc, dirs, r)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !strings.HasSuffix(bs.BuiltProductsDir, tt.wantSuffix) {
				t.Errorf("BuiltProductsDir = %q, want suffix %q", bs.BuiltProductsDir, tt.wantSuffix)
			}
		})
	}
}

func TestFetchSettings_MissingFields(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"TARGET_NAME",
		"PRODUCT_MODULE_NAME",
		"FULL_PRODUCT_NAME",
		"PRODUCT_BUNDLE_IDENTIFIER",
		"IPHONEOS_DEPLOYMENT_TARGET",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()

			var output strings.Builder
			for line := range strings.Lines(validOutput) {
				if !strings.Contains(line, key+" = ") {
					output.WriteString(line)
				}
			}
			r := &fakeRunner{fetchOutput: []byte(output.String())}
			pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
			dirs := ProjectDirs{Build: t.TempDir()}

			_, err := FetchSettings(context.Background(), pc, dirs, r)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if want := key + " not found"; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want to contain %q", err.Error(), want)
			}
		})
	}
}

// xcodebuild prints each value on one line, whatever its length, and sorts the
// settings by name. So a long OTHER_* value comes before the PRODUCT_* ones.
func TestFetchSettings_LongLine(t *testing.T) {
	t.Parallel()

	output := "    OTHER_SWIFT_FLAGS = " + strings.Repeat("-DHOGE ", 100_000) + "\n" + validOutput
	r := &fakeRunner{fetchOutput: []byte(output)}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	bs, err := FetchSettings(context.Background(), pc, dirs, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bs.ModuleName != "TestModule" {
		t.Errorf("ModuleName = %q, want %q", bs.ModuleName, "TestModule")
	}
}

// xcodebuild prints one section per target of the scheme, in the order of the scheme.
func TestFetchSettings_SeveralTargets(t *testing.T) {
	t.Parallel()

	const app = "Build settings for action build and target TestModule:\n" + validOutput
	const framework = `Build settings for action build and target Fuga:
    FULL_PRODUCT_NAME = Fuga.framework
    IPHONEOS_DEPLOYMENT_TARGET = 16.0
    PRODUCT_BUNDLE_IDENTIFIER = com.example.Fuga
    PRODUCT_MODULE_NAME = Fuga
    TARGET_NAME = Fuga
`
	const aggregate = `Build settings for action build and target Lint:
    IPHONEOS_DEPLOYMENT_TARGET = 16.0
    PRODUCT_NAME =
    TARGET_NAME = Lint
`
	testModule := Settings{TargetName: "TestModule", ModuleName: "TestModule", AppBundleName: "TestModule.app", DeploymentTarget: "17.0"}
	fuga := Settings{TargetName: "Fuga", ModuleName: "Fuga", AppBundleName: "Fuga.framework", DeploymentTarget: "16.0"}

	tests := []struct {
		name   string
		output string
		want   Settings
	}{
		{"aggregate after app", app + aggregate, testModule},
		{"aggregate before app", aggregate + app, testModule},
		{"framework after app", app + framework, testModule},
		{"no app", framework + aggregate, fuga},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeRunner{fetchOutput: []byte(tt.output)}
			pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
			bs, err := FetchSettings(context.Background(), pc, ProjectDirs{Build: t.TempDir()}, r)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := Settings{TargetName: bs.TargetName, ModuleName: bs.ModuleName, AppBundleName: bs.AppBundleName, DeploymentTarget: bs.DeploymentTarget}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("settings = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFetchSettings_SwiftVersionOptional(t *testing.T) {
	t.Parallel()

	// SwiftVersion is not required; FetchSettings should succeed without it.
	r := &fakeRunner{fetchOutput: []byte(validOutput)}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	bs, err := FetchSettings(context.Background(), pc, dirs, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bs.SwiftVersion != "" {
		t.Errorf("SwiftVersion = %q, want empty", bs.SwiftVersion)
	}
}

func TestFetchSettings_RunnerError(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{
		fetchOutput: []byte("error output"),
		fetchErr:    errors.New("exit status 1"),
	}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	_, err := FetchSettings(context.Background(), pc, dirs, r)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "xcodebuild -showBuildSettings failed") {
		t.Errorf("error = %q, want to contain xcodebuild failure message", err.Error())
	}
}

func TestFetchSettings_PassesCorrectArgs(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{fetchOutput: []byte(validOutput)}
	pc := ProjectConfig{
		Workspace: "/tmp/TestWorkspace.xcworkspace",
		Scheme:    "TestScheme",
	}
	dirs := ProjectDirs{Build: t.TempDir()}

	_, err := FetchSettings(context.Background(), pc, dirs, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify args contain workspace flag.
	args := strings.Join(r.fetchArgs, " ")
	if !strings.Contains(args, "-workspace") {
		t.Errorf("fetchArgs = %v, want to contain -workspace", r.fetchArgs)
	}
	if !strings.Contains(args, "-showBuildSettings") {
		t.Errorf("fetchArgs = %v, want to contain -showBuildSettings", r.fetchArgs)
	}
}

// --- Prepare tests ---

func TestPrepare_Success(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{
		fetchOutput: []byte(validOutput),
		buildOutput: []byte("BUILD SUCCEEDED"),
	}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	result, err := Prepare(context.Background(), pc, dirs, false, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Settings.ModuleName != "TestModule" {
		t.Errorf("ModuleName = %q, want %q", result.Settings.ModuleName, "TestModule")
	}
	if !result.Built {
		t.Error("Built = false, want true")
	}
	if len(r.buildArgs) == 0 {
		t.Error("Build was not called")
	}
}

func TestPrepare_ReuseBuild(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dirs := ProjectDirs{Build: root}

	// Create .app so HasPreviousBuild returns true.
	appDir := filepath.Join(root, "Build", "Products", "Debug-iphonesimulator", "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	r := &fakeRunner{fetchOutput: []byte(validOutput)}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}

	result, err := Prepare(context.Background(), pc, dirs, true, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Built {
		t.Error("Built = true, want false (should reuse)")
	}
	if len(r.buildArgs) != 0 {
		t.Error("Build should not have been called when reusing")
	}
}

// Xcode names the intermediates directory after the target and the app after the product.
// Neither has to match the module name, which cannot contain characters such as "-" or "[".
func TestPrepare_NamesDifferFromModule(t *testing.T) {
	t.Parallel()

	dirs := ProjectDirs{Build: t.TempDir()}
	writeFile(t, filepath.Join(dirs.Build, "Build", "Products", "Debug-iphonesimulator", "Hoge [Dev].app", "Info.plist"), "")
	moduleMap := writeFile(t, filepath.Join(t.TempDir(), "CHoge.modulemap"), "module CHoge {}")
	objects := filepath.Join(dirs.Build, "Build", "Intermediates.noindex",
		"TestProject.build", "Debug-iphonesimulator", "Hoge-App [Dev].build", "Objects-normal", "arm64")
	writeFile(t, filepath.Join(objects, "arguments-abc123.resp"), "-fmodule-map-file="+moduleMap)

	r := &fakeRunner{fetchOutput: []byte(`    FULL_PRODUCT_NAME = Hoge [Dev].app
    IPHONEOS_DEPLOYMENT_TARGET = 17.0
    PRODUCT_BUNDLE_IDENTIFIER = com.example.hoge-app
    PRODUCT_MODULE_NAME = Hoge__Dev_
    TARGET_NAME = Hoge-App [Dev]
`)}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}

	result, err := Prepare(context.Background(), pc, dirs, true, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Built {
		t.Error("Built = true, want false (should reuse)")
	}
	if got, want := result.Settings.ExtraModuleMapFiles, []string{moduleMap}; !slices.Equal(got, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", got, want)
	}
}

func TestPrepare_FetchError(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{
		fetchOutput: []byte("error"),
		fetchErr:    errors.New("exit status 1"),
	}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	_, err := Prepare(context.Background(), pc, dirs, false, r)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "xcodebuild -showBuildSettings failed") {
		t.Errorf("error = %q, want to contain fetch failure message", err.Error())
	}
}

func TestPrepare_BuildError(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{
		fetchOutput: []byte(validOutput),
		buildOutput: []byte("BUILD FAILED"),
		buildErr:    errors.New("exit status 65"),
	}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	_, err := Prepare(context.Background(), pc, dirs, false, r)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "xcodebuild build failed") {
		t.Errorf("error = %q, want to contain build failure message", err.Error())
	}
}

// --- Run tests ---

func TestRun_Success(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{buildOutput: []byte("BUILD SUCCEEDED")}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	err := Run(context.Background(), pc, dirs, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify args contain derivedDataPath.
	args := strings.Join(r.buildArgs, " ")
	if !strings.Contains(args, "-derivedDataPath") {
		t.Errorf("buildArgs should contain -derivedDataPath, got %v", r.buildArgs)
	}
	if !strings.Contains(args, "OTHER_SWIFT_FLAGS") {
		t.Errorf("buildArgs should contain OTHER_SWIFT_FLAGS, got %v", r.buildArgs)
	}
	if !strings.Contains(args, "OTHER_SWIFT_FLAGS=$(inherited)") {
		t.Errorf("buildArgs should preserve inherited OTHER_SWIFT_FLAGS, got %v", r.buildArgs)
	}
	if !slices.Contains(r.buildArgs, "ARCHS=arm64") {
		t.Errorf("buildArgs should build only for arm64, got %v", r.buildArgs)
	}
}

func TestRun_Failure(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{
		buildOutput: []byte("BUILD FAILED"),
		buildErr:    errors.New("exit status 65"),
	}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	dirs := ProjectDirs{Build: t.TempDir()}

	err := Run(context.Background(), pc, dirs, r)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "xcodebuild build failed") {
		t.Errorf("error = %q, want to contain xcodebuild build failure message", err.Error())
	}
}

// --- ExtractCompilerPaths tests ---

func TestExtractCompilerPaths_IncludePaths(t *testing.T) {
	bs, dirs := setupRespFile(t, `-I/path/to/headers
-I/path/to/more/headers
-I
/path/split/across/lines
`)
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 3 {
		t.Fatalf("ExtraIncludePaths count = %d, want 3", len(bs.ExtraIncludePaths))
	}
	if bs.ExtraIncludePaths[0] != "/path/to/headers" {
		t.Errorf("ExtraIncludePaths[0] = %q", bs.ExtraIncludePaths[0])
	}
	if bs.ExtraIncludePaths[2] != "/path/split/across/lines" {
		t.Errorf("ExtraIncludePaths[2] = %q", bs.ExtraIncludePaths[2])
	}
}

func TestExtractCompilerPaths_SkipsHmapAndBuiltProducts(t *testing.T) {
	bs, dirs := setupRespFile(t, `-I/products/Debug-iphonesimulator
-I/path/to/target.hmap
-I/other/headers
`)
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 1 {
		t.Fatalf("ExtraIncludePaths count = %d, want 1", len(bs.ExtraIncludePaths))
	}
	if bs.ExtraIncludePaths[0] != "/other/headers" {
		t.Errorf("ExtraIncludePaths[0] = %q", bs.ExtraIncludePaths[0])
	}
}

func TestExtractCompilerPaths_FrameworkPaths(t *testing.T) {
	bs, dirs := setupRespFile(t, `-F
/products/Debug-iphonesimulator
-F
/products/Debug-iphonesimulator/PackageFrameworks
`)
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraFrameworkPaths) != 1 {
		t.Fatalf("ExtraFrameworkPaths count = %d, want 1", len(bs.ExtraFrameworkPaths))
	}
	if bs.ExtraFrameworkPaths[0] != "/products/Debug-iphonesimulator/PackageFrameworks" {
		t.Errorf("ExtraFrameworkPaths[0] = %q", bs.ExtraFrameworkPaths[0])
	}
}

func TestExtractCompilerPaths_ModuleMapFiles(t *testing.T) {
	dir := t.TempDir()
	first := writeFile(t, filepath.Join(dir, "HogeCore.modulemap"), "module HogeCore {}")
	second := writeFile(t, filepath.Join(dir, "fuga.modulemap"), "module fuga {}")
	missing := filepath.Join(dir, "missing.modulemap")
	bs, dirs := setupRespFile(t, "-fmodule-map-file="+first+"\n-fmodule-map-file="+missing+"\n-fmodule-map-file="+second+"\n")

	ExtractCompilerPaths(context.Background(), bs, dirs)

	// clang fails on a -fmodule-map-file= that does not exist, so it must be dropped.
	if want := []string{first, second}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

func TestExtractCompilerPaths_DeduplicatesIncludePaths(t *testing.T) {
	bs, dirs := setupRespFile(t, `-I/path/to/headers
-I/path/to/headers
-I/path/to/other
`)
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 2 {
		t.Fatalf("ExtraIncludePaths count = %d, want 2", len(bs.ExtraIncludePaths))
	}
}

func TestExtractCompilerPaths_NoRespFile(t *testing.T) {
	bs := &Settings{TargetName: "NoSuchTarget", BuiltProductsDir: "/tmp/none"}
	dirs := ProjectDirs{Build: t.TempDir()}

	// Should not panic or error, just silently return.
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 0 {
		t.Errorf("ExtraIncludePaths should be empty, got %d", len(bs.ExtraIncludePaths))
	}
}

func TestExtractCompilerPaths_IgnoresUnrelatedFlags(t *testing.T) {
	bs, dirs := setupRespFile(t, `-DDEBUG
-sdk
/path/to/sdk
-target
arm64-apple-ios17.0-simulator
-I/real/path
-swift-version
5
`)
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 1 {
		t.Fatalf("ExtraIncludePaths count = %d, want 1", len(bs.ExtraIncludePaths))
	}
}

func TestExtractCompilerPaths_DependencyFileFramework(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	// Place framework inside buildDir so it passes the ownership check.
	frameworkRoot := filepath.Join(dirs.Build, "SourcePackages", "artifacts", "FirebaseCore.framework")
	headersDir := filepath.Join(frameworkRoot, "Headers")
	modulesDir := filepath.Join(frameworkRoot, "Modules")
	if err := os.MkdirAll(headersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(modulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(headersDir, "FirebaseCore.h"), []byte("// header"), 0o644); err != nil {
		t.Fatal(err)
	}
	moduleMapPath := filepath.Join(modulesDir, "module.modulemap")
	if err := os.WriteFile(moduleMapPath, []byte(`framework module FirebaseCore {
  umbrella header "`+filepath.Join(headersDir, "FirebaseCore.h")+`"
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	generatedModuleMapsDir := filepath.Join(dirs.Build, "Build", "Intermediates.noindex", "GeneratedModuleMaps-iphonesimulator")
	if err := os.MkdirAll(generatedModuleMapsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraModuleMapFiles) != 1 || bs.ExtraModuleMapFiles[0] != moduleMapPath {
		t.Fatalf("ExtraModuleMapFiles = %v, want [%q]", bs.ExtraModuleMapFiles, moduleMapPath)
	}
	if !slices.Contains(bs.ExtraFrameworkPaths, filepath.Dir(frameworkRoot)) {
		t.Fatalf("ExtraFrameworkPaths = %v, want to contain %q", bs.ExtraFrameworkPaths, filepath.Dir(frameworkRoot))
	}
	// Framework Headers are resolved via -F, not -I, so headersDir should NOT be in ExtraIncludePaths.
	if !slices.Contains(bs.ExtraIncludePaths, generatedModuleMapsDir) {
		t.Fatalf("ExtraIncludePaths = %v, want to contain generated module maps dir %q", bs.ExtraIncludePaths, generatedModuleMapsDir)
	}
}

func TestExtractCompilerPaths_DependencyFileRelativeUmbrellaPath(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	// Place module inside buildDir so it passes the ownership check.
	moduleMapDir := filepath.Join(dirs.Build, "SourcePackages", "checkouts", "RelativeModule")
	if err := os.MkdirAll(moduleMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moduleMapPath := filepath.Join(moduleMapDir, "module.modulemap")
	headerPath := filepath.Join(moduleMapDir, "shim.h")
	if err := os.WriteFile(headerPath, []byte("// shim"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moduleMapPath, []byte(`module RelativeModule {
  umbrella header "shim.h"
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if !slices.Contains(bs.ExtraModuleMapFiles, moduleMapPath) {
		t.Fatalf("ExtraModuleMapFiles = %v, want to contain %q", bs.ExtraModuleMapFiles, moduleMapPath)
	}
	if !slices.Contains(bs.ExtraIncludePaths, moduleMapDir) {
		t.Fatalf("ExtraIncludePaths = %v, want to contain module map dir %q", bs.ExtraIncludePaths, moduleMapDir)
	}
}

func TestExtractCompilerPaths_DependencyFileIncludesNonSDKPathsOutsideBuildDir(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	moduleMapDir := filepath.Join(t.TempDir(), "GeneratedProject", ".build", "derived", "ModuleMaps", "VendorCAuth")
	if err := os.MkdirAll(moduleMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	includeDir := filepath.Join(t.TempDir(), "GeneratedProject", ".build", "checkouts", "vendor-c-runtime", "vendor-c-auth", "include")
	if err := os.MkdirAll(includeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moduleMapPath := filepath.Join(moduleMapDir, "VendorCAuth.modulemap")
	if err := os.WriteFile(moduleMapPath, []byte(`module VendorCAuth {
  umbrella "`+includeDir+`"
  export *
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if !slices.Contains(bs.ExtraModuleMapFiles, moduleMapPath) {
		t.Fatalf("ExtraModuleMapFiles = %v, want to contain %q", bs.ExtraModuleMapFiles, moduleMapPath)
	}
	if !slices.Contains(bs.ExtraIncludePaths, includeDir) {
		t.Fatalf("ExtraIncludePaths = %v, want to contain %q", bs.ExtraIncludePaths, includeDir)
	}
}

func TestExtractCompilerPaths_DependencyFileHeaderDirective(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	moduleMapDir := filepath.Join(t.TempDir(), "vendor-c-runtime", "config")
	headerDir := filepath.Join(moduleMapDir, "vendor", "common")
	if err := os.MkdirAll(headerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moduleMapPath := filepath.Join(moduleMapDir, "module.modulemap")
	headerPath := filepath.Join(headerDir, "config.h")
	if err := os.WriteFile(headerPath, []byte("// config"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moduleMapPath, []byte(`module VendorCPlatformConfig {
  header "vendor/common/config.h"
  export *
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if !slices.Contains(bs.ExtraModuleMapFiles, moduleMapPath) {
		t.Fatalf("ExtraModuleMapFiles = %v, want to contain %q", bs.ExtraModuleMapFiles, moduleMapPath)
	}
	if !slices.Contains(bs.ExtraIncludePaths, moduleMapDir) {
		t.Fatalf("ExtraIncludePaths = %v, want to contain module map dir %q", bs.ExtraIncludePaths, moduleMapDir)
	}
}

func TestExtractCompilerPaths_DependencyFileSkipsSDKPaths(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	// Create a module map inside buildDir (should be included).
	spmModuleDir := filepath.Join(dirs.Build, "SourcePackages", "checkouts", "some-pkg", "Sources", "CModule")
	if err := os.MkdirAll(spmModuleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spmModuleMapPath := filepath.Join(spmModuleDir, "module.modulemap")
	spmHeaderPath := filepath.Join(spmModuleDir, "shim.h")
	if err := os.WriteFile(spmHeaderPath, []byte("// shim"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spmModuleMapPath, []byte(`module CModule {
  umbrella header "shim.h"
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a module map outside buildDir simulating an SDK framework (should be excluded).
	sdkRoot := filepath.Join(t.TempDir(), "Xcode.app", "Contents", "Developer", "Platforms",
		"iPhoneSimulator.platform", "Developer", "SDKs", "iPhoneSimulator.sdk",
		"System", "Library", "Frameworks", "UIKit.framework")
	sdkModulesDir := filepath.Join(sdkRoot, "Modules")
	sdkHeadersDir := filepath.Join(sdkRoot, "Headers")
	if err := os.MkdirAll(sdkModulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sdkHeadersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sdkModuleMapPath := filepath.Join(sdkModulesDir, "module.modulemap")
	if err := os.WriteFile(sdkModuleMapPath, []byte(`framework module UIKit {
  umbrella header "UIKit.h"
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdkHeadersDir, "UIKit.h"), []byte("// UIKit"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeDependencyFile(t, dirs, spmModuleMapPath, sdkModuleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	// SPM module map (inside buildDir) should be included.
	if !slices.Contains(bs.ExtraModuleMapFiles, spmModuleMapPath) {
		t.Errorf("ExtraModuleMapFiles should contain SPM module map %q, got %v", spmModuleMapPath, bs.ExtraModuleMapFiles)
	}
	if !slices.Contains(bs.ExtraIncludePaths, spmModuleDir) {
		t.Errorf("ExtraIncludePaths should contain SPM include dir %q, got %v", spmModuleDir, bs.ExtraIncludePaths)
	}

	// SDK module map (outside buildDir) should be excluded.
	if slices.Contains(bs.ExtraModuleMapFiles, sdkModuleMapPath) {
		t.Errorf("ExtraModuleMapFiles should NOT contain SDK module map %q", sdkModuleMapPath)
	}
	if slices.Contains(bs.ExtraFrameworkPaths, filepath.Dir(sdkRoot)) {
		t.Errorf("ExtraFrameworkPaths should NOT contain SDK framework path %q", filepath.Dir(sdkRoot))
	}
	for _, p := range bs.ExtraIncludePaths {
		if strings.HasPrefix(p, sdkRoot) {
			t.Errorf("ExtraIncludePaths should NOT contain SDK path %q", p)
		}
	}
}

func TestExtractCompilerPaths_InvalidOutputFileMap(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	writeObjectsFile(t, dirs, "TestModule-OutputFileMap.json", `{invalid`)

	// Should not panic; paths remain empty.
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraModuleMapFiles) != 0 {
		t.Errorf("ExtraModuleMapFiles should be empty, got %v", bs.ExtraModuleMapFiles)
	}
	if len(bs.ExtraIncludePaths) != 0 {
		t.Errorf("ExtraIncludePaths should be empty, got %v", bs.ExtraIncludePaths)
	}
}

func TestExtractCompilerPaths_DependencyFileWithoutModuleMaps(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	writeDependencyFile(t, dirs, "/path/to/HogeView.swift")

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraModuleMapFiles) != 0 {
		t.Errorf("ExtraModuleMapFiles should be empty, got %v", bs.ExtraModuleMapFiles)
	}
}

func TestExtractCompilerPaths_DependencyFileEscapedPath(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	moduleMapPath := writeFile(t, filepath.Join(t.TempDir(), "Hoge App\u3000#1 $x", "module.modulemap"), "module Hoge {}")
	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{moduleMapPath}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

// clang rejects a private module map that comes before its public one, and loads it
// by itself after the public one.
func TestExtractCompilerPaths_DependencyFileSkipsPrivateModuleMap(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	dir := t.TempDir()
	private := writeFile(t, filepath.Join(dir, "module.private.modulemap"), "explicit module Hoge.Private {}")
	public := writeFile(t, filepath.Join(dir, "module.modulemap"), "module Hoge {}")
	writeDependencyFile(t, dirs, private, public)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{public}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

// A whole-module build writes another .d file than an incremental one, and its output
// file map names both.
func TestExtractCompilerPaths_WholeModuleAfterIncrementalBuild(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	dir := t.TempDir()
	old := writeFile(t, filepath.Join(dir, "Old.modulemap"), "module Old {}")
	current := writeFile(t, filepath.Join(dir, "Current.modulemap"), "module Current {}")
	incremental := writeDependencyFile(t, dirs, old)
	setAge(t, incremental, time.Hour)
	wholeModule := writeObjectsFile(t, dirs, "TestModule-primary.d", "TestModule.o : "+current+"\n")
	writeOutputFileMap(t, dirs, map[string]string{
		"emit-module-dependencies": incremental,
		"dependencies":             wholeModule,
	})

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{current}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

// swift-driver never deletes response files, so one of an earlier build stays when the
// arguments drop below the limit (e.g. Swift 6.3 raised it).
func TestExtractCompilerPaths_StaleRespFile(t *testing.T) {
	dir := t.TempDir()
	kept := writeFile(t, filepath.Join(dir, "Kept.modulemap"), "module Kept {}")
	added := writeFile(t, filepath.Join(dir, "Added.modulemap"), "module Added {}")
	removed := filepath.Join(dir, "Removed.modulemap")
	bs, dirs := setupRespFile(t, "-fmodule-map-file="+removed+"\n-fmodule-map-file="+kept+"\n")
	setAge(t, filepath.Join(objectsDir(dirs), "arguments-abc123.resp"), time.Hour)
	writeDependencyFile(t, dirs, kept, added)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{kept, added}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

// Passing both definitions of a module would fail with "redefinition of module".
func TestExtractCompilerPaths_StaleRespFileWithMovedModule(t *testing.T) {
	dir := t.TempDir()
	// Submodules may share a name.
	const types = "  explicit module Types {}\n"
	old := writeFile(t, filepath.Join(dir, "old", "module.modulemap"), "module Hoge {\n"+types+"}")
	other := writeFile(t, filepath.Join(dir, "other", "module.modulemap"), "framework module Fuga {\n"+types+"}")
	current := writeFile(t, filepath.Join(dir, "new", "module.modulemap"), "module Hoge {\n"+types+"}")
	bs, dirs := setupRespFile(t, "-fmodule-map-file="+old+"\n-fmodule-map-file="+other+"\n")
	writeDependencyFile(t, dirs, current)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{current, other}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

func TestExtractCompilerPaths_NewestRespFile(t *testing.T) {
	bs, dirs := setupRespFile(t, "-I/old/headers\n")
	// The names are random, so the older file may well come first.
	setAge(t, filepath.Join(objectsDir(dirs), "arguments-abc123.resp"), time.Hour)
	writeObjectsFile(t, dirs, "arguments-def456.resp", "-I/new/headers\n")

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{"/new/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

func TestExtractCompilerPaths_RespFileAddsToDependencyFile(t *testing.T) {
	bs, dirs := setupRespFile(t, "-I/unused/headers\n")
	moduleMapPath := writeFile(t, filepath.Join(t.TempDir(), "Hoge.modulemap"), "module Hoge {}")
	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{moduleMapPath}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
	if want := []string{"/unused/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

func TestExtractCompilerPaths_IgnoresOtherConfiguration(t *testing.T) {
	bs, dirs := setupRespFile(t, "-I/debug/headers\n")
	setAge(t, filepath.Join(objectsDir(dirs), "arguments-abc123.resp"), time.Hour)
	releaseDir := strings.Replace(objectsDir(dirs), "Debug-", "Release-", 1)
	writeFile(t, filepath.Join(releaseDir, "arguments-def456.resp"), "-I/release/headers\n")

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{"/debug/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

// Without --configuration, axe assumes Debug, but the scheme may build another one.
func TestExtractCompilerPaths_FallsBackToOtherConfiguration(t *testing.T) {
	bs, dirs := setupRespFile(t, "-I/path/to/headers\n")
	bs.BuiltProductsDir = "/products/Hoge-iphonesimulator"

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{"/path/to/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

func TestExtractCompilerPaths_DependencyFileOldModuleMapName(t *testing.T) {
	bs, dirs := setupDependencyFile(t)
	moduleMapPath := writeFile(t, filepath.Join(t.TempDir(), "module.map"), "module Hoge {}")
	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{moduleMapPath}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
	}
}

func TestExtractCompilerPaths_DependencyFileNonExistentModuleMap(t *testing.T) {
	bs, dirs := setupDependencyFile(t)

	writeDependencyFile(t, dirs, "/nonexistent/path/module.modulemap")

	// Should not panic; non-existent paths are silently skipped.
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraModuleMapFiles) != 0 {
		t.Errorf("ExtraModuleMapFiles should be empty for non-existent paths, got %v", bs.ExtraModuleMapFiles)
	}
}

// --- FindAppBundle tests ---

func TestFindAppBundle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		product string
		built   []string // relative to Build/Products
		want    string   // relative to Build/Products; empty if nothing is found
	}{
		{
			name:    "current configuration",
			product: "Hoge.app",
			built:   []string{"Debug-iphonesimulator/Hoge.app", "Alpha-iphonesimulator/Hoge.app"},
			want:    "Debug-iphonesimulator/Hoge.app",
		},
		{
			name:    "other configuration",
			product: "Hoge.app",
			built:   []string{"Release-iphonesimulator/Hoge.app"},
			want:    "Release-iphonesimulator/Hoge.app",
		},
		{
			name:    "other configuration, name with glob characters",
			product: "Hoge [Dev].app",
			built:   []string{"Release-iphonesimulator/Hoge [Dev].app"},
			want:    "Release-iphonesimulator/Hoge [Dev].app",
		},
		{
			name:    "not built",
			product: "Hoge.app",
			built:   []string{"Debug-iphonesimulator/Fuga.app"},
		},
		{
			name:    "not an app",
			product: "Hoge.framework",
			built:   []string{"Debug-iphonesimulator/Hoge.framework"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dirs := ProjectDirs{Build: t.TempDir()}
			products := filepath.Join(dirs.Build, "Build", "Products")
			for _, path := range tt.built {
				if err := os.MkdirAll(filepath.Join(products, path), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			bs := &Settings{AppBundleName: tt.product, BuiltProductsDir: filepath.Join(products, "Debug-iphonesimulator")}

			want := tt.want
			if want != "" {
				want = filepath.Join(products, want)
			}
			if got := FindAppBundle(bs, dirs); got != want {
				t.Errorf("FindAppBundle = %q, want %q", got, want)
			}
			if got := HasPreviousBuild(bs, dirs); got != (want != "") {
				t.Errorf("HasPreviousBuild = %v, want %v", got, want != "")
			}
		})
	}
}

// --- Helpers ---

// objectsDir is where xcodebuild leaves the per-target files that the tests mimic.
func objectsDir(dirs ProjectDirs) string {
	return filepath.Join(dirs.Build, "Build", "Intermediates.noindex",
		"TestProject.build", "Debug-iphonesimulator",
		"TestModule.build", "Objects-normal", "arm64")
}

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeObjectsFile(t *testing.T, dirs ProjectDirs, name, content string) string {
	t.Helper()
	return writeFile(t, filepath.Join(objectsDir(dirs), name), content)
}

// setAge makes path look as if it was written age ago.
func setAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// setupRespFile creates a temporary directory structure mimicking the xcodebuild
// intermediates layout and writes content as a swiftc response file.
func setupRespFile(t *testing.T, content string) (*Settings, ProjectDirs) {
	t.Helper()
	bs, dirs := setupDependencyFile(t)
	writeObjectsFile(t, dirs, "arguments-abc123.resp", content)
	return bs, dirs
}

func setupDependencyFile(t *testing.T) (*Settings, ProjectDirs) {
	t.Helper()
	dirs := ProjectDirs{Build: t.TempDir()}
	bs := &Settings{TargetName: "TestModule", BuiltProductsDir: "/products/Debug-iphonesimulator"}
	return bs, dirs
}

// writeDependencyFile writes the .d file of an incremental build that depends on paths,
// escaped like swiftc does, and the output file map that names it.
func writeDependencyFile(t *testing.T, dirs ProjectDirs, paths ...string) string {
	t.Helper()
	escape := strings.NewReplacer(" ", `\ `, "#", `\#`, "$", "$$")
	fields := []string{"TestModule.swiftmodule", ":"}
	for _, p := range paths {
		fields = append(fields, escape.Replace(p))
	}
	path := writeObjectsFile(t, dirs, "TestModule-primary-emit-module.d", strings.Join(fields, " ")+"\n")
	writeOutputFileMap(t, dirs, map[string]string{"emit-module-dependencies": path})
	return path
}

func writeOutputFileMap(t *testing.T, dirs ProjectDirs, module map[string]string) {
	t.Helper()
	data, err := json.Marshal(map[string]map[string]string{
		"":                        module,
		"/path/to/HogeView.swift": {"dependencies": "/path/to/HogeView.d"},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeObjectsFile(t, dirs, "TestModule-OutputFileMap.json", string(data))
}
