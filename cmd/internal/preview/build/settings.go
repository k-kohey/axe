package build

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// Settings holds values extracted from xcodebuild -showBuildSettings,
// plus additional compiler paths extracted from the files that the build leaves.
type Settings struct {
	TargetName       string // names the intermediates directory of the target; empty with build info
	ModuleName       string // valid Swift identifier, so it can differ from the target and app names
	AppBundleName    string // file name of the product, e.g. "Hoge.app"
	BundleID         string // axe-prefixed bundle ID (used for terminate/launch)
	OriginalBundleID string // original bundle ID from xcodebuild
	BuiltProductsDir string
	DeploymentTarget string
	SwiftVersion     string

	// SwiftFlags are the swiftc flags that decide what the code of a module means (compilation
	// conditions, optional syntax, language features). Thunks repeat that code, so they need them
	// too. Some features are also part of the types of symbols: without them, a replacement
	// compiles but does not take effect.
	SwiftFlags []string
	// SwiftFlagsModule is the module that is built with SwiftFlags ("" = unknown).
	SwiftFlagsModule string

	// Fields below are populated by ExtractCompilerPaths after build.
	ExtraIncludePaths   []string // additional -I paths (SPM C module headers)
	ExtraFrameworkPaths []string // additional -F paths (e.g. PackageFrameworks)
	ExtraModuleMapFiles []string // -fmodule-map-file= paths (generated ObjC module maps)

	// SourceModules maps absolute source paths to their module, when known from build info.
	// It takes precedence over index store lookups (which depend on how paths were recorded).
	SourceModules map[string]string
}

// ModuleForSource returns the module of sourceFile recorded in SourceModules, or "".
func (s *Settings) ModuleForSource(sourceFile string) string {
	if s == nil {
		return ""
	}
	if m, ok := s.SourceModules[sourceFile]; ok {
		return m
	}
	if resolved, err := filepath.EvalSymlinks(sourceFile); err == nil {
		return s.SourceModules[resolved]
	}
	return ""
}

// Clone returns a deep copy of the Settings. Use this when multiple goroutines
// need independent copies (e.g. per-stream settings in multi-stream mode)
// to avoid data races on the mutable slice fields.
func (s *Settings) Clone() *Settings {
	c := *s
	c.SwiftFlags = append([]string(nil), s.SwiftFlags...)
	c.ExtraIncludePaths = append([]string(nil), s.ExtraIncludePaths...)
	c.ExtraFrameworkPaths = append([]string(nil), s.ExtraFrameworkPaths...)
	c.ExtraModuleMapFiles = append([]string(nil), s.ExtraModuleMapFiles...)
	c.SourceModules = maps.Clone(s.SourceModules)
	return &c
}

// featureSettings lists the build settings for language features that change what the code in a
// body means or the type of a symbol. Features that only add diagnostics are left out. Swift 6
// has most of them turned on already; swiftc then only warns about the flag.
var featureSettings = []struct {
	setting, feature string
	approachable     bool // turned on by SWIFT_APPROACHABLE_CONCURRENCY as well
}{
	{"SWIFT_UPCOMING_FEATURE_DISABLE_OUTWARD_ACTOR_ISOLATION", "DisableOutwardActorInference", true},
	{"SWIFT_UPCOMING_FEATURE_GLOBAL_ACTOR_ISOLATED_TYPES_USABILITY", "GlobalActorIsolatedTypesUsability", true},
	{"SWIFT_UPCOMING_FEATURE_INFER_SENDABLE_FROM_CAPTURES", "InferSendableFromCaptures", true},
	{"SWIFT_UPCOMING_FEATURE_INFER_ISOLATED_CONFORMANCES", "InferIsolatedConformances", true},
	{"SWIFT_UPCOMING_FEATURE_NONISOLATED_NONSENDING_BY_DEFAULT", "NonisolatedNonsendingByDefault", true},
	{"SWIFT_UPCOMING_FEATURE_FORWARD_TRAILING_CLOSURES", "ForwardTrailingClosures", false},
	{"SWIFT_UPCOMING_FEATURE_IMPLICIT_OPEN_EXISTENTIALS", "ImplicitOpenExistentials", false},
	{"SWIFT_UPCOMING_FEATURE_IMPORT_OBJC_FORWARD_DECLS", "ImportObjcForwardDeclarations", false},
}

// flagsFromBuildSettings derives Settings.SwiftFlags from the build settings that the project
// sets. The settings that follow from them are not listed by xcodebuild, so the defaults are
// repeated here from Xcode's Swift.xcspec.
func flagsFromBuildSettings(settings map[string]string) []string {
	var flags []string
	for condition := range strings.FieldsSeq(settings["SWIFT_ACTIVE_COMPILATION_CONDITIONS"]) {
		flags = append(flags, "-D", condition)
	}
	if settings["SWIFT_ENABLE_BARE_SLASH_REGEX"] != "NO" {
		flags = append(flags, "-enable-bare-slash-regex")
	}
	for _, f := range featureSettings {
		value := settings[f.setting] // YES, NO or MIGRATE, which only adds diagnostics
		if value == "" && f.approachable {
			value = settings["SWIFT_APPROACHABLE_CONCURRENCY"]
		}
		if value == "YES" {
			flags = append(flags, "-enable-upcoming-feature", f.feature)
		}
	}
	if isolation := settings["SWIFT_DEFAULT_ACTOR_ISOLATION"]; isolation != "" {
		flags = append(flags, "-default-isolation", isolation)
	}
	return append(flags, flagsFromArguments(strings.Fields(settings["OTHER_SWIFT_FLAGS"]))...)
}

// flagsFromArguments picks the flags that belong in Settings.SwiftFlags out of swiftc arguments.
func flagsFromArguments(args []string) []string {
	// -Xfrontend only passes the flag after it on to a later stage of swiftc itself.
	args = slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "-Xfrontend" })
	var flags []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "-Xcc", "-Xlinker", "-Xclang-linker", "-Xllvm":
			i++ // The next argument is for another tool, where -D has nothing to do with Swift.
		case "-D", "-enable-upcoming-feature", "-enable-experimental-feature", "-default-isolation":
			if i++; i < len(args) {
				flags = append(flags, arg, args[i])
			}
		default:
			if strings.HasPrefix(arg, "-D") || strings.HasPrefix(arg, "-default-isolation=") || arg == "-enable-bare-slash-regex" {
				flags = append(flags, arg)
			}
		}
	}
	return flags
}
