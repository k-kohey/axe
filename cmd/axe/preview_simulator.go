package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/spf13/cobra"
)

var simulatorCmd = &cobra.Command{
	Use:   "simulator",
	Short: "Manage simulators for preview",
	Long:  `Add, remove, and configure simulators used by axe preview.`,
}

// --- list ---

var (
	simulatorListAvailable bool
	simulatorListJSON      bool
)

var simulatorListCmd = &cobra.Command{
	Use:   "list",
	Short: "List managed simulators or available device types",
	Args:  cobra.NoArgs,
	RunE:  runSimulatorList,
}

func runSimulatorList(cmd *cobra.Command, args []string) error {
	if simulatorListAvailable {
		return runSimulatorListAvailable(cmd.OutOrStdout())
	}
	return runSimulatorListManaged(cmd.OutOrStdout())
}

func runSimulatorListManaged(out io.Writer) error {
	store, err := platform.NewConfigStore()
	if err != nil {
		return err
	}

	managed, err := platform.ListManaged(backend.simctl, store)
	if err != nil {
		return err
	}

	if simulatorListJSON {
		// Ensure empty list is [] not null.
		if managed == nil {
			managed = []platform.ManagedSimulator{}
		}
		return printJSON(out, managed)
	}

	if len(managed) == 0 {
		_, _ = fmt.Fprintln(out, "No managed simulators. Use 'axe preview simulator add' to create one.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "  \tUDID\tNAME\tRUNTIME\tSTATE")
	for _, s := range managed {
		marker := " "
		if s.IsDefault {
			marker = "*"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", marker, s.UDID, s.Name, s.Runtime, s.State)
	}
	return w.Flush()
}

func runSimulatorListAvailable(out io.Writer) error {
	available, err := platform.ListAvailable(backend.simctl)
	if err != nil {
		return err
	}

	if simulatorListJSON {
		if available == nil {
			available = []platform.AvailableDeviceType{}
		}
		return printJSON(out, available)
	}

	if len(available) == 0 {
		_, _ = fmt.Fprintln(out, "No available device types found.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "DEVICE TYPE\tIDENTIFIER\tRUNTIMES")
	for _, dt := range available {
		runtimes := make([]string, len(dt.Runtimes))
		for i, r := range dt.Runtimes {
			runtimes[i] = r.Name
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", dt.Name, dt.Identifier, joinShort(runtimes, 3))
	}
	return w.Flush()
}

func printJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

// joinShort joins up to maxN strings with ", " and says how many it leaves out.
func joinShort(ss []string, maxN int) string {
	if len(ss) <= maxN {
		return strings.Join(ss, ", ")
	}
	return fmt.Sprintf("%s, ... (+%d)", strings.Join(ss[:maxN], ", "), len(ss)-maxN)
}

// --- add ---

var (
	simulatorAddDeviceType string
	simulatorAddRuntime    string
	simulatorAddSetDefault bool
	simulatorAddJSON       bool
)

var simulatorAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add a new simulator for preview",
	Long: `Create a new simulator in axe's device set.

Use 'axe preview simulator list --available' to find device type and runtime identifiers.

Example:
  axe preview simulator add \
    --device-type com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro \
    --runtime com.apple.CoreSimulator.SimRuntime.iOS-27-0`,
	Args: cobra.NoArgs,
	RunE: runSimulatorAdd,
}

func runSimulatorAdd(cmd *cobra.Command, args []string) error {
	store, err := platform.NewConfigStore()
	if err != nil {
		return err
	}

	sim, err := platform.Add(backend.simctl, simulatorAddDeviceType, simulatorAddRuntime, simulatorAddSetDefault, store)
	if err != nil {
		return err
	}

	if simulatorAddJSON {
		return printJSON(cmd.OutOrStdout(), sim)
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Created simulator: %s (%s)\n", sim.Name, sim.UDID)
	if sim.IsDefault {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Set as default simulator.")
	}
	return nil
}

// --- remove ---

var simulatorRemoveCmd = &cobra.Command{
	Use:   "remove <udid>",
	Short: "Remove a managed simulator",
	Args:  cobra.ExactArgs(1),
	RunE:  runSimulatorRemove,
}

func runSimulatorRemove(cmd *cobra.Command, args []string) error {
	store, err := platform.NewConfigStore()
	if err != nil {
		return err
	}

	udid := args[0]
	if err := platform.Remove(backend.simctl, udid, store); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Removed simulator: %s\n", udid)
	return nil
}

// --- default ---

var (
	simulatorDefaultClear bool
	simulatorDefaultJSON  bool
)

var simulatorDefaultCmd = &cobra.Command{
	Use:   "default [udid]",
	Short: "Get or set the default simulator",
	Long: `Without arguments, shows the current default simulator.
With a UDID argument, sets it as the default.
Use --clear, without a UDID, to remove the default setting.`,
	Args: func(cmd *cobra.Command, args []string) error {
		if simulatorDefaultClear && len(args) > 0 {
			return fmt.Errorf("--clear cannot be used with a UDID: it removes the default setting, whichever simulator that is")
		}
		return cobra.MaximumNArgs(1)(cmd, args)
	},
	RunE: runSimulatorDefault,
}

func runSimulatorDefault(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	store, err := platform.NewConfigStore()
	if err != nil {
		return err
	}

	if simulatorDefaultClear {
		if err := store.ClearDefault(); err != nil {
			return err
		}
		if simulatorDefaultJSON {
			return printJSON(out, nil)
		}
		_, _ = fmt.Fprintln(out, "Default simulator cleared.")
		return nil
	}

	if len(args) == 1 {
		sim, err := findManaged(store, args[0])
		if err != nil {
			return err
		}
		if sim == nil {
			return fmt.Errorf("simulator %s not found. Run 'axe preview simulator list' to see managed simulators", args[0])
		}
		if err := store.SetDefault(sim.UDID); err != nil {
			return err
		}
		if simulatorDefaultJSON {
			sim.IsDefault = true
			return printJSON(out, sim)
		}
		_, _ = fmt.Fprintf(out, "Default simulator set to: %s (%s)\n", sim.Name, sim.UDID)
		return nil
	}

	udid, err := store.GetDefault()
	if err != nil {
		return err
	}
	if udid == "" {
		if simulatorDefaultJSON {
			return printJSON(out, nil)
		}
		_, _ = fmt.Fprintln(out, "No default simulator set.")
		return nil
	}
	sim, err := findManaged(store, udid)
	if err != nil {
		return err
	}
	switch {
	case simulatorDefaultJSON && sim == nil:
		return printJSON(out, map[string]string{"udid": udid, "name": "(not found)"})
	case simulatorDefaultJSON:
		return printJSON(out, sim)
	case sim == nil:
		_, _ = fmt.Fprintf(out, "%s (not found in device set)\n", udid)
	default:
		_, _ = fmt.Fprintf(out, "%s (%s)\n", sim.Name, sim.UDID)
	}
	return nil
}

// findManaged returns the simulator of axe's device set, or nil if there is none with the UDID.
func findManaged(store *platform.ConfigStore, udid string) (*platform.ManagedSimulator, error) {
	managed, err := platform.ListManaged(backend.simctl, store)
	if err != nil {
		return nil, err
	}
	for _, s := range managed {
		if s.UDID == udid {
			return &s, nil
		}
	}
	return nil, nil
}

func init() {
	simulatorListCmd.Flags().BoolVar(&simulatorListAvailable, "available", false, "list available device types instead of managed simulators")
	simulatorListCmd.Flags().BoolVar(&simulatorListJSON, "json", false, "output as JSON")

	simulatorAddCmd.Flags().StringVar(&simulatorAddDeviceType, "device-type", "", "device type identifier (required)")
	simulatorAddCmd.Flags().StringVar(&simulatorAddRuntime, "runtime", "", "runtime identifier (required)")
	simulatorAddCmd.Flags().BoolVar(&simulatorAddSetDefault, "set-default", false, "set as default after creation")
	simulatorAddCmd.Flags().BoolVar(&simulatorAddJSON, "json", false, "output as JSON")
	_ = simulatorAddCmd.MarkFlagRequired("device-type")
	_ = simulatorAddCmd.MarkFlagRequired("runtime")

	simulatorDefaultCmd.Flags().BoolVar(&simulatorDefaultClear, "clear", false, "clear the default simulator")
	simulatorDefaultCmd.Flags().BoolVar(&simulatorDefaultJSON, "json", false, "output as JSON, which is null without a default simulator")

	simulatorCmd.AddCommand(simulatorListCmd, simulatorAddCmd, simulatorRemoveCmd, simulatorDefaultCmd)
	previewCmd.AddCommand(simulatorCmd)
}
