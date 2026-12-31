package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
)

// Common flags shared by preview and all its subcommands via PersistentFlags.
var (
	previewProject       string
	previewWorkspace     string
	previewScheme        string
	previewConfiguration string
	previewDevice        string
	previewBuildInfo     string
	previewNetworkRules  string
	previewStoredValues  string
)

// Oneshot-specific flags.
var (
	previewSelector   string
	previewExpr       string
	previewReuseBuild bool
	previewFresh      bool
)

var previewCmd = &cobra.Command{
	Use:   "preview <source-file.swift>",
	Short: "Launch a SwiftUI preview via dynamic replacement",
	Long: `Aiming to reproduce the behavior of Xcode Previews,
	this command builds the project, compiles the #Preview of the source file into a dylib,
	and launches the app on a headless simulator with the dylib injected.
	The simulator is managed automatically in axe's dedicated device set. It keeps running
	for 10 minutes after the command exits, so that the next preview starts sooner. An app
	that did not change is not installed again. --fresh turns both off; it is the default
	in CI (when the CI environment variable is set).

	The project is resolved in this order:
	  1. --project / --workspace flags (highest priority)
	  2. Auto-detection: a single .xcworkspace or .xcodeproj in the current directory
	  3. PROJECT / WORKSPACE in .axerc

	--network-rules (or NETWORK_RULES in .axerc) names a JSON file that stubs, fails or
	proxies the app's URLSession requests without changing its code. In watch
	and serve mode, saving the file relaunches the app with the new rules.

	--stored-values (or STORED_VALUES in .axerc) names a JSON file with UserDefaults and
	keychain items, for example the token of a login session. They are stored before the
	app's code runs, and stay on the simulator:

	  {
	    "defaults": [{ "key": "isLoggedIn", "value": true }],
	    "keychain": [{ "service": "com.example.app", "account": "token", "valueFile": "~/token.txt" }]
	  }

	While watch or serve shows a preview, 'axe preview defaults' and 'axe preview keychain'
	read and write what the app has stored.

	By default the command runs in oneshot mode: build, launch, capture a screenshot
	to stdout (PNG), then clean up and exit. Exit 0 on success, exit 1 on failure.

	Oneshot mode shows the first #Preview of the source file, or the one that --preview
	selects. With --expr it shows a SwiftUI View, UIView or UIViewController that a Swift
	expression returns, so the file needs no #Preview:

	  axe preview HogeView.swift --expr 'HogeView(title: "a", isOn: .constant(true))' > a.png

	The expression can use the imports and the private types of the source file. An
	environment object that it does not provide crashes the preview, as it does in the app.

	Subcommands:
	  build     — build the project (xcodebuild phase only)
	  watch     — watch a source file and hot-reload on changes
	  serve     — run as multi-stream IDE backend (JSON Lines protocol)
	  report    — capture screenshots of all #Preview blocks
	  defaults  — read and write the UserDefaults of a running preview
	  keychain  — read and write the keychain items of a running preview
	  simulator — manage simulators for preview

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// An unset shell variable must not show the first #Preview instead.
		if cmd.Flags().Changed("expr") && strings.TrimSpace(previewExpr) == "" {
			return fmt.Errorf("--expr is blank: pass a Swift expression such as 'HogeView()'")
		}
		return runOneshotLogic(args[0])
	},
}

// resolveSourceFile validates and returns the absolute path for a source file argument.
func resolveSourceFile(sourceArg string) (string, error) {
	sourceFile, err := filepath.Abs(sourceArg)
	if err != nil {
		return "", fmt.Errorf("resolving source path: %w", err)
	}
	if _, err := os.Stat(sourceFile); err != nil {
		return "", fmt.Errorf("source file not found: %s", sourceFile)
	}
	return sourceFile, nil
}

// previewPreamble resolves project config and checks for idb_companion.
// Common setup shared by oneshot, watch, and serve modes.
func previewPreamble() (preview.ProjectConfig, error) {
	pc, err := resolveProjectConfig()
	if err != nil {
		return pc, err
	}
	if err := platform.CheckIDBCompanion(); err != nil {
		return pc, err
	}
	return pc, nil
}

// previewData is what the app of a preview gets from files instead of a server or its user.
type previewData struct {
	networkRules *nethook.Rules
	storedValues *storehook.Values
}

// loadPreviewData reads the files named by --network-rules and --stored-values or, where a flag
// is not set, by NETWORK_RULES and STORED_VALUES in .axerc. A field is nil when neither is set.
func loadPreviewData() (previewData, error) {
	rc := platform.ReadRC()
	var data previewData
	var err error
	if path := cmp.Or(previewNetworkRules, rc["NETWORK_RULES"]); path != "" {
		if data.networkRules, err = nethook.Load(path); err != nil {
			return previewData{}, err
		}
	}
	if path := cmp.Or(previewStoredValues, rc["STORED_VALUES"]); path != "" {
		if data.storedValues, err = storehook.LoadValues(path); err != nil {
			return previewData{}, err
		}
	}
	return data, nil
}

// runOneshotLogic executes a single preview capture (PNG to stdout).
func runOneshotLogic(sourceArg string) error {
	pc, err := previewPreamble()
	if err != nil {
		return err
	}
	data, err := loadPreviewData()
	if err != nil {
		return err
	}
	sourceFile, err := resolveSourceFile(sourceArg)
	if err != nil {
		return err
	}

	opts := preview.RunOptions{
		SourceFile:      sourceFile,
		PC:              pc,
		PreviewSelector: previewSelector,
		Expr:            previewExpr,
		PreferredDevice: previewDevice,
		ReuseBuild:      previewReuseBuild,
		NetworkRules:    data.networkRules,
		StoredValues:    data.storedValues,
		Reuse:           simulatorReuse(previewFresh),
	}
	opts.OnScreenshot = func(_ context.Context, data []byte) error {
		_, err = os.Stdout.Write(data)
		return err
	}

	return preview.Run(opts)
}

// validateThunkFlags checks that incremental thunk flags have valid values.
func validateThunkFlags(maxThunkFiles, preThunkDepth int) error {
	if maxThunkFiles < 0 {
		return fmt.Errorf("--max-thunk-files must be >= 0 (0 = unlimited), got %d", maxThunkFiles)
	}
	if preThunkDepth < 0 {
		return fmt.Errorf("--pre-thunk-depth must be >= 0, got %d", preThunkDepth)
	}
	return nil
}

// runWatchLogic starts preview in watch mode with hot-reload.
func runWatchLogic(sourceArg, selector string, reuseBuild, strict, noHeadless, fresh bool, maxThunkFiles, preThunkDepth int) error {
	if err := validateThunkFlags(maxThunkFiles, preThunkDepth); err != nil {
		return err
	}

	pc, err := previewPreamble()
	if err != nil {
		return err
	}
	data, err := loadPreviewData()
	if err != nil {
		return err
	}
	sourceFile, err := resolveSourceFile(sourceArg)
	if err != nil {
		return err
	}

	return preview.Run(preview.RunOptions{
		SourceFile:      sourceFile,
		PC:              pc,
		Watch:           true,
		PreviewSelector: selector,
		PreferredDevice: previewDevice,
		ReuseBuild:      reuseBuild,
		Strict:          strict,
		NoHeadless:      noHeadless,
		MaxThunkFiles:   maxThunkFiles,
		PreThunkDepth:   preThunkDepth,
		NetworkRules:    data.networkRules,
		StoredValues:    data.storedValues,
		Reuse:           simulatorReuse(fresh),
	})
}

// runServeLogic starts preview in multi-stream serve mode.
func runServeLogic(strict, fresh bool, maxThunkFiles, preThunkDepth int) error {
	if err := validateThunkFlags(maxThunkFiles, preThunkDepth); err != nil {
		return err
	}
	pc, err := previewPreamble()
	if err != nil {
		return err
	}
	data, err := loadPreviewData()
	if err != nil {
		return err
	}
	return preview.RunServe(pc, data.networkRules, data.storedValues, simulatorReuse(fresh), strict, maxThunkFiles, preThunkDepth)
}

// resolveProjectConfig resolves project settings using the following priority:
//  1. --project / --workspace flags (highest priority)
//  2. Auto-detection: a single .xcworkspace or .xcodeproj in the current directory
//  3. PROJECT / WORKSPACE in .axerc
//
// Shared by the preview command and its subcommands (e.g. report).
func resolveProjectConfig() (preview.ProjectConfig, error) {
	// Use local copies so that global flag variables are not mutated by
	// auto-detection or .axerc fallback. This prevents side effects between
	// successive calls (e.g. in tests) and keeps flag state predictable.
	project := previewProject
	workspace := previewWorkspace
	buildInfo := previewBuildInfo
	scheme := previewScheme
	configuration := previewConfiguration
	device := previewDevice

	// Priority 2: auto-detect from current directory when flags are not set.
	if project == "" && workspace == "" {
		project, workspace = platform.DetectXcodeProject()
	}

	// Priority 3: fall back to .axerc for unset flags.
	rc := platform.ReadRC()

	// Reject .axerc that declares both PROJECT and WORKSPACE — regardless of
	// whether CLI flags are set — because the file itself is misconfigured.
	if rc["PROJECT"] != "" && rc["WORKSPACE"] != "" {
		// Allow: a CLI flag already resolved the project/workspace, so the
		// conflicting .axerc values are simply ignored.
		if previewProject == "" && previewWorkspace == "" {
			return preview.ProjectConfig{}, fmt.Errorf(
				"PROJECT and WORKSPACE in .axerc are mutually exclusive; remove one of them")
		}
	}

	if project == "" && workspace == "" {
		if rc["WORKSPACE"] != "" {
			workspace = rc["WORKSPACE"]
		} else if rc["PROJECT"] != "" {
			project = rc["PROJECT"]
		}
	}
	if scheme == "" && rc["SCHEME"] != "" {
		scheme = rc["SCHEME"]
	}
	if configuration == "" && rc["CONFIGURATION"] != "" {
		configuration = rc["CONFIGURATION"]
	}
	if device == "" && rc["DEVICE"] != "" {
		device = rc["DEVICE"]
		// Write back so that subcommand logic can reference previewDevice.
		previewDevice = device
	}
	// Write back scheme so that subcommand logic can reference previewScheme.
	if previewScheme == "" && scheme != "" {
		previewScheme = scheme
	}

	if buildInfo == "" && rc["BUILD_INFO"] != "" {
		buildInfo = rc["BUILD_INFO"]
	}
	if buildInfo != "" {
		// Build info mode: another build system builds the app; no project or scheme is needed.
		pc, err := preview.NewProjectConfig(project, workspace, scheme, configuration)
		if err != nil {
			return pc, err
		}
		if pc.BuildInfoPath, err = filepath.Abs(buildInfo); err != nil {
			return pc, err
		}
		pc.Root, err = os.Getwd()
		return pc, err
	}

	if project != "" && workspace != "" {
		return preview.ProjectConfig{}, fmt.Errorf("--project and --workspace are mutually exclusive")
	}
	if project == "" && workspace == "" {
		return preview.ProjectConfig{}, fmt.Errorf("either --project or --workspace is required. Place a single .xcodeproj or .xcworkspace in the current directory, or set PROJECT/WORKSPACE in .axerc")
	}
	if scheme == "" {
		return preview.ProjectConfig{}, fmt.Errorf("--scheme is required. Use the flag or set SCHEME in .axerc")
	}

	return preview.NewProjectConfig(project, workspace, scheme, configuration)
}

func init() {
	// Common flags inherited by all subcommands.
	previewCmd.PersistentFlags().StringVar(&previewProject, "project", "", "path to .xcodeproj")
	previewCmd.PersistentFlags().StringVar(&previewWorkspace, "workspace", "", "path to .xcworkspace")
	previewCmd.PersistentFlags().StringVar(&previewScheme, "scheme", "", "Xcode scheme to build")
	previewCmd.PersistentFlags().StringVar(&previewConfiguration, "configuration", "", "build configuration (e.g. Debug, Release)")
	previewCmd.PersistentFlags().StringVar(&previewDevice, "device", "", "simulator UDID to use for preview (overrides .axerc DEVICE and global default)")
	previewCmd.PersistentFlags().StringVar(&previewBuildInfo, "build-info", "", "BuildInfo JSON describing an already built app; skips xcodebuild (overrides .axerc BUILD_INFO)")
	previewCmd.PersistentFlags().StringVar(&previewNetworkRules, "network-rules", "", "JSON file with rules that stub, fail or proxy the app's URLSession requests (overrides .axerc NETWORK_RULES)")
	previewCmd.PersistentFlags().StringVar(&previewStoredValues, "stored-values", "", "JSON file with UserDefaults and keychain items that the app starts with, such as a login session (overrides .axerc STORED_VALUES)")

	// Oneshot-specific flags.
	previewCmd.Flags().StringVar(&previewSelector, "preview", "", "select preview by title or index (e.g. --preview \"Dark Mode\" or --preview 1)")
	previewCmd.Flags().StringVar(&previewExpr, "expr", "", "show a Swift expression instead of a #Preview (e.g. --expr 'HogeView(title: \"a\")')")
	previewCmd.MarkFlagsMutuallyExclusive("preview", "expr")
	previewCmd.Flags().BoolVar(&previewReuseBuild, "reuse-build", false, "skip xcodebuild and reuse artifacts from a previous build (later source changes are not shown)")
	// There is only one way to compile thunks now. The flag remains so that scripts keep working.
	previewCmd.Flags().Bool("full-thunk", false, "")
	_ = previewCmd.Flags().MarkDeprecated("full-thunk", "it has no effect anymore")

	addFreshFlag(previewCmd, &previewFresh, isCI())

	rootCmd.AddCommand(previewCmd)
}
