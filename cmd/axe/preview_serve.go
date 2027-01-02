package main

import (
	"github.com/spf13/cobra"
)

var (
	serveStrict        bool
	serveFresh         bool
	serveMaxThunkFiles int
	servePreThunkDepth int
)

var previewServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run as multi-stream IDE backend (JSON Lines protocol)",
	Long: `Run as a multi-stream IDE backend. No source file argument is needed;
	streams are managed via JSON Lines commands on stdin (AddStream/RemoveStream),
	and events (Frame/StreamStarted/StreamStopped/StreamStatus) are emitted on stdout.
	AddStream names the device type and the iOS version, so there is no --device.

	This mode is used by the VS Code / Cursor extension for real-time preview.

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runServeLogic(serveStrict, serveFresh, serveMaxThunkFiles, servePreThunkDepth)
	},
}

func init() {
	previewServeCmd.Flags().BoolVar(&serveStrict, "strict", false, "fail instead of excluding code that cannot be hot-reloaded")
	previewServeCmd.Flags().IntVar(&serveMaxThunkFiles, "max-thunk-files", defaultMaxThunkFiles, "maximum number of tracked files for incremental thunk generation")
	previewServeCmd.Flags().IntVar(&servePreThunkDepth, "pre-thunk-depth", 0, "dependency depth for initial thunk generation (0=target only, 1=direct deps)")
	addAppFlags(previewServeCmd)
	addFreshFlag(previewServeCmd, &serveFresh, isCI())
	previewCmd.AddCommand(previewServeCmd)
}
