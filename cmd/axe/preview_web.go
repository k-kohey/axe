package main

import (
	"errors"

	"github.com/spf13/cobra"
)

var (
	webPort          int
	webStrict        bool
	webFresh         bool
	webMaxThunkFiles int
	webPreThunkDepth int
)

var previewWebCmd = &cobra.Command{
	Use:   "web <source-file.swift>",
	Short: "Show a preview with hot reload in the browser (experimental)",
	Long: `Show the preview of the source file on a local web page, which follows every edit and
	passes clicks and keys on to the app, as the VS Code extension does. The page also works in
	the browser panel of an editor or an AI agent.

	Only this Mac can open the page. Websites cannot use the server through your browser, but any
	other program on this Mac can, without a password.

	The preview runs on the latest iPhone that Xcode has a simulator for.

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// DEVICE in .axerc is for the other commands. A flag is meant for this one.
		if cmd.Flags().Changed("device") {
			return errors.New("axe preview web does not support --device yet: it uses the latest iPhone")
		}
		return runWebLogic(args[0], webPort, webStrict, webFresh, webMaxThunkFiles, webPreThunkDepth)
	},
}

func init() {
	previewWebCmd.Flags().IntVar(&webPort, "port", 0, "port of the page (0 = any free port)")
	previewWebCmd.Flags().BoolVar(&webStrict, "strict", false, "fail instead of excluding code that cannot be hot-reloaded")
	previewWebCmd.Flags().IntVar(&webMaxThunkFiles, "max-thunk-files", 32, "maximum number of tracked files for incremental thunk generation")
	previewWebCmd.Flags().IntVar(&webPreThunkDepth, "pre-thunk-depth", 0, "dependency depth for initial thunk generation (0=target only, 1=direct deps)")
	addFreshFlag(previewWebCmd, &webFresh, isCI())
	previewCmd.AddCommand(previewWebCmd)
}
