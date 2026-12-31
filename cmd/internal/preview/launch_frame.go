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
	// launchTimeout limits each wait for the app to open. It normally takes about a second.
	launchTimeout = 30 * time.Second
	// launchPollInterval is the pause between two looks at the app.
	launchPollInterval = 50 * time.Millisecond
	// windowedAppDelay is how long the launch frame must stay unchanged if it does not
	// reach the corners of the screen. That happens when the app does not fill the
	// screen (e.g. an iPhone app on iPad) or a keyboard covers a part of it.
	windowedAppDelay = time.Second
)

// waitForWindow blocks until the app has a window that the preview can be mounted in.
func (s *PreviewSession) waitForWindow(ctx context.Context) error {
	err := pollUntil(ctx, func(ctx context.Context) (bool, error) {
		err := codegen.ShowLaunchFrame(ctx, s.dirs.Socket)
		return err == nil, err
	})
	if err != nil {
		return fmt.Errorf("waiting for the app to open a window: %w", err)
	}
	return nil
}

// waitForLaunchAnimation blocks until the app has reached its final place on the screen.
// The loader answers while the system still animates the app from its icon, and the app
// becomes active before the animation ends. So the only reliable source is the screen:
// the loader draws a frame around the app, and screenshots tell where it is.
func (s *PreviewSession) waitForLaunchAnimation(ctx context.Context) error {
	var settled launchFrame
	var unchangedSince time.Time
	err := pollUntil(ctx, func(ctx context.Context) (bool, error) {
		// Drawn again each time, because mounting the preview covers the frame, and the
		// loader does that once more when the app becomes active.
		if err := codegen.ShowLaunchFrame(ctx, s.dirs.Socket); err != nil {
			return false, err
		}
		frame, err := s.findLaunchFrame(ctx)
		if err != nil {
			return false, err
		}
		if frame != settled {
			settled, unchangedSince = frame, time.Now()
		}
		if frame.pixels == 0 {
			return false, errors.New("the app is not visible")
		}
		if frame.fillsScreen {
			return true, nil
		}
		return time.Since(unchangedSince) >= windowedAppDelay, errors.New("the app is still moving")
	})
	if err != nil {
		return fmt.Errorf("waiting for the app to appear on the screen: %w", err)
	}
	slog.Debug("App is in place", "bounds", settled.bounds, "fillsScreen", settled.fillsScreen)

	if err := codegen.HideLaunchFrame(ctx, s.dirs.Socket); err != nil {
		return fmt.Errorf("removing the launch frame: %w", err)
	}
	err = pollUntil(ctx, func(ctx context.Context) (bool, error) {
		frame, err := s.findLaunchFrame(ctx)
		return err == nil && frame != settled, err
	})
	if err != nil {
		return fmt.Errorf("waiting for the launch frame to disappear: %w", err)
	}
	return nil
}

// pollUntil calls check until it reports true. After launchTimeout it returns an error
// that includes the last one of check.
func pollUntil(ctx context.Context, check func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()
	for {
		done, err := check(ctx)
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(launchPollInterval):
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
	data, err := s.Screenshot(ctx)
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
