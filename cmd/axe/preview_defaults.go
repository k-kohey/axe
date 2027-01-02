package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
)

var (
	defaultsSuite    string
	defaultsType     string
	defaultsRelaunch bool
)

var previewDefaultsCmd = &cobra.Command{
	Use:   "defaults",
	Short: "Read and write the UserDefaults of a running preview",
	Long: `Read and write the UserDefaults of the app in a running preview, which watch, web,
	serve or the VS Code extension shows.

	The value is written inside the app, so @AppStorage and other observers of
	UserDefaults update the preview at once:

	  axe preview watch SettingsView.swift       # in one terminal
	  axe preview defaults set isDarkMode true   # in another one

	A view that reads the value only once needs --relaunch, which restarts the app.

	The values stay on the simulator until they are deleted, so later previews of the app
	have them too. With several previews running, --device chooses one.`,
}

var previewDefaultsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the stored keys with their types and values",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var defaults map[string]any
		err := readApp(cmd, func(ctx context.Context, app storehook.App) (err error) {
			defaults, err = app.Defaults(ctx, defaultsSuite)
			return err
		})
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "KEY\tTYPE\tVALUE")
		for _, key := range slices.Sorted(maps.Keys(defaults)) {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", key, storehook.TypeName(defaults[key]), inline(defaults[key]))
		}
		return w.Flush()
	},
}

var previewDefaultsGetCmd = &cobra.Command{
	Use:   "get <key>",
	Short: "Print the value that the app gets for a key",
	Long: `Print the value that the app gets for a key. That can also be a default that the app
	only registers. Dates are printed in the form of RFC 3339, data as Base64, and arrays
	and dictionaries as JSON.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var value any
		err := readApp(cmd, func(ctx context.Context, app storehook.App) (err error) {
			value, err = app.Default(ctx, defaultsSuite, args[0])
			return describeDefaultsError(err, args[0])
		})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), storehook.FormatValue(value))
		return nil
	},
}

var previewDefaultsSetCmd = &cobra.Command{
	Use:   "set <key> [value]",
	Short: "Store a value",
	Long: `Store a value. Without --type, true, false, numbers, and arrays and objects in JSON
	syntax get their type from there. Everything else is a string:

	  axe preview defaults set isDarkMode true
	  axe preview defaults set userName Hoge
	  axe preview defaults set tags '["a", "b"]'

	The type matters, because @AppStorage ignores a value of another type. Use --type for
	a string that looks like a number, and for dates and data:

	  axe preview defaults set zipCode 1000001 --type string
	  axe preview defaults set lastLogin 2027-01-02T15:04:05Z --type date
	  axe preview defaults set user "$(base64 < user.json)" --type data

	Without a value, the command reads it from standard input and drops one line break at the
	end. That keeps a real secret out of the shell history and out of the list of processes:

	  axe preview defaults set session --type string < token.txt

	A value that starts with - has to follow --, as in 'set -- offset -1'.`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		text, err := valueArgument(args[1:], cmd.InOrStdin())
		if err != nil {
			return err
		}
		value, err := storehook.ParseValue(text, defaultsType)
		if err != nil {
			return err
		}
		// The value may be a secret, so it is not repeated.
		done := fmt.Sprintf("Set %s (%s)", key, storehook.TypeName(value))
		return changeApp(cmd, defaultsRelaunch, done, func(ctx context.Context, app storehook.App) error {
			return app.SetDefault(ctx, defaultsSuite, key, value)
		})
	},
}

var previewDefaultsDeleteCmd = &cobra.Command{
	Use:   "delete <key>",
	Short: "Delete a stored value, so that the app gets its default again",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		return changeApp(cmd, defaultsRelaunch, fmt.Sprintf("Deleted %s", key), func(ctx context.Context, app storehook.App) error {
			return describeDefaultsError(app.DeleteDefault(ctx, defaultsSuite, key), key)
		})
	},
}

func describeDefaultsError(err error, key string) error {
	if errors.Is(err, storehook.ErrNotFound) {
		return fmt.Errorf("%s has no stored value; 'axe preview defaults list' shows all keys", key)
	}
	return err
}

func init() {
	previewDefaultsCmd.PersistentFlags().StringVar(&defaultsSuite, "suite", "", "suite name, such as an app group (default: the app's own defaults)")
	previewDefaultsSetCmd.Flags().StringVar(&defaultsType, "type", "", "type of the value: "+strings.Join(storehook.TypeNames, ", ")+" (default: depends on the value)")
	previewDefaultsSetCmd.SetFlagErrorFunc(explainDash)
	for _, c := range []*cobra.Command{previewDefaultsSetCmd, previewDefaultsDeleteCmd} {
		c.Flags().BoolVar(&defaultsRelaunch, "relaunch", false, "restart the app afterwards, for views that read the value only once")
	}
	addRunningPreviewFlag(previewDefaultsCmd)
	previewDefaultsCmd.AddCommand(previewDefaultsListCmd, previewDefaultsGetCmd, previewDefaultsSetCmd, previewDefaultsDeleteCmd)
	previewCmd.AddCommand(previewDefaultsCmd)
}
