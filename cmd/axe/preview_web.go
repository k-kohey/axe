package main

import "github.com/spf13/cobra"

var (
	webPort          int
	webStrict        bool
	webFresh         bool
	webMaxThunkFiles int
	webPreThunkDepth int
)

var previewWebCmd = &cobra.Command{
	Use:   "web [source-file.swift]",
	Short: "Show previews with hot reload in the browser",
	Long: `Show previews on a local web page, which follows every edit and passes clicks and text on
	to the app, as the VS Code extension does. The page also works in the browser panel of an AI
	agent, but not in panels that put it into a frame, like the Simple Browser of VS Code. Choose
	another file or device on the page; without a source file, it starts with that.

	The preview runs on a simulator of the same device type and iOS version as the one that --device
	names, or else the one of 'axe preview simulator default', or else the latest iPhone.

	Only this Mac can open the page. Websites cannot use the server through your browser, but any
	other program on this Mac can, without a password.

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		var source string
		if len(args) > 0 {
			source = args[0]
		}
		return runWebLogic(source, webPort, webStrict, webFresh, webMaxThunkFiles, webPreThunkDepth)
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
