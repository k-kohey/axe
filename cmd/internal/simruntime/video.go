package simruntime

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const (
	maxFPS = 30

	// frameTimeout only has to catch a helper that hangs, because one without a new frame says so.
	frameTimeout = 10 * time.Second

	// noticeTime is how long there may be no picture before the user gets to know why.
	noticeTime = 5 * time.Second
)

// watchVideo sends the screen of the device to out until ctx or the connection ends. A reader that is
// too slow misses frames, because old ones would make a preview lag behind more and more.
//
// It sends the last frame again and again while the screen does not change, which needs no further
// JPEG: the browser shows a frame of an MJPEG stream only when the next one begins, and a page that had
// something else to show also gets its picture back this way.
func watchVideo(ctx context.Context, device device, sessionID string, fps int, out chan<- VideoFrame) {
	defer close(out)
	ticker := time.NewTicker(time.Second / time.Duration(fps))
	defer ticker.Stop()
	var number uint64
	var last VideoFrame
	worked, noticed := time.Now(), false
	for {
		// Without a change it returns after a moment, which is how often a still screen is sent.
		frameCtx, cancel := context.WithTimeoutCause(ctx, frameTimeout, fmt.Errorf("no answer within %v", frameTimeout))
		frame, err := device.Frame(frameCtx, number)
		cancel()
		if err == nil {
			worked, noticed = time.Now(), false
		} else if time.Since(worked) > noticeTime && !noticed && ctx.Err() == nil {
			noticed = true
			slog.Warn("The simulator gives no new pictures", "session", sessionID, "err", err)
		}
		if frame != nil {
			number = frame.Number
			last = VideoFrame{SessionID: sessionID, JPEG: frame.JPEG, Width: frame.Width, Height: frame.Height}
		}
		if last.JPEG != nil {
			last.Time = time.Now()
			select {
			case out <- last:
			case <-ctx.Done():
			case <-device.Done():
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-device.Done():
			return
		case <-ticker.C:
		}
	}
}
