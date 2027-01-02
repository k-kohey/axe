package main

import "github.com/spf13/cobra"

// The flags that several preview commands have in common. Each command adds those that it uses, instead
// of inheriting all of them from previewCmd: a flag without an effect has to be an error.
var (
	previewProject      projectSettings
	previewDevice       string
	previewNetworkRules string
	previewStoredValues string
)

// addProjectFlags adds the flags that tell how xcodebuild builds the app.
func addProjectFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&previewProject.project, "project", "", "path to .xcodeproj")
	cmd.Flags().StringVar(&previewProject.workspace, "workspace", "", "path to .xcworkspace")
	cmd.Flags().StringVar(&previewProject.scheme, "scheme", "", "Xcode scheme to build")
	cmd.Flags().StringVar(&previewProject.configuration, "configuration", "", "build configuration (e.g. Debug, Release)")
}

// addAppFlags adds the flags that tell which app shows the previews, and what it gets.
func addAppFlags(cmd *cobra.Command) {
	addProjectFlags(cmd)
	cmd.Flags().StringVar(&previewProject.buildInfo, "build-info", "", "BuildInfo JSON describing an already built app, instead of a project for xcodebuild (overrides .axerc BUILD_INFO)")
	cmd.Flags().StringVar(&previewNetworkRules, "network-rules", "", "JSON file with rules that stub, fail or proxy the app's URLSession requests (overrides .axerc NETWORK_RULES)")
	cmd.Flags().StringVar(&previewStoredValues, "stored-values", "", "JSON file with UserDefaults and keychain items that the app starts with, such as a login session (overrides .axerc STORED_VALUES)")
}

// addDeviceFlag adds --device to a command that shows previews on a simulator of the user's choice.
func addDeviceFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&previewDevice, "device", "", "simulator UDID to use for preview (overrides .axerc DEVICE and global default)")
}

// defaultMaxThunkFiles limits how many files a hot reload compiles.
const defaultMaxThunkFiles = 32
