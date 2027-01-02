package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/remote"
	"github.com/k-kohey/axe/internal/storehook"
	"github.com/spf13/cobra"
)

// What `axe preview defaults` and `axe preview keychain` have in common.

const (
	// storageTimeout is how long an app may take to answer.
	storageTimeout = 15 * time.Second
	// storageRestartGap is longer than a restart usually leaves the preview without an app.
	storageRestartGap = 5 * time.Second
	// storageRetryInterval is how soon a new app is noticed. It is much shorter than the time
	// from there until the app shows the preview.
	storageRetryInterval = 20 * time.Millisecond
	// storageRelaunchTimeout is longer than a slow launch takes. Only a build takes longer.
	storageRelaunchTimeout = 90 * time.Second
)

// addRunningPreviewFlag adds --device to a group of commands that act on a running preview.
func addRunningPreviewFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(&previewDevice, "device", "", "UDID of the simulator that shows the preview, if several previews are running")
}

// runningPreview returns the preview that a command acts on: the only one that is
// running, or the one on the simulator of --device.
func runningPreview(ctx context.Context, dir, device string) (remote.Preview, error) {
	running, err := remote.List(ctx, dir)
	if err != nil {
		return remote.Preview{}, err
	}
	if len(running) == 0 {
		return remote.Preview{}, errors.New("no preview is running. Start one with 'axe preview watch <source-file.swift>' and keep it running")
	}
	matching := slices.Clone(running)
	if device != "" {
		matching = slices.DeleteFunc(matching, func(p remote.Preview) bool { return p.Device != device })
	}
	if len(matching) == 1 {
		return matching[0], nil
	}

	var list strings.Builder
	for _, p := range running {
		fmt.Fprintf(&list, "\n  %s  %s", p.Device, p.File)
	}
	if len(matching) == 0 {
		return remote.Preview{}, fmt.Errorf("no preview is running on the simulator %s. These are:%s", device, list.String())
	}
	return remote.Preview{}, fmt.Errorf("several previews are running. Choose one with --device:%s", list.String())
}

// inApp calls do with the app of the preview. It waits for an app that is just being
// restarted, and starts one that has crashed. A new app answers before it shows the
// preview, so that also a value that makes the preview crash can be changed again.
func inApp(ctx context.Context, app storehook.App, relaunch func(context.Context) error, do func(context.Context, storehook.App) error) error {
	attempt := func() error {
		ctx, cancel := context.WithTimeout(ctx, storageTimeout)
		defer cancel()
		return do(ctx, app)
	}

	err := attempt()
	for start := time.Now(); errors.Is(err, storehook.ErrNotRunning) && time.Since(start) < storageRestartGap; {
		time.Sleep(storageRetryInterval)
		err = attempt()
	}
	if !errors.Is(err, storehook.ErrNotRunning) {
		return err
	}

	fmt.Fprintln(os.Stderr, "The app is not running, starting it again...")
	relaunched := make(chan error, 1)
	go func() { relaunched <- relaunch(ctx) }()
	for {
		select {
		case relaunchErr := <-relaunched:
			if err = attempt(); errors.Is(err, storehook.ErrNotRunning) && relaunchErr != nil {
				return fmt.Errorf("%w, and starting it again failed: %w", err, relaunchErr)
			}
			return err
		case <-time.After(storageRetryInterval):
			if err = attempt(); !errors.Is(err, storehook.ErrNotRunning) {
				return err
			}
		}
	}
}

// inPreview is inApp for the app of a running preview.
func inPreview(ctx context.Context, p remote.Preview, do func(context.Context, storehook.App) error) error {
	relaunch := func(ctx context.Context) error { return relaunchApp(ctx, p) }
	return inApp(ctx, storehook.App{Socket: p.Storage}, relaunch, do)
}

func relaunchApp(ctx context.Context, p remote.Preview) error {
	ctx, cancel := context.WithTimeout(ctx, storageRelaunchTimeout)
	defer cancel()
	err := p.Relaunch(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the app has not been restarted within %v. A preview that is being built restarts it afterwards", storageRelaunchTimeout)
	}
	return err
}

// changeApp changes something in the app of the running preview, says what it has done, and
// restarts the app afterwards if relaunch is set.
func changeApp(cmd *cobra.Command, relaunch bool, done string, change func(context.Context, storehook.App) error) error {
	p, err := runningPreview(cmd.Context(), preview.RunningDir(), previewDevice)
	if err != nil {
		return err
	}
	if err := inPreview(cmd.Context(), p, change); err != nil {
		return err
	}
	// The running preview does not have to be one of the project in the current directory.
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s in the app that previews %s.\n", done, filepath.Base(p.File))
	if !relaunch {
		return nil
	}

	fmt.Fprintln(os.Stderr, "Restarting the app...")
	if err := relaunchApp(cmd.Context(), p); err != nil {
		return fmt.Errorf("the change is stored, but the preview does not show it: %w", err)
	}
	return nil
}

// readApp reads something from the app of the running preview.
func readApp(cmd *cobra.Command, read func(context.Context, storehook.App) error) error {
	p, err := runningPreview(cmd.Context(), preview.RunningDir(), previewDevice)
	if err != nil {
		return err
	}
	return inPreview(cmd.Context(), p, read)
}

// explainDash adds the reason to the error for a value that starts with -.
func explainDash(_ *cobra.Command, err error) error {
	return fmt.Errorf("%w. A key or value that starts with - has to follow --, as in 'set -- offset -1'", err)
}

// valueArgument returns the value in args or, if there is none, what input contains.
func valueArgument(args []string, input io.Reader) (string, error) {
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
	return storehook.TrimLineBreak(string(text)), nil
}

// inline formats a value for the middle of a line, with quotes around a string.
func inline(value any) string {
	if text, ok := value.(string); ok {
		return strconv.Quote(text)
	}
	return storehook.FormatValue(value)
}
