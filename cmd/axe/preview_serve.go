package main

import (
	"github.com/spf13/cobra"
)

var (
	servePort          int
	serveStrict        bool
	serveFresh         bool
	serveMaxThunkFiles int
	servePreThunkDepth int
)

var previewServeCmd = &cobra.Command{
	Use:   "serve [source-file.swift]",
	Short: "Show previews in the browser and to other programs over HTTP",
	Long: `Show previews over HTTP, with hot reload. axe prints the address of a page that follows every edit
	and passes clicks and text on to the app. The page also works in the browser panel of an AI agent,
	but not in panels that put it into a frame, like the Simple Browser of VS Code. Without a source file,
	it starts with a choice of one.

	Programs use the same server: below the address, openapi.json describes what they can send. For example,
	an agent can have a file shown, wait until an edit is on the screen and then take a screenshot
	with simctl. The VS Code / Cursor extension works the same way. Without a terminal, axe prints
	{"hello":{"url":"..."}} on stdout.

	A preview starts on the simulator that --device or DEVICE in .axerc names, or else on that of 'axe
	preview simulator default', or on another one like it if that is in use. Without either, it starts on
	any simulator of the latest iPhone. Clients can choose another device.

	Only this Mac can connect. The address contains a random part that works like a password. With --port,
	which makes the address predictable, there is none: then any program of any user on this Mac can use the
	server, and run Swift code as you. Websites cannot do so in either case.

	Unless it runs in a terminal, axe ends by itself after 10 minutes without a client, and with an open page
	after an hour without an edit of a Swift file, an input or another request. Programs that start axe for
	themselves, such as the VS Code / Cursor extension, can keep it longer.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		var source string
		if len(args) > 0 {
			source = args[0]
		}
		return runServeLogic(source, servePort, serveStrict, serveFresh, serveMaxThunkFiles, servePreThunkDepth)
	},
}

func init() {
	previewServeCmd.Flags().IntVar(&servePort, "port", 0, "port of the server, which then needs no password (0 = any free port)")
	previewServeCmd.Flags().BoolVar(&serveStrict, "strict", false, "fail instead of excluding code that cannot be hot-reloaded")
	previewServeCmd.Flags().IntVar(&serveMaxThunkFiles, "max-thunk-files", defaultMaxThunkFiles, "maximum number of tracked files for incremental thunk generation")
	previewServeCmd.Flags().IntVar(&servePreThunkDepth, "pre-thunk-depth", 0, "dependency depth for initial thunk generation (0=target only, 1=direct deps)")
	addAppFlags(previewServeCmd)
	addDeviceFlag(previewServeCmd)
	addFreshFlag(previewServeCmd, &serveFresh, isCI())
	previewCmd.AddCommand(previewServeCmd)
}
