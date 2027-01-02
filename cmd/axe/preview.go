package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/web"
	"github.com/k-kohey/axe/internal/procgroup"
	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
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
	proxies the app's URLSession requests without changing its code. In watch,
	web and serve mode, saving the file relaunches the app with the new rules.

	--stored-values (or STORED_VALUES in .axerc) names a JSON file with UserDefaults and
	keychain items, for example the token of a login session. They are stored before the
	app's code runs, and stay on the simulator:

	  {
	    "defaults": [{ "key": "isLoggedIn", "value": true }],
	    "keychain": [{ "service": "com.example.app", "account": "token", "valueFile": "~/token.txt" }]
	  }

	While watch, web or serve shows a preview, 'axe preview defaults' and 'axe preview keychain'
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
	  web       — show previews with hot reload in the browser (experimental)
	  report    — capture screenshots of all #Preview blocks
	  defaults  — read and write the UserDefaults of a running preview
	  keychain  — read and write the keychain items of a running preview
	  simulator — manage simulators for preview`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// An unset shell variable must not show the first #Preview instead.
		if cmd.Flags().Changed("expr") && strings.TrimSpace(previewExpr) == "" {
			return fmt.Errorf("--expr is blank: pass a Swift expression such as 'HogeView()'")
		}
		return runOneshotLogic(args[0], cmd.OutOrStdout())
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

// previewPreamble resolves the project and prepares for the use of simulators.
// Common setup shared by oneshot, watch, web and serve modes.
func previewPreamble() (preview.ProjectConfig, error) {
	pc, err := resolveProjectConfig()
	if err != nil {
		return pc, err
	}
	return pc, prepareSimulators()
}

// prepareSimulators can start a compiler, which Ctrl-C has to end as well.
func prepareSimulators() error {
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()
	return backend.prepareSimulators(ctx)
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

// runOneshotLogic executes a single preview capture and writes the PNG to out.
func runOneshotLogic(sourceArg string, out io.Writer) error {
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
		Options: preview.Options{
			PC:           pc,
			NetworkRules: data.networkRules,
			StoredValues: data.storedValues,
			Reuse:        simulatorReuse(previewFresh),
		},
		SourceFile:      sourceFile,
		PreviewSelector: previewSelector,
		Expr:            previewExpr,
		PreferredDevice: resolveDevice(),
		ReuseBuild:      previewReuseBuild,
	}
	opts.OnScreenshot = func(_ context.Context, data []byte) error {
		_, err := out.Write(data)
		return err
	}

	return backend.run(opts)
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

	return backend.run(preview.RunOptions{
		Options: preview.Options{
			PC:            pc,
			Strict:        strict,
			MaxThunkFiles: maxThunkFiles,
			PreThunkDepth: preThunkDepth,
			NetworkRules:  data.networkRules,
			StoredValues:  data.storedValues,
			Reuse:         simulatorReuse(fresh),
		},
		SourceFile:      sourceFile,
		Watch:           true,
		PreviewSelector: selector,
		PreferredDevice: resolveDevice(),
		ReuseBuild:      reuseBuild,
		NoHeadless:      noHeadless,
	})
}

// streamOptions returns the options of the commands that show streams: serve and web.
func streamOptions(strict, fresh bool, maxThunkFiles, preThunkDepth int) (preview.Options, error) {
	if err := validateThunkFlags(maxThunkFiles, preThunkDepth); err != nil {
		return preview.Options{}, err
	}
	pc, err := previewPreamble()
	if err != nil {
		return preview.Options{}, err
	}
	data, err := loadPreviewData()
	if err != nil {
		return preview.Options{}, err
	}
	return preview.Options{
		PC:            pc,
		Strict:        strict,
		MaxThunkFiles: maxThunkFiles,
		PreThunkDepth: preThunkDepth,
		NetworkRules:  data.networkRules,
		StoredValues:  data.storedValues,
		Reuse:         simulatorReuse(fresh),
	}, nil
}

// runServeLogic starts preview in multi-stream serve mode.
func runServeLogic(strict, fresh bool, maxThunkFiles, preThunkDepth int) error {
	opts, err := streamOptions(strict, fresh, maxThunkFiles, preThunkDepth)
	if err != nil {
		return err
	}
	return backend.serve(opts)
}

// runWebLogic shows previews in the browser. Without a source file, the user chooses one there.
func runWebLogic(sourceArg string, port int, strict, fresh bool) error {
	opts, err := streamOptions(strict, fresh, defaultMaxThunkFiles, 0)
	if err != nil {
		return err
	}
	var sourceFile string
	if sourceArg != "" {
		if sourceFile, err = resolveSourceFile(sourceArg); err != nil {
			return err
		}
	}
	return backend.web(web.Options{Options: opts, SourceFile: sourceFile, PreferredDevice: resolveDevice(), Port: port})
}

// projectSettings say what to build and where to show it. An empty one is not set.
type projectSettings struct {
	project, workspace    string
	scheme, configuration string
	buildInfo             string
}

// xcodebuildFlag returns a flag that is set and that only xcodebuild can follow, or "". The project is none
// of them: its directory is where the paths in a BuildInfo start.
func (flags projectSettings) xcodebuildFlag() string {
	switch {
	case flags.scheme != "":
		return "--scheme"
	case flags.configuration != "":
		return "--configuration"
	default:
		return ""
	}
}

// withDefaults fills in what the flags leave open and checks the result. The values come from
// .axerc, but for the project, detect comes first. It returns the project or workspace in the
// current directory, if there is exactly one.
func (flags projectSettings) withDefaults(rc map[string]string, detect func() (project, workspace string)) (projectSettings, error) {
	flag := flags.xcodebuildFlag()
	if flag != "" && flags.buildInfo != "" {
		return flags, fmt.Errorf("--build-info and %s are mutually exclusive: xcodebuild does not build an app that --build-info describes", flag)
	}
	s := projectSettings{
		project:       flags.project,
		workspace:     flags.workspace,
		scheme:        cmp.Or(flags.scheme, rc["SCHEME"]),
		configuration: cmp.Or(flags.configuration, rc["CONFIGURATION"]),
		buildInfo:     flags.buildInfo,
	}
	if flag == "" { // otherwise the user wants xcodebuild this time
		s.buildInfo = cmp.Or(s.buildInfo, rc["BUILD_INFO"])
	}
	if s.project == "" && s.workspace == "" {
		if rc["PROJECT"] != "" && rc["WORKSPACE"] != "" {
			return s, errors.New("PROJECT and WORKSPACE in .axerc are mutually exclusive; remove one of them")
		}
		s.project, s.workspace = detect()
	}
	if s.project == "" && s.workspace == "" {
		s.project, s.workspace = rc["PROJECT"], rc["WORKSPACE"]
	}

	switch {
	case s.project != "" && s.workspace != "":
		return s, errors.New("--project and --workspace are mutually exclusive")
	case s.buildInfo != "":
		return s, nil // another build system builds the app; no project or scheme is needed
	case s.project == "" && s.workspace == "":
		return s, errors.New("either --project or --workspace is required. Place a single .xcodeproj or .xcworkspace in the current directory, or set PROJECT/WORKSPACE in .axerc")
	case s.scheme == "":
		return s, errors.New("--scheme is required. Use the flag or set SCHEME in .axerc")
	}
	return s, nil
}

// resolveProjectConfig returns the project that the flags, the current directory and .axerc ask for.
// Shared by the preview command and its subcommands (e.g. report).
func resolveProjectConfig() (pc preview.ProjectConfig, err error) {
	s, err := previewProject.withDefaults(platform.ReadRC(), platform.DetectXcodeProject)
	if err != nil {
		return pc, err
	}
	pc, err = preview.NewProjectConfig(s.project, s.workspace, s.scheme, s.configuration)
	if err != nil || s.buildInfo == "" {
		return pc, err
	}
	if pc.BuildInfoPath, err = filepath.Abs(s.buildInfo); err != nil {
		return pc, err
	}
	pc.Root, err = os.Getwd()
	return pc, err
}

// resolveDevice returns the UDID of the simulator that the user wants, or "" for the default one.
func resolveDevice() string {
	return cmp.Or(previewDevice, platform.ReadRC()["DEVICE"])
}

func init() {
	addAppFlags(previewCmd)
	addDeviceFlag(previewCmd)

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
