package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/k-kohey/axe/internal/preview/buildlock"
)

// Result holds the output of a Prepare call.
type Result struct {
	Settings *Settings
	Dirs     ProjectDirs
	Built    bool // true if xcodebuild was invoked (false when reusing a previous build)
}

// Prepare runs the full build pipeline: fetch settings, optionally build,
// and extract compiler paths. This is the high-level entry point.
func Prepare(ctx context.Context, pc ProjectConfig, dirs ProjectDirs, reuse bool, r Runner) (*Result, error) {
	if pc.UsesBuildInfo() {
		return PrepareFromBuildInfo(pc.BuildInfoPath, pc.ProjectRoot(), dirs)
	}
	s, err := FetchSettings(ctx, pc, dirs, r)
	if err != nil {
		return nil, err
	}

	built := false
	if reuse && HasPreviousBuild(s, dirs) {
		slog.Info("Reusing previous build", "buildDir", dirs.Build)
	} else {
		if err := Run(ctx, pc, dirs, r); err != nil {
			return nil, err
		}
		built = true
	}

	ExtractCompilerPaths(ctx, s, dirs)

	return &Result{Settings: s, Dirs: dirs, Built: built}, nil
}

// FetchSettings runs "xcodebuild -showBuildSettings" and parses the output
// into a Settings struct.
func FetchSettings(ctx context.Context, pc ProjectConfig, dirs ProjectDirs, r Runner) (*Settings, error) {
	args := append(
		[]string{"xcodebuild", "-showBuildSettings"},
		pc.XcodebuildArgs()...,
	)
	args = append(args, "-destination", "generic/platform=iOS Simulator")

	out, err := r.FetchBuildSettings(ctx, args)
	if ctx.Err() != nil {
		return nil, ctx.Err() // xcodebuild was killed, so its output tells nothing
	}
	if err != nil {
		return nil, fmt.Errorf("xcodebuild -showBuildSettings failed: %w\n%s", err, out)
	}

	keys := appBuildSettings(string(out))

	config := pc.Configuration
	if config == "" {
		config = "Debug"
	}
	builtProductsDir := filepath.Join(dirs.Build, "Build", "Products", config+"-iphonesimulator")

	s := &Settings{
		TargetName:       keys["TARGET_NAME"],
		ModuleName:       keys["PRODUCT_MODULE_NAME"],
		AppBundleName:    keys["FULL_PRODUCT_NAME"],
		BundleID:         "axe." + keys["PRODUCT_BUNDLE_IDENTIFIER"],
		OriginalBundleID: keys["PRODUCT_BUNDLE_IDENTIFIER"],
		BuiltProductsDir: builtProductsDir,
		DeploymentTarget: keys["IPHONEOS_DEPLOYMENT_TARGET"],
		SwiftVersion:     keys["SWIFT_VERSION"],
		SwiftFlags:       flagsFromBuildSettings(keys),
		SwiftFlagsModule: keys["PRODUCT_MODULE_NAME"],
	}

	if s.TargetName == "" {
		return nil, fmt.Errorf("TARGET_NAME not found in build settings")
	}
	if s.ModuleName == "" {
		return nil, fmt.Errorf("PRODUCT_MODULE_NAME not found in build settings")
	}
	if s.AppBundleName == "" {
		return nil, fmt.Errorf("FULL_PRODUCT_NAME not found in build settings")
	}
	if s.OriginalBundleID == "" {
		return nil, fmt.Errorf("PRODUCT_BUNDLE_IDENTIFIER not found in build settings")
	}
	if s.DeploymentTarget == "" {
		return nil, fmt.Errorf("IPHONEOS_DEPLOYMENT_TARGET not found in build settings")
	}

	slog.Debug("Build settings",
		"targetName", s.TargetName,
		"module", s.ModuleName,
		"app", s.AppBundleName,
		"bundle", s.BundleID,
		"products", s.BuiltProductsDir,
		"target", s.DeploymentTarget,
		"swiftVersion", s.SwiftVersion,
	)
	return s, nil
}

// appBuildSettings parses the output of "xcodebuild -showBuildSettings" and returns the
// settings of the target that builds the app. xcodebuild prints one section per target of
// the scheme, and a section can lack keys, e.g. an aggregate target has no product. So
// the sections must not be merged. Without an app, the last target with a product is used.
func appBuildSettings(out string) map[string]string {
	current := map[string]string{}
	sections := []map[string]string{current}
	// Not a bufio.Scanner: it stops at a line over 64 KB, and a value such as
	// OTHER_SWIFT_FLAGS has no length limit.
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Build settings for action ") {
			current = map[string]string{}
			sections = append(sections, current)
		} else if key, value, ok := strings.Cut(line, " = "); ok {
			current[key] = strings.TrimSpace(value)
		}
	}

	best := sections[0]
	for _, section := range sections[1:] {
		product := section["FULL_PRODUCT_NAME"]
		if isApp(product) || product != "" && !isApp(best["FULL_PRODUCT_NAME"]) {
			best = section
		}
	}
	return best
}

// isApp reports whether product is an app. A scheme can also build a framework or a
// library, which cannot host a preview.
func isApp(product string) bool {
	return filepath.Ext(product) == ".app"
}

// ErrRebuildUnsupported is returned by Run when the app is described by build info:
// another build system owns the build, so xcodebuild has nothing to rebuild.
var ErrRebuildUnsupported = errors.New("xcodebuild cannot rebuild an app described by --build-info / BUILD_INFO; build it with your build system")

// Run executes "xcodebuild build" with the flags required for axe preview
// (dynamic replacement and private imports).
func Run(ctx context.Context, pc ProjectConfig, dirs ProjectDirs, r Runner) error {
	if pc.UsesBuildInfo() {
		// The app is built by another build system; there is no project/scheme to hand to xcodebuild.
		return ErrRebuildUnsupported
	}
	lock := buildlock.New(dirs.Build)
	if err := lock.Lock(ctx); err != nil {
		return fmt.Errorf("acquiring build lock: %w", err)
	}
	defer lock.Unlock()

	args := append(
		// Quiet, because the output is only shown if the build fails, and then the errors were lost
		// in hundreds of lines. Errors of build scripts and of the linker are still in it.
		[]string{"xcodebuild", "build", "-quiet"},
		pc.XcodebuildArgs()...,
	)
	args = append(args,
		"-destination", "generic/platform=iOS Simulator",
		"-derivedDataPath", dirs.Build,
		// The preview is always compiled for arm64. The generic destination also builds x86_64.
		"ARCHS=arm64",
		"OTHER_SWIFT_FLAGS=$(inherited) -Xfrontend -enable-implicit-dynamic -Xfrontend -enable-private-imports",
	)

	out, err := r.Build(ctx, args)
	if ctx.Err() != nil {
		return ctx.Err() // xcodebuild was killed, so its output tells nothing
	}
	if err != nil {
		return fmt.Errorf("xcodebuild build failed: %w\n%s", err, out)
	}

	return nil
}

// ExtractCompilerPaths collects the -I, -F, and -fmodule-map-file= paths that
// xcodebuild used, from the files it leaves in the intermediates directory.
// These are required so that the thunk compilation can resolve transitive SPM
// dependencies (C module headers, framework bundles, and generated ObjC module
// maps) that xcodebuild manages internally.
//
// Two kinds of files are read:
//   - The Make-style dependency file (.d) of the module. swiftc overwrites it on
//     every compile, so it always describes the current build. It only lists
//     module maps, from which the search paths are inferred.
//   - arguments-*.resp, which holds the exact flags. It exists only if the compiler
//     arguments exceeded swift-driver's limit (64 KB in Swift 6.2, 512 KB since
//     Swift 6.3). Each one gets a random name and is never deleted, and nothing in
//     it tells which build wrote it. So only the newest is read, and it adds to the
//     paths from the .d file instead of replacing them: an outdated one then costs
//     some unused search paths, not a missing module.
//
// The manifest of explicitly built modules (*-dependencies-*.json) lists the same
// module maps as the .d file, but it is not used: it is missing when a project sets
// SWIFT_ENABLE_EXPLICIT_MODULES=NO, and its number differs between builds, so
// manifests of earlier builds stay next to the current one.
func ExtractCompilerPaths(ctx context.Context, s *Settings, dirs ProjectDirs) {
	// Clear previously extracted paths so that re-extraction after a rebuild
	// produces fresh results (idempotent).
	s.ExtraIncludePaths = nil
	s.ExtraFrameworkPaths = nil
	s.ExtraModuleMapFiles = nil

	lock := buildlock.New(dirs.Build)
	if err := lock.RLock(ctx); err != nil {
		slog.Warn("Failed to acquire read lock for compiler paths", "err", err)
		return
	}
	defer lock.RUnlock()

	objectsDir := objectsDirPattern(s, dirs)
	c := newPathCollector(s)

	if path := findDependencyFile(objectsDir); path == "" {
		slog.Debug("No dependency file found for compiler paths", "dir", objectsDir)
	} else if err := collectFromDependencyFile(c, dirs.Build, path); err != nil {
		slog.Warn("Failed to read dependency file", "path", path, "err", err)
	}

	respFiles, _ := filepath.Glob(filepath.Join(objectsDir, "arguments-*.resp"))
	if path := newestFile(respFiles); path == "" {
		slog.Debug("No swiftc response file found", "dir", objectsDir)
	} else if err := collectFromResp(c, path); err != nil {
		slog.Warn("Failed to read swiftc response file", "path", path, "err", err)
	}
}

// escapeGlob makes filepath.Glob match name literally. Unlike a module name, the name
// of a target or product can contain special characters, e.g. "Hoge [Dev]".
func escapeGlob(name string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(name)
}

// objectsDirPattern returns a glob pattern for the directory with the per-target files.
func objectsDirPattern(s *Settings, dirs ProjectDirs) string {
	pattern := func(config string) string {
		return filepath.Join(
			dirs.Build, "Build", "Intermediates.noindex",
			"*", config, escapeGlob(s.TargetName)+".build", "Objects-normal", "arm64",
		)
	}
	// The intermediates use the same <config>-iphonesimulator name as the products.
	expected := pattern(filepath.Base(s.BuiltProductsDir))
	if matches, _ := filepath.Glob(expected); len(matches) > 0 {
		return expected
	}
	// Without --configuration, BuiltProductsDir assumes Debug, but the scheme may build
	// another configuration.
	return pattern("*")
}

// newestFile returns the most recently modified file of paths, or "" if none exists.
func newestFile(paths []string) string {
	var newest string
	var newestTime time.Time
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if newest == "" || info.ModTime().After(newestTime) {
			newest, newestTime = p, info.ModTime()
		}
	}
	return newest
}

// pathCollector appends compiler paths to Settings, without duplicates.
type pathCollector struct {
	s                             *Settings
	includes, frameworks, modules map[string]bool
}

func newPathCollector(s *Settings) *pathCollector {
	return &pathCollector{
		s: s,
		// The thunk compilation always searches BuiltProductsDir.
		includes:   map[string]bool{s.BuiltProductsDir: true},
		frameworks: map[string]bool{s.BuiltProductsDir: true},
		modules:    map[string]bool{},
	}
}

func (c *pathCollector) addInclude(path string) {
	if path = filepath.Clean(path); path != "." && !c.includes[path] {
		c.includes[path] = true
		c.s.ExtraIncludePaths = append(c.s.ExtraIncludePaths, path)
	}
}

func (c *pathCollector) addFramework(path string) {
	if path = filepath.Clean(path); path != "." && !c.frameworks[path] {
		c.frameworks[path] = true
		c.s.ExtraFrameworkPaths = append(c.s.ExtraFrameworkPaths, path)
	}
}

// moduleDeclarationRE matches the top-level modules that a module map defines. Submodules
// are told apart by their indentation.
var moduleDeclarationRE = regexp.MustCompile(`(?m)^(?:(?:explicit|framework)\s+)*module\s+([\w.]+|"[^"]+")`)

// addModuleMap returns the content of the module map and whether it was added. clang
// rejects a file that does not exist and a second definition of a module, even if nothing
// imports the module, so both are skipped. The first definition wins.
func (c *pathCollector) addModuleMap(path string) (string, bool) {
	path = filepath.Clean(path)
	if slices.Contains(c.s.ExtraModuleMapFiles, path) {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Debug("Skipping unreadable module map file", "path", path, "err", err)
		return "", false
	}
	declarations := moduleDeclarationRE.FindAllStringSubmatch(string(data), -1)
	for _, m := range declarations {
		if c.modules[m[1]] {
			slog.Debug("Skipping module map file of an already defined module", "path", path, "module", m[1])
			return "", false
		}
	}
	for _, m := range declarations {
		c.modules[m[1]] = true
	}
	c.s.ExtraModuleMapFiles = append(c.s.ExtraModuleMapFiles, path)
	return string(data), true
}

func (c *pathCollector) logCounts(source string) {
	slog.Debug("Collected compiler paths",
		"source", source,
		"includePaths", len(c.s.ExtraIncludePaths),
		"frameworkPaths", len(c.s.ExtraFrameworkPaths),
		"moduleMapFiles", len(c.s.ExtraModuleMapFiles),
	)
}

// unquoteArgument undoes how swift-driver writes an argument into a response file: one with
// characters that are special in a shell, such as spaces, is in single quotes.
func unquoteArgument(arg string) string {
	if quoted, ok := strings.CutPrefix(arg, "'"); ok {
		if quoted, ok = strings.CutSuffix(quoted, "'"); ok {
			return strings.ReplaceAll(quoted, `'\''`, "'")
		}
	}
	return arg
}

func collectFromResp(c *pathCollector, respPath string) error {
	data, err := os.ReadFile(respPath)
	if err != nil {
		return err
	}

	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		lines[i] = unquoteArgument(line)
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]

		// -fmodule-map-file=<path> (single line)
		if after, ok := strings.CutPrefix(line, "-fmodule-map-file="); ok {
			c.addModuleMap(after)
			continue
		}

		// -I<path> (combined) or -I\n<path> (split across two lines)
		if after, ok := strings.CutPrefix(line, "-I"); ok {
			p := after
			if p == "" && i+1 < len(lines) {
				i++
				p = lines[i]
			}
			if !strings.HasSuffix(p, ".hmap") {
				c.addInclude(p)
			}
			continue
		}

		// -F<path> (combined) or -F\n<path> (split across two lines)
		if after, ok := strings.CutPrefix(line, "-F"); ok {
			p := after
			if p == "" && i+1 < len(lines) {
				i++
				p = lines[i]
			}
			c.addFramework(p)
			continue
		}
	}
	c.logCounts(respPath)
	return nil
}

// outputFileMapEntry holds the module-wide .d paths of an output file map.
type outputFileMapEntry struct {
	EmitModuleDependencies string `json:"emit-module-dependencies"` // incremental builds
	Dependencies           string `json:"dependencies"`             // whole-module builds
}

// findDependencyFile returns the .d file of the target's last compile, or "". Its name
// depends on the compilation mode, so it is looked up in the output file map that
// xcodebuild passes to swiftc, where the "" key describes the whole module.
func findDependencyFile(objectsDir string) string {
	maps, _ := filepath.Glob(filepath.Join(objectsDir, "*-OutputFileMap.json"))
	var candidates []string
	for _, path := range maps {
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Debug("Failed to read output file map", "path", path, "err", err)
			continue
		}
		var entries map[string]outputFileMapEntry
		if err := json.Unmarshal(data, &entries); err != nil {
			slog.Debug("Failed to parse output file map", "path", path, "err", err)
			continue
		}
		candidates = append(candidates, entries[""].EmitModuleDependencies, entries[""].Dependencies)
	}
	// A whole-module build names both files but writes only one. The other may be left
	// from an incremental build.
	return newestFile(candidates)
}

// parseDependencyFile returns the paths in a Make-style dependency file, targets included.
func parseDependencyFile(data string) []string {
	// swiftc escapes only these characters: space and # with a backslash, $ with another $.
	const escapedSpace = "\x00"
	unescape := strings.NewReplacer(escapedSpace, " ", `\#`, "#", "$$", "$")
	// Not strings.Fields: other Unicode spaces are left unescaped in a path.
	paths := strings.FieldsFunc(strings.ReplaceAll(data, `\ `, escapedSpace), func(r rune) bool {
		return r == ' ' || r == '\n'
	})
	for i, p := range paths {
		paths[i] = unescape.Replace(p)
	}
	return paths
}

var moduleMapIncludeDirectiveRE = regexp.MustCompile(`^(umbrella header|umbrella|header)\s+"([^"]+)"`)

func collectFromDependencyFile(c *pathCollector, buildDir, dependencyFile string) error {
	data, err := os.ReadFile(dependencyFile)
	if err != nil {
		return err
	}

	generatedModuleMapsDir := filepath.Join(buildDir, "Build", "Intermediates.noindex", "GeneratedModuleMaps-iphonesimulator")
	if _, err := os.Stat(generatedModuleMapsDir); err == nil {
		c.addInclude(generatedModuleMapsDir)
	}

	for _, path := range parseDependencyFile(string(data)) {
		// Third-party module maps may live outside buildDir when a project generator
		// keeps checkouts or derived module maps in the workspace, so do not restrict
		// the paths to buildDir.
		if !isModuleMap(path) || isPrivateModuleMap(path) || isSDKOrToolchainModuleMap(path) {
			continue
		}
		if content, ok := c.addModuleMap(path); ok {
			collectModuleMapSearchPaths(c, filepath.Clean(path), content)
		}
	}
	c.logCounts(dependencyFile)
	return nil
}

// isModuleMap reports whether path has an extension that module maps use. clang still
// finds the old name module.map.
func isModuleMap(path string) bool {
	ext := filepath.Ext(path)
	return ext == ".modulemap" || ext == ".map"
}

// isPrivateModuleMap reports whether path is the private companion of another module
// map. clang loads it together with the public one, and rejects it when it comes first.
func isPrivateModuleMap(path string) bool {
	switch filepath.Base(path) {
	case "module.private.modulemap", "module_private.modulemap", "module_private.map":
		return true
	}
	return false
}

// isSDKOrToolchainModuleMap reports whether swiftc resolves the module map (e.g. UIKit,
// Foundation, Clang builtins) via -sdk/toolchain defaults. Those must not be added explicitly.
func isSDKOrToolchainModuleMap(path string) bool {
	path = filepath.Clean(path)
	sep := string(filepath.Separator)
	return strings.Contains(path, sep+"Platforms"+sep) && strings.Contains(path, sep+"SDKs"+sep) ||
		strings.Contains(path, sep+"Toolchains"+sep)
}

// collectModuleMapSearchPaths adds the -F or -I paths that the module map implies.
func collectModuleMapSearchPaths(c *pathCollector, moduleMapPath, content string) {
	// For framework-style module maps, add -F for the framework's parent.
	// Versioned frameworks or non-standard module map names are not covered here.
	if strings.HasSuffix(moduleMapPath, "/Modules/module.modulemap") {
		for current := filepath.Dir(moduleMapPath); current != "/" && current != "."; current = filepath.Dir(current) {
			if strings.HasSuffix(current, ".framework") {
				c.addFramework(filepath.Dir(current))
				break
			}
		}
		return
	}

	// For non-framework module maps, add referenced header or umbrella paths as -I.
	for line := range strings.SplitSeq(content, "\n") {
		m := moduleMapIncludeDirectiveRE.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) != 3 {
			continue
		}

		directive, targetPath := m[1], m[2]
		isRelative := !filepath.IsAbs(targetPath)
		if isRelative {
			targetPath = filepath.Join(filepath.Dir(moduleMapPath), targetPath)
		}
		info, err := os.Stat(targetPath)
		if err != nil {
			continue
		}
		if info.IsDir() {
			c.addInclude(targetPath)
		} else if directive == "header" && isRelative {
			c.addInclude(filepath.Dir(moduleMapPath))
		} else {
			c.addInclude(filepath.Dir(targetPath))
		}
	}
}

// HasPreviousBuild checks whether a .app bundle exists in the build products
// directory, indicating that a previous build can be reused.
func HasPreviousBuild(s *Settings, dirs ProjectDirs) bool {
	return FindAppBundle(s, dirs) != ""
}

// FindAppBundle returns the path of the built .app bundle, or "" if there is none.
// It first checks BuiltProductsDir (configuration-specific), then falls back
// to a glob across all configuration directories.
func FindAppBundle(s *Settings, dirs ProjectDirs) string {
	if !isApp(s.AppBundleName) {
		return ""
	}
	path := filepath.Join(s.BuiltProductsDir, s.AppBundleName)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	matches, _ := filepath.Glob(filepath.Join(dirs.Build, "Build", "Products", "*", escapeGlob(s.AppBundleName)))
	if len(matches) == 0 {
		return ""
	}
	slog.Debug("Found app bundle via glob", "path", matches[0])
	return matches[0]
}
