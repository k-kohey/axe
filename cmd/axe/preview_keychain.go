package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
)

var (
	keychainService  string
	keychainGroup    string
	keychainType     string
	keychainRelaunch bool
)

var previewKeychainCmd = &cobra.Command{
	Use:   "keychain",
	Short: "Read and write the keychain items of a running preview",
	Long: `Read and write the keychain items of the app in a running preview, which watch, serve
	or the VS Code extension shows. Only generic passwords are supported.

	iOS does not tell an app that a keychain item has changed. set and delete therefore
	restart the app, which takes a few seconds:

	  axe preview watch AccountView.swift                             # in one terminal
	  axe preview keychain set token abc123 --service com.example.App # in another one

	Service and account have to be the ones that the app uses. An app that uses its bundle
	identifier as the service has another one in a preview, because axe puts "axe." in front
	of it. 'axe preview keychain list' shows the items that the app has stored.

	The items stay on the simulator until they are deleted, so later previews of the app
	have them too. With several previews running, --device chooses one. The app has to be
	built with code signing, as Xcode does it for simulators by default.`,
}

var previewKeychainListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the items that the app has access to, without their contents",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var items []storehook.Password
		err := readApp(cmd, func(ctx context.Context, app storehook.App) (err error) {
			items, err = app.Passwords(ctx)
			return err
		})
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "ACCOUNT\tSERVICE\tACCESS GROUP")
		for _, item := range items {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", visible(item.Account), visible(item.Service), item.AccessGroup)
		}
		return w.Flush()
	},
}

var previewKeychainGetCmd = &cobra.Command{
	Use:   "get <account>",
	Short: "Print the content of an item",
	Long:  "Print the content of an item, as Base64 if it is not text.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		item := keychainItem(args[0])
		var content []byte
		err := readApp(cmd, func(ctx context.Context, app storehook.App) (err error) {
			content, err = app.Password(ctx, item)
			return describeKeychainError(err, item)
		})
		if err != nil {
			return err
		}
		var value any = content
		if utf8.Valid(content) {
			value = string(content)
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), storehook.FormatValue(value))
		return nil
	},
}

var previewKeychainSetCmd = &cobra.Command{
	Use:   "set <account> [value]",
	Short: "Create an item or replace its content",
	Long: `Create an item or replace its content. Without a value, the command reads it from
	standard input and drops one line break at the end. That keeps a real secret out of the
	shell history and out of the list of processes:

	  axe preview keychain set token --service com.example.App < token.txt`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		item := keychainItem(args[0])
		text, err := valueOrInput(args[1:], cmd.InOrStdin())
		if err != nil {
			return err
		}
		content, err := parseKeychainContent(text, keychainType)
		if err != nil {
			return err
		}
		// The content may be a secret, so it is not repeated.
		return changeApp(cmd, keychainRelaunch, fmt.Sprintf("Set %s.", describeItem(item)), func(ctx context.Context, app storehook.App) error {
			return app.SetPassword(ctx, item, content)
		})
	},
}

var previewKeychainDeleteCmd = &cobra.Command{
	Use:   "delete <account>",
	Short: "Delete an item",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		item := keychainItem(args[0])
		return changeApp(cmd, keychainRelaunch, fmt.Sprintf("Deleted %s.", describeItem(item)), func(ctx context.Context, app storehook.App) error {
			return describeKeychainError(app.DeletePassword(ctx, item), item)
		})
	},
}

func keychainItem(account string) storehook.Password {
	return storehook.Password{Service: keychainService, Account: account, AccessGroup: keychainGroup}
}

// valueOrInput returns the value in args or, if there is none, what input contains.
func valueOrInput(args []string, input io.Reader) (string, error) {
	if len(args) > 0 {
		return args[0], nil
	}
	if file, ok := input.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("the value is missing. Add it as an argument or pipe it to the command")
		}
	}
	text, err := io.ReadAll(input)
	if err != nil {
		return "", fmt.Errorf("reading the value from standard input: %w", err)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(text), "\n"), "\r"), nil
}

func parseKeychainContent(text, typeName string) ([]byte, error) {
	switch typeName {
	case "string":
		return []byte(text), nil
	case "data":
		value, err := storehook.ParseValue(text, typeName)
		if err != nil {
			return nil, errors.New("the value is not Base64") // without the value, which may be a secret
		}
		return value.([]byte), nil
	}
	return nil, fmt.Errorf("unknown type %q: use string or data", typeName)
}

func describeItem(item storehook.Password) string {
	return fmt.Sprintf("account %s of service %s", visible(item.Account), visible(item.Service))
}

func describeKeychainError(err error, item storehook.Password) error {
	if errors.Is(err, storehook.ErrNotFound) {
		return fmt.Errorf("the keychain has no item for %s; 'axe preview keychain list' shows all items", describeItem(item))
	}
	return err
}

// visible returns text, or quotation marks if there is none.
func visible(text string) string {
	if text == "" {
		return `""`
	}
	return text
}

func init() {
	previewKeychainSetCmd.SetFlagErrorFunc(explainDash)
	previewKeychainSetCmd.Flags().StringVar(&keychainType, "type", "string", "type of the value: string, or data as Base64")
	for _, c := range []*cobra.Command{previewKeychainGetCmd, previewKeychainSetCmd, previewKeychainDeleteCmd} {
		c.Flags().StringVar(&keychainService, "service", "", "service of the item (default: none)")
		c.Flags().StringVar(&keychainGroup, "access-group", "", "access group of the item (default: the only one with the item, or the app's default group for a new item)")
	}
	for _, c := range []*cobra.Command{previewKeychainSetCmd, previewKeychainDeleteCmd} {
		c.Flags().BoolVar(&keychainRelaunch, "relaunch", true, "restart the app afterwards, so that the preview shows the change")
	}
	previewKeychainCmd.AddCommand(previewKeychainListCmd, previewKeychainGetCmd, previewKeychainSetCmd, previewKeychainDeleteCmd)
	previewCmd.AddCommand(previewKeychainCmd)
}
