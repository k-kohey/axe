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

	"github.com/k-kohey/axe/internal/preview/buildlock"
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

func TestXcodebuildArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pc   ProjectConfig
		want []string // that say what to build
	}{
		{
			"project",
			ProjectConfig{Project: "/src/Hoge App.xcodeproj", Scheme: "Hoge"},
			[]string{"-project", "/src/Hoge App.xcodeproj", "-scheme", "Hoge"},
		},
		{
			"workspace wins over project",
			ProjectConfig{Workspace: "/src/Hoge.xcworkspace", Project: "/src/Hoge.xcodeproj", Scheme: "Hoge"},
			[]string{"-workspace", "/src/Hoge.xcworkspace", "-scheme", "Hoge"},
		},
		{
			"configuration",
			ProjectConfig{Project: "/src/Hoge.xcodeproj", Scheme: "Hoge", Configuration: "Beta"},
			[]string{"-project", "/src/Hoge.xcodeproj", "-scheme", "Hoge", "-configuration", "Beta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeRunner{fetchOutput: []byte(validOutput)}
			dirs := ProjectDirs{Build: t.TempDir()}
			if _, err := Prepare(t.Context(), tt.pc, dirs, false, r); err != nil {
				t.Fatal(err)
			}

			fetch := slices.Concat([]string{"xcodebuild", "-showBuildSettings"}, tt.want, []string{"-destination", "generic/platform=iOS Simulator"})
			if !slices.Equal(r.fetchArgs, fetch) {
				t.Errorf("command for the settings = %q, want %q", r.fetchArgs, fetch)
			}
			build := slices.Concat([]string{"xcodebuild", "build", "-quiet"}, tt.want, []string{
				"-destination", "generic/platform=iOS Simulator",
				"-derivedDataPath", dirs.Build,
				"ARCHS=arm64",
				"OTHER_SWIFT_FLAGS=$(inherited) -Xfrontend -enable-implicit-dynamic -Xfrontend -enable-private-imports",
			})
			if !slices.Equal(r.buildArgs, build) {
				t.Errorf("command for the build = %q, want %q", r.buildArgs, build)
			}
		})
	}
}

// --- Prepare tests ---

func TestPrepare_Reuse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		reuse, built bool // whether an earlier build exists
		wantBuild    bool
	}{
		{"reuse an earlier build", true, true, false},
		{"nothing to reuse", true, false, true},
		{"do not reuse", false, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dirs := ProjectDirs{Build: t.TempDir()}
			if tt.built {
				writeFile(t, filepath.Join(dirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app", "Info.plist"), "")
			}
			r := &fakeRunner{fetchOutput: []byte(validOutput)}
			pc := ProjectConfig{Project: "/src/TestProject.xcodeproj", Scheme: "TestScheme"}

			result, err := Prepare(t.Context(), pc, dirs, tt.reuse, r)
			if err != nil {
				t.Fatal(err)
			}
			if result.Built != tt.wantBuild || (r.buildArgs != nil) != tt.wantBuild {
				t.Errorf("Built = %v, xcodebuild ran = %v, want %v", result.Built, r.buildArgs != nil, tt.wantBuild)
			}
			if result.Settings.ModuleName != "TestModule" {
				t.Errorf("ModuleName = %q, want TestModule", result.Settings.ModuleName)
			}
		})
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

// interruptedRunner is xcodebuild while the user stops axe.
type interruptedRunner struct{ interrupt func() }

func (r interruptedRunner) FetchBuildSettings(context.Context, []string) ([]byte, error) {
	r.interrupt()
	return []byte("half of the output"), errors.New("signal: killed")
}

func (r interruptedRunner) Build(ctx context.Context, args []string) ([]byte, error) {
	return r.FetchBuildSettings(ctx, args)
}

// An interrupt is no failure of xcodebuild, whose output would only hide that.
func TestInterrupted(t *testing.T) {
	t.Parallel()
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	for name, run := range map[string]func(context.Context, Runner) error{
		"settings": func(ctx context.Context, r Runner) error {
			_, err := FetchSettings(ctx, pc, ProjectDirs{}, r)
			return err
		},
		"build": func(ctx context.Context, r Runner) error {
			return Run(ctx, pc, ProjectDirs{Build: t.TempDir()}, r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			if err := run(ctx, interruptedRunner{cancel}); err != context.Canceled { //nolint:errorlint // nothing may be added
				t.Errorf("error = %v, want %v", err, context.Canceled)
			}
		})
	}
}

// --- ExtractCompilerPaths tests ---

func TestExtractCompilerPaths_RespFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, content              string
		wantInclude, wantFramework []string
	}{
		{"in one argument", "-I/a\n-F/b\n", []string{"/a"}, []string{"/b"}},
		{"in two arguments", "-I\n/a\n-F\n/b\n", []string{"/a"}, []string{"/b"}},
		{"several", "-I/a\n-I/b\n-I/a/\n-F/c\n-F\n/c\n-F/d\n", []string{"/a", "/b"}, []string{"/c", "/d"}},
		// The thunk is always compiled with the built products.
		{"built products", "-I/products/Debug-iphonesimulator\n-F\n/products/Debug-iphonesimulator\n", nil, nil},
		{"header map", "-I/a.hmap\n-I/b\n", []string{"/b"}, nil},
		{"other flags", "-DDEBUG\n-sdk\n/sdk\n-swift-version\n5\n-target\narm64-apple-ios17.0-simulator\n", nil, nil},
		{"missing value", "-I", nil, nil},
		// As swift-driver 1.168 writes them.
		{"quoted", "-I\n'/Hoge App/inc'\n-F\n'/it'\\''s/画面'\n", []string{"/Hoge App/inc"}, []string{"/it's/画面"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bs, dirs := setupRespFile(t, tt.content)
			ExtractCompilerPaths(t.Context(), bs, dirs)
			if !slices.Equal(bs.ExtraIncludePaths, tt.wantInclude) {
				t.Errorf("ExtraIncludePaths = %q, want %q", bs.ExtraIncludePaths, tt.wantInclude)
			}
			if !slices.Equal(bs.ExtraFrameworkPaths, tt.wantFramework) {
				t.Errorf("ExtraFrameworkPaths = %q, want %q", bs.ExtraFrameworkPaths, tt.wantFramework)
			}
		})
	}
}

func TestExtractCompilerPaths_RespFileQuotedModuleMap(t *testing.T) {
	t.Parallel()
	moduleMap := writeFile(t, filepath.Join(t.TempDir(), "Hoge App", "Hoge.modulemap"), "module Hoge {}")
	bs, dirs := setupRespFile(t, "-Xcc\n'-fmodule-map-file="+moduleMap+"'\n")
	ExtractCompilerPaths(t.Context(), bs, dirs)
	if want := []string{moduleMap}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %q, want %q", bs.ExtraModuleMapFiles, want)
	}
}

// The names are random, so the newest file can come first or last.
func TestExtractCompilerPaths_NewestRespFile(t *testing.T) {
	t.Parallel()
	for _, newest := range []string{"arguments-aaa.resp", "arguments-zzz.resp"} {
		bs, dirs := setupRespFile(t, "-I/old/headers\n")
		setAge(t, filepath.Join(objectsDir(dirs), "arguments-abc123.resp"), time.Hour)
		writeObjectsFile(t, dirs, newest, "-I/new/headers\n")

		ExtractCompilerPaths(t.Context(), bs, dirs)

		if want := []string{"/new/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
			t.Errorf("newest file %s: ExtraIncludePaths = %v, want %v", newest, bs.ExtraIncludePaths, want)
		}
	}
}

// The next build needs the lock for itself.
func TestExtractCompilerPaths_ReleasesTheLock(t *testing.T) {
	t.Parallel()
	bs, dirs := setupRespFile(t, "-I/a\n")
	ExtractCompilerPaths(t.Context(), bs, dirs)
	canceled, cancel := context.WithCancel(t.Context())
	cancel() // so that it cannot wait
	lock := buildlock.New(dirs.Build)
	if err := lock.Lock(canceled); err != nil {
		t.Errorf("the build directory is still locked: %v", err)
	}
	lock.Unlock()
}

// After another build, only its paths count.
func TestExtractCompilerPaths_ReplacesEarlierPaths(t *testing.T) {
	t.Parallel()
	moduleMap := writeFile(t, filepath.Join(t.TempDir(), "Hoge.modulemap"), "module Hoge {}")
	bs, dirs := setupRespFile(t, "-I/a\n-F/b\n-fmodule-map-file="+moduleMap+"\n")
	ExtractCompilerPaths(t.Context(), bs, dirs)
	writeObjectsFile(t, dirs, "arguments-abc123.resp", "-I/c\n")
	ExtractCompilerPaths(t.Context(), bs, dirs)
	if want := []string{"/c"}; !slices.Equal(bs.ExtraIncludePaths, want) || bs.ExtraFrameworkPaths != nil || bs.ExtraModuleMapFiles != nil {
		t.Errorf("paths = %q, %q, %q, want only the include path %q", bs.ExtraIncludePaths, bs.ExtraFrameworkPaths, bs.ExtraModuleMapFiles, want)
	}
}

// The search paths follow from where a module map is and what it refers to.
func TestExtractCompilerPaths_DependencyFile(t *testing.T) {
	t.Parallel()

	const sdk = "Xcode.app/Contents/Developer/Platforms/iPhoneSimulator.platform/Developer/SDKs/iPhoneSimulator.sdk"
	tests := []struct {
		name      string
		moduleMap string            // path below a temporary directory, whose name replaces ROOT
		content   string            // of the module map, which is not created if this is empty
		files     map[string]string // others
		// Relative to the temporary directory.
		wantModuleMap, wantInclude, wantFramework []string
	}{
		{
			name:          "framework",
			moduleMap:     "artifacts/Hoge.framework/Modules/module.modulemap",
			content:       "framework module Hoge {\n  umbrella header \"Hoge.h\"\n}",
			files:         map[string]string{"artifacts/Hoge.framework/Headers/Hoge.h": ""},
			wantModuleMap: []string{"artifacts/Hoge.framework/Modules/module.modulemap"},
			wantFramework: []string{"artifacts"},
		},
		{
			name:          "umbrella header next to the module map",
			moduleMap:     "checkouts/Hoge/module.modulemap",
			content:       "module Hoge {\n  umbrella header \"shim.h\"\n}",
			files:         map[string]string{"checkouts/Hoge/shim.h": ""},
			wantModuleMap: []string{"checkouts/Hoge/module.modulemap"},
			wantInclude:   []string{"checkouts/Hoge"},
		},
		{
			name:          "umbrella header elsewhere",
			moduleMap:     "Hoge/module.modulemap",
			content:       "module Hoge {\n  umbrella header \"include/Hoge.h\"\n}",
			files:         map[string]string{"Hoge/include/Hoge.h": ""},
			wantModuleMap: []string{"Hoge/module.modulemap"},
			wantInclude:   []string{"Hoge/include"},
		},
		{
			name:          "umbrella directory",
			moduleMap:     "ModuleMaps/Hoge.modulemap",
			content:       "module Hoge {\n  umbrella \"ROOT/checkouts/hoge/include\"\n  export *\n}",
			files:         map[string]string{"checkouts/hoge/include/hoge.h": ""},
			wantModuleMap: []string{"ModuleMaps/Hoge.modulemap"},
			wantInclude:   []string{"checkouts/hoge/include"},
		},
		{
			name:          "relative header, which others include by the same path",
			moduleMap:     "config/module.modulemap",
			content:       "module Hoge {\n  header \"vendor/common/config.h\"\n}",
			files:         map[string]string{"config/vendor/common/config.h": ""},
			wantModuleMap: []string{"config/module.modulemap"},
			wantInclude:   []string{"config"},
		},
		{
			name:          "absolute header",
			moduleMap:     "ModuleMaps/Hoge.modulemap",
			content:       "module Hoge {\n  header \"ROOT/include/hoge.h\"\n}",
			files:         map[string]string{"include/hoge.h": ""},
			wantModuleMap: []string{"ModuleMaps/Hoge.modulemap"},
			wantInclude:   []string{"include"},
		},
		{
			name:          "missing header",
			moduleMap:     "Hoge/module.modulemap",
			content:       "module Hoge {\n  header \"gone.h\"\n}",
			wantModuleMap: []string{"Hoge/module.modulemap"},
		},
		{
			name:          "project in a directory named like one of Xcode",
			moduleMap:     "Platforms/iOS/Hoge/module.modulemap",
			content:       "module Hoge {}",
			wantModuleMap: []string{"Platforms/iOS/Hoge/module.modulemap"},
		},
		{
			name:      "SDK",
			moduleMap: sdk + "/System/Library/Frameworks/UIKit.framework/Modules/module.modulemap",
			content:   "framework module UIKit {\n  umbrella header \"UIKit.h\"\n}",
		},
		{
			name:      "toolchain",
			moduleMap: "Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/clang/include/module.modulemap",
			content:   "module _Builtin {}",
		},
		{name: "source file", moduleMap: "HogeView.swift", content: "struct HogeView {}"},
		{name: "missing module map", moduleMap: "Hoge/module.modulemap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			moduleMap := filepath.Join(root, tt.moduleMap)
			if tt.content != "" {
				writeFile(t, moduleMap, strings.ReplaceAll(tt.content, "ROOT", root))
			}
			for name, content := range tt.files {
				writeFile(t, filepath.Join(root, name), content)
			}
			bs, dirs := setupDependencyFile(t)
			writeDependencyFile(t, dirs, moduleMap)

			ExtractCompilerPaths(t.Context(), bs, dirs)

			for name, paths := range map[string]struct{ got, want []string }{
				"ExtraModuleMapFiles": {bs.ExtraModuleMapFiles, tt.wantModuleMap},
				"ExtraIncludePaths":   {bs.ExtraIncludePaths, tt.wantInclude},
				"ExtraFrameworkPaths": {bs.ExtraFrameworkPaths, tt.wantFramework},
			} {
				var want []string
				for _, path := range paths.want {
					want = append(want, filepath.Join(root, path))
				}
				if !slices.Equal(paths.got, want) {
					t.Errorf("%s = %q, want %q", name, paths.got, want)
				}
			}
		})
	}
}

// Xcode generates module maps for Objective-C targets there.
func TestExtractCompilerPaths_GeneratedModuleMaps(t *testing.T) {
	t.Parallel()
	bs, dirs := setupDependencyFile(t)
	generated := filepath.Join(dirs.Build, "Build", "Intermediates.noindex", "GeneratedModuleMaps-iphonesimulator")
	if err := os.MkdirAll(generated, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDependencyFile(t, dirs, "/src/HogeView.swift")

	ExtractCompilerPaths(t.Context(), bs, dirs)

	if want := []string{generated}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

func TestExtractCompilerPaths_ModuleMapFiles(t *testing.T) {
	t.Parallel()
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

func TestExtractCompilerPaths_NoRespFile(t *testing.T) {
	t.Parallel()
	bs := &Settings{TargetName: "NoSuchTarget", BuiltProductsDir: "/tmp/none"}
	dirs := ProjectDirs{Build: t.TempDir()}

	// Should not panic or error, just silently return.
	ExtractCompilerPaths(context.Background(), bs, dirs)

	if len(bs.ExtraIncludePaths) != 0 {
		t.Errorf("ExtraIncludePaths should be empty, got %d", len(bs.ExtraIncludePaths))
	}
}

func TestExtractCompilerPaths_InvalidOutputFileMap(t *testing.T) {
	t.Parallel()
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

func TestExtractCompilerPaths_DependencyFileEscapedPath(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestExtractCompilerPaths_RespFileAddsToDependencyFile(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	bs, dirs := setupRespFile(t, "-I/path/to/headers\n")
	bs.BuiltProductsDir = "/products/Hoge-iphonesimulator"

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{"/path/to/headers"}; !slices.Equal(bs.ExtraIncludePaths, want) {
		t.Errorf("ExtraIncludePaths = %v, want %v", bs.ExtraIncludePaths, want)
	}
}

func TestExtractCompilerPaths_DependencyFileOldModuleMapName(t *testing.T) {
	t.Parallel()
	bs, dirs := setupDependencyFile(t)
	moduleMapPath := writeFile(t, filepath.Join(t.TempDir(), "module.map"), "module Hoge {}")
	writeDependencyFile(t, dirs, moduleMapPath)

	ExtractCompilerPaths(context.Background(), bs, dirs)

	if want := []string{moduleMapPath}; !slices.Equal(bs.ExtraModuleMapFiles, want) {
		t.Errorf("ExtraModuleMapFiles = %v, want %v", bs.ExtraModuleMapFiles, want)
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
