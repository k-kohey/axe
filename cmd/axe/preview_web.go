package main

import "github.com/spf13/cobra"

var (
	webPort   int
	webStrict bool
	webFresh  bool
)

var previewWebCmd = &cobra.Command{
	Use:   "web [source-file.swift]",
	Short: "Show previews with hot reload in the browser (experimental)",
	Long: `This command is experimental and may change or go away. We are considering merging it with 'axe
	preview serve', which would then be an HTTP server.

	Show previews on a local web page, which follows every edit and passes clicks and text on
	to the app, as the VS Code extension does. The page also works in the browser panel of an AI
	agent, but not in panels that put it into a frame, like the Simple Browser of VS Code. Choose
	another file or device on the page; without a source file, it starts with that.

	The preview starts on the simulator that --device or DEVICE in .axerc names, or else on that of 'axe
	preview simulator default', or on another one like it if that is in use. Without either, it starts on
	any simulator of the latest iPhone.

	Only this Mac can open the page. Websites cannot use the server through your browser, but any
	other program on this Mac can, without a password.

	Requires idb_companion (install via: brew install facebook/fb/idb-companion).`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		var source string
		if len(args) > 0 {
			source = args[0]
		}
		return runWebLogic(source, webPort, webStrict, webFresh)
	},
}

func init() {
	previewWebCmd.Flags().IntVar(&webPort, "port", 0, "port of the page (0 = any free port)")
	previewWebCmd.Flags().BoolVar(&webStrict, "strict", false, "fail instead of excluding code that cannot be hot-reloaded")
	addAppFlags(previewWebCmd)
	addDeviceFlag(previewWebCmd)
	addFreshFlag(previewWebCmd, &webFresh, isCI())
	previewCmd.AddCommand(previewWebCmd)
}
