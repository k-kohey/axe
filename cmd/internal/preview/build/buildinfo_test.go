package build

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeBuildInfo(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "build-info.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Relative paths are resolved against the project root; absolute ones are kept.
func TestPrepareFromBuildInfo(t *testing.T) {
	root := t.TempDir()
	path := writeBuildInfo(t, `{
	  "schemaVersion": 1, "module": "FeatureUI", "configuration": "Debug", "provider": "bazel",
	  "swiftcArguments": ["-module-name", "FeatureUI", "-target", "arm64-apple-ios17.0-simulator", "-swift-version", "6",
	                      "-Xcc", "-fmodule-map-file=out/Clib.modulemap",
	                      "-Xcc", "-fmodule-map-file=/abs/Other.modulemap"],
	  "sourceFiles": ["Sources/rel.swift", "/abs/abs.swift"],
	  "moduleSearchPaths": ["out/mod", "/abs/mod", "out/app", "out/mod"],
	  "frameworkSearchPaths": ["out/fw", "out/app"],
	  "indexStorePath": "out/index",
	  "transitiveDependencies": [],
	  "appBundlePath": "out/app/MyApp.app", "appBundleId": "com.example.app"
	}`)
	dirs := ProjectDirs{Root: t.TempDir(), Build: filepath.Join(t.TempDir(), "build")}
	result, err := PrepareFromBuildInfo(path, root, dirs)
	if err != nil {
		t.Fatal(err)
	}
	if result.Built {
		t.Error("build info mode must not report a build")
	}
	s := result.Settings
	if s.ModuleName != "MyApp" || s.AppBundleName != "MyApp.app" || s.BundleID != "axe.com.example.app" || s.OriginalBundleID != "com.example.app" {
		t.Errorf("app identity: %+v", s)
	}
	if s.BuiltProductsDir != filepath.Join(root, "out/app") || s.DeploymentTarget != "17.0" || s.SwiftVersion != "6" {
		t.Errorf("paths/versions: %+v", s)
	}
	// BuiltProductsDir ("out/app") is de-duplicated from the search paths.
	if want := []string{filepath.Join(root, "out/mod"), "/abs/mod"}; !slices.Equal(s.ExtraIncludePaths, want) {
		t.Errorf("include paths = %v, want %v", s.ExtraIncludePaths, want)
	}
	if want := []string{filepath.Join(root, "out/fw")}; !slices.Equal(s.ExtraFrameworkPaths, want) {
		t.Errorf("framework paths = %v, want %v", s.ExtraFrameworkPaths, want)
	}
	if want := []string{filepath.Join(root, "out/Clib.modulemap"), "/abs/Other.modulemap"}; !slices.Equal(s.ExtraModuleMapFiles, want) {
		t.Errorf("module maps = %v, want %v", s.ExtraModuleMapFiles, want)
	}
	if got := s.ModuleForSource(filepath.Join(root, "Sources/rel.swift")); got != "FeatureUI" {
		t.Errorf("ModuleForSource(relative source) = %q", got)
	}
	if got := s.ModuleForSource("/abs/abs.swift"); got != "FeatureUI" {
		t.Errorf("ModuleForSource(absolute source) = %q", got)
	}
	if got := s.ModuleForSource("/elsewhere.swift"); got != "" {
		t.Errorf("ModuleForSource for unknown file = %q", got)
	}
	if target, _ := os.Readlink(dirs.IndexStorePath()); target != filepath.Join(root, "out/index") {
		t.Errorf("index store link = %q", target)
	}
}

// Each of these lacks one thing and is valid otherwise.
func TestPrepareFromBuildInfoRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	valid := minimalBuildInfo + "}"
	replace := func(old, new string) string {
		if !strings.Contains(valid, old) {
			t.Fatalf("the build info does not contain %s", old)
		}
		return strings.Replace(valid, old, new, 1)
	}
	dirs := func() ProjectDirs {
		root := t.TempDir()
		return ProjectDirs{Root: root, Build: filepath.Join(root, "build")}
	}
	if _, err := PrepareFromBuildInfo(writeBuildInfo(t, valid), "/src", dirs()); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"other version":     replace(`"schemaVersion": 1`, `"schemaVersion": 2`),
		"no app":            replace("/out/app/MyApp.app", ""),
		"no bundle ID":      replace("com.example.app", ""),
		"no target":         replace(`"-target", "arm64-apple-ios17.0-simulator"`, `"-O"`),
		"target of devices": replace("-simulator", ""),
		"not JSON":          minimalBuildInfo,
	} {
		if _, err := PrepareFromBuildInfo(writeBuildInfo(t, body), "/src", dirs()); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := PrepareFromBuildInfo(filepath.Join(t.TempDir(), "gone.json"), "/src", dirs()); err == nil {
		t.Error("missing file: expected an error")
	}
}

// minimalBuildInfo is a build info without its closing brace, so tests can append fields.
const minimalBuildInfo = `{
	  "schemaVersion": 1, "module": "FeatureUI",
	  "swiftcArguments": ["-module-name", "FeatureUI", "-target", "arm64-apple-ios17.0-simulator"],
	  "appBundlePath": "/out/app/MyApp.app", "appBundleId": "com.example.app"`

func staticBuildInfoConfig(t *testing.T) ProjectConfig {
	t.Helper()
	return ProjectConfig{BuildInfoPath: writeBuildInfo(t, minimalBuildInfo+"}")}
}

// Prepare must serve a static build info without touching xcodebuild.
func TestPrepareWithBuildInfoNeverCallsXcodebuild(t *testing.T) {
	pc := staticBuildInfoConfig(t)
	dirs := ProjectDirs{Root: t.TempDir(), Build: filepath.Join(t.TempDir(), "build")}

	r := &fakeRunner{}
	if _, err := Prepare(context.Background(), pc, dirs, false, r); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if r.fetchArgs != nil || r.buildArgs != nil {
		t.Errorf("xcodebuild must not run: fetch=%v build=%v", r.fetchArgs, r.buildArgs)
	}
}

// Each build info decides which index store is read. The stores belong to the other build system,
// so they have to survive that.
// The other build system can write it again while axe is running, for example with the path of another app.
func TestPreparerReadsBuildInfoAgain(t *testing.T) {
	t.Parallel()
	body := minimalBuildInfo + "}"
	pc := ProjectConfig{BuildInfoPath: writeBuildInfo(t, body)}
	p := NewPreparer(pc, ProjectDirs{Root: t.TempDir(), Build: filepath.Join(t.TempDir(), "build")}, true, nil)
	for _, app := range []string{"MyApp.app", "OtherApp.app"} {
		if err := os.WriteFile(pc.BuildInfoPath, []byte(strings.Replace(body, "MyApp.app", app, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := p.Prepare(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.Settings.AppBundleName != app || p.Cached().Settings.AppBundleName != app {
			t.Errorf("app = %s, cached %s, want %s", got.Settings.AppBundleName, p.Cached().Settings.AppBundleName, app)
		}
	}
}

func TestPrepareFromBuildInfoLinksTheIndexStore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dirs := ProjectDirs{Root: root, Build: filepath.Join(root, "build")}
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, store := range []string{a, b, dirs.IndexStorePath()} { // the last one is from xcodebuild
		writeFile(t, filepath.Join(store, "unit"), store)
	}
	for _, store := range []string{a, b, b, "", a} {
		body := minimalBuildInfo + `, "indexStorePath": "` + store + `"}`
		if _, err := PrepareFromBuildInfo(writeBuildInfo(t, body), root, dirs); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(dirs.IndexStorePath(), "unit")); string(got) != store {
			t.Errorf("index store = %q, want %q", got, store)
		}
	}
	for _, store := range []string{a, b} {
		if _, err := os.Stat(filepath.Join(store, "unit")); err != nil {
			t.Errorf("the index store of the other build system is damaged: %v", err)
		}
	}
}

// The project can be opened through a symlink, while the build info has the real paths, and the
// other way around.
func TestModuleForSourceThroughSymlink(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	writeFile(t, filepath.Join(real, "Hoge.swift"), "")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{real, link} {
		info := &BuildInfo{
			Module: "FeatureUI", AppBundlePath: "/out/MyApp.app", SourceFiles: []string{filepath.Join(root, "Hoge.swift")},
			SwiftcArguments: []string{"-target", "arm64-apple-ios17.0-simulator"},
		}
		s, err := info.Settings()
		if err != nil {
			t.Fatal(err)
		}
		for _, opened := range []string{real, link} {
			if got := s.ModuleForSource(filepath.Join(opened, "Hoge.swift")); got != "FeatureUI" {
				t.Errorf("built in %s and opened in %s: module = %q, want FeatureUI", root, opened, got)
			}
		}
	}
	var none *Settings
	if got := none.ModuleForSource("/Hoge.swift"); got != "" {
		t.Errorf("module without settings = %q", got)
	}
}
