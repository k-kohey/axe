package main

import (
	"github.com/spf13/cobra"
)

var (
	watchSelector      string
	watchReuseBuild    bool
	watchStrict        bool
	watchHeadless      bool
	watchFresh         bool
	watchMaxThunkFiles int
	watchPreThunkDepth int
)

var previewWatchCmd = &cobra.Command{
	Use:   "watch <source-file.swift>",
	Short: "Watch a source file and hot-reload on changes",
	Long: `Watch the specified Swift source file for changes and hot-reload the preview.

	When the file body changes (computed properties, methods), the view is hot-reloaded
	without a full rebuild. Structural changes (stored properties, type signatures) trigger
	an automatic full rebuild.

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWatchLogic(args[0], watchSelector, watchReuseBuild, watchStrict, !watchHeadless, watchFresh, watchMaxThunkFiles, watchPreThunkDepth)
	},
}

func init() {
	previewWatchCmd.Flags().StringVar(&watchSelector, "preview", "", "select preview by title or index (e.g. --preview \"Dark Mode\" or --preview 1)")
	previewWatchCmd.Flags().BoolVar(&watchReuseBuild, "reuse-build", false, "start with the app from a previous build instead of building first, unless the source was saved after that build or the Index Store is missing")
	previewWatchCmd.Flags().BoolVar(&watchStrict, "strict", false, "fail instead of excluding code that cannot be hot-reloaded")
	previewWatchCmd.Flags().BoolVar(&watchHeadless, "headless", false, "run simulator headlessly without a display window")
	previewWatchCmd.Flags().IntVar(&watchMaxThunkFiles, "max-thunk-files", defaultMaxThunkFiles, "maximum number of tracked files for incremental thunk generation")
	previewWatchCmd.Flags().IntVar(&watchPreThunkDepth, "pre-thunk-depth", 0, "dependency depth for initial thunk generation (0=target only, 1=direct deps)")
	addAppFlags(previewWatchCmd)
	addDeviceFlag(previewWatchCmd)
	addFreshFlag(previewWatchCmd, &watchFresh, isCI())
	previewCmd.AddCommand(previewWatchCmd)
}
