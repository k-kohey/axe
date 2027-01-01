package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/view"
	"github.com/spf13/cobra"
)

var (
	viewDepth       int
	viewFrontmost   bool
	viewSwiftUI     string
	viewInteractive bool
	viewSimulator   string
)

var viewCmd = &cobra.Command{
	Use:   "view [0xADDRESS]",
	Short: "Display view hierarchy tree, or detail for a specific view",
	Long: `Without arguments, displays the UIKit view hierarchy as a tree.
With a 0x address argument, shows detailed info for that specific view.

The app can also be a running preview. If the app runs more than once, axe inspects the one that
'axe ps' lists first, so your app takes precedence over its preview. Choose another simulator
with --simulator.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		device := platform.ResolveSimulator(viewSimulator)
		if viewInteractive {
			return backend.viewInteractive(appName, device)
		}
		if len(args) == 1 {
			return runDetail(cmd.OutOrStdout(), args[0], device)
		}
		return runTree(cmd.OutOrStdout(), device)
	},
}

func runTree(out io.Writer, device string) error {
	tree, err := backend.viewTree(appName, viewDepth, viewFrontmost, device)
	if err != nil {
		return err
	}
	return view.PresentTreeYAML(out, tree)
}

func runDetail(out io.Writer, address, device string) error {
	if !strings.HasPrefix(address, "0x") {
		return fmt.Errorf("address must start with 0x (e.g. 0x10150e5a0)")
	}
	if viewSwiftUI != "none" && viewSwiftUI != "compact" && viewSwiftUI != "full" {
		return fmt.Errorf("--swiftui must be one of: none, compact, full")
	}

	detail, err := backend.viewDetail(appName, address, viewSwiftUI, device)
	if err != nil {
		return err
	}
	return view.PresentDetailYAML(out, detail)
}

func init() {
	viewCmd.Flags().IntVar(&viewDepth, "depth", 0, "maximum depth to display (tree mode)")
	viewCmd.Flags().BoolVar(&viewFrontmost, "frontmost", false, "show only the frontmost view controller's subtree (tree mode)")
	viewCmd.Flags().StringVar(&viewSwiftUI, "swiftui", "none",
		`SwiftUI tree display mode: none, compact, full (detail mode). Output can be large; use with yq for filtering (e.g. yq '.swiftui')`)
	viewCmd.Flags().BoolVarP(&viewInteractive, "interactive", "i", false,
		"interactive tree navigation mode (TUI)")
	viewCmd.Flags().StringVar(&viewSimulator, "simulator", "", "UDID or name of the simulator, as 'axe ps' lists it")
	rootCmd.AddCommand(viewCmd)
}
