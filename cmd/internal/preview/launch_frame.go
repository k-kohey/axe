package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/png" // screenshots are PNG
	"log/slog"
	"time"

	"github.com/k-kohey/axe/internal/preview/codegen"
)

const (
	// launchFrameTimeout limits each wait for the screen. It normally takes about a second.
	launchFrameTimeout = 30 * time.Second
	// launchFramePollInterval is the pause between two looks at the app.
	launchFramePollInterval = 50 * time.Millisecond
	// windowedAppDelay is how long the launch frame must stay unchanged if it does not
	// reach the corners of the screen. That happens when the app does not fill the
	// screen (e.g. an iPhone app on iPad) or a keyboard covers a part of it.
	windowedAppDelay = time.Second
)

// waitForLaunchAnimation blocks until the app has reached its final place on the screen.
// The app can show the preview and be active while the system still animates it from its
// icon, and under load that animation can stand still for a while. So the only reliable
// source is the screen: the loader draws a frame around the app, and screenshots tell
// where it is.
func (s *PreviewSession) waitForLaunchAnimation(ctx context.Context) error {
	var settled launchFrame
	var unchangedSince time.Time
	err := pollUntil(ctx, func(ctx context.Context) (pending, err error) {
		// Drawn again each time, because a sheet of the preview or a late change of the
		// app's own UI can cover it.
		if err := codegen.ShowLaunchFrame(ctx, s.dirs.Socket); err != nil {
			if gone := s.checkAppAlive(ctx); gone != nil {
				return nil, gone
			}
			return nil, err
		}
		frame, err := s.findLaunchFrame(ctx)
		if err != nil {
			return nil, err
		}
		if frame != settled {
			settled, unchangedSince = frame, time.Now()
		}
		switch {
		case frame.pixels == 0:
			return errors.New("the app is not visible"), nil
		case !frame.fillsScreen && time.Since(unchangedSince) < windowedAppDelay:
			return errors.New("the app is still moving"), nil
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for the app to appear on the screen: %w", err)
	}
	slog.Debug("App is in place", "bounds", settled.bounds, "fillsScreen", settled.fillsScreen)

	if err := codegen.HideLaunchFrame(ctx, s.dirs.Socket); err != nil {
		return fmt.Errorf("removing the launch frame: %w", err)
	}
	err = pollUntil(ctx, func(ctx context.Context) (pending, err error) {
		frame, err := s.findLaunchFrame(ctx)
		if err == nil && frame == settled {
			pending = errors.New("the frame is still visible")
		}
		return pending, err
	})
	if err != nil {
		return fmt.Errorf("waiting for the launch frame to disappear: %w", err)
	}
	return nil
}

// pollUntil calls check until it reports neither an error nor something that is pending.
// An error ends the wait at once. After launchFrameTimeout, pollUntil returns what was pending.
func pollUntil(ctx context.Context, check func(context.Context) (pending, err error)) error {
	ctx, cancel := context.WithTimeout(ctx, launchFrameTimeout)
	defer cancel()
	var last error
	for {
		pending, err := check(ctx)
		if err == nil && pending == nil {
			return nil
		}
		if pending != nil {
			last = pending
		}
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), last)
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(launchFramePollInterval):
		}
	}
}

// launchFrame describes the frame of codegen.ShowLaunchFrame as seen in a screenshot.
// Two values are equal if the frame has not moved.
type launchFrame struct {
	bounds      image.Rectangle // empty if the frame is not visible
	pixels      int             // changes also when only the rounding of the corners does
	fillsScreen bool            // all four corners of the screen show the frame
}

func (s *PreviewSession) findLaunchFrame(ctx context.Context) (launchFrame, error) {
	data, err := s.captureScreen(ctx)
	if err != nil {
		return launchFrame{}, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return launchFrame{}, fmt.Errorf("decoding screenshot: %w", err)
	}
	return newLaunchFrame(img), nil
}

func newLaunchFrame(img image.Image) launchFrame {
	// The frame is at least 4 pixels wide, so every second pixel is enough.
	const step = 2
	var f launchFrame
	screen := img.Bounds()
	for y := screen.Min.Y; y < screen.Max.Y; y += step {
		for x := screen.Min.X; x < screen.Max.X; x += step {
			if isLaunchFrameColor(img, x, y) {
				f.pixels++
				f.bounds = f.bounds.Union(image.Rect(x, y, x+step, y+step))
			}
		}
	}
	right, bottom := screen.Max.X-1, screen.Max.Y-1
	f.fillsScreen = isLaunchFrameColor(img, screen.Min.X, screen.Min.Y) &&
		isLaunchFrameColor(img, right, screen.Min.Y) &&
		isLaunchFrameColor(img, screen.Min.X, bottom) &&
		isLaunchFrameColor(img, right, bottom)
	return f
}

// isLaunchFrameColor reports whether the pixel is magenta, also a darker one: a system
// alert, such as a permission request, dims the app behind it.
func isLaunchFrameColor(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	low, high := min(r, b), max(r, b)
	return low > 0x4000 && g < low/4 && high-low < high/8
}
