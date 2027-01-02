package simruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatchVideo(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		id := mac.create(m)
		frames, err := m.WatchVideo(t.Context(), id, 0)
		if err != nil {
			t.Fatal(err)
		}
		device := mac.device()
		for _, picture := range []string{"one", "two", "three"} {
			if picture == "three" {
				device.set(func() { device.frameErr = errors.New("cannot turn the screen into a JPEG") })
				for string((<-frames).JPEG) != "two" { // goes on with the old picture
				}
			}
			device.show(picture)
			shown := time.Now()
			frame := <-frames
			for string(frame.JPEG) != picture { // the old one may have been on its way
				frame = <-frames
			}
			if frame.SessionID != id || frame.Width != 195 || frame.Height != 422 || !frame.Time.Equal(time.Now()) {
				t.Errorf("frame = %s %dx%d %v", frame.SessionID, frame.Width, frame.Height, frame.Time)
			}
			if late := time.Since(shown); late > time.Second/30 {
				t.Errorf("%s arrives after %v", picture, late)
			}
		}
	})
}

// countFrames reads for ten seconds.
func countFrames(frames <-chan VideoFrame) (count int) {
	for end := time.After(10 * time.Second); ; count++ {
		select {
		case <-frames:
		case <-end:
			return count
		}
	}
}

func TestWatchVideo_Rate(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		fps      int
		animated bool
		min, max int // per second
	}{
		"still screen":               {0, false, 4, 5}, // a page that has missed a frame needs another one
		"animation, default":         {0, true, 29, 31},
		"animation, too many":        {math.MaxInt32, true, 29, 31},
		"animation, for a slow page": {10, true, 9, 11},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withFakeMac(t, func(t *testing.T, mac *fakeMac) {
				m := mac.manager(false)
				defer m.Shutdown(t.Context())
				frames, err := m.WatchVideo(t.Context(), mac.create(m), tt.fps)
				if err != nil {
					t.Fatal(err)
				}
				device := mac.device()
				device.show("first")
				var animation sync.WaitGroup
				defer animation.Wait()
				if tt.animated {
					animation.Go(func() {
						for range 60 * 11 {
							time.Sleep(time.Second / 60)
							device.show("next")
						}
					})
				}
				if got := countFrames(frames) / 10; got < tt.min || got > tt.max {
					t.Errorf("%d frames per second, want %d to %d", got, tt.min, tt.max)
				}
			})
		})
	}
}

func TestWatchVideo_GoesOnAfterAHang(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		frames, err := m.WatchVideo(t.Context(), mac.create(m), 30)
		if err != nil {
			t.Fatal(err)
		}
		device := mac.device()
		device.show("before")
		<-frames
		device.set(func() { device.hangs = true })
		time.AfterFunc(time.Minute, func() {
			device.set(func() { device.hangs = false })
			device.show("after")
		})
		for string((<-frames).JPEG) != "after" {
		}
		if got := strings.Count(log.String(), "gives no new pictures"); got != 1 {
			t.Errorf("%d warnings, want 1:\n%s", got, &log)
		}
	})
}

// Old frames would make a preview lag behind more and more.
func TestWatchVideo_SkipsFramesForASlowReader(t *testing.T) {
	t.Parallel()
	withFakeMac(t, func(t *testing.T, mac *fakeMac) {
		m := mac.manager(false)
		defer m.Shutdown(t.Context())
		frames, err := m.WatchVideo(t.Context(), mac.create(m), 60)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 10 {
			mac.device().show(fmt.Sprint(i))
			time.Sleep(time.Second)
		}
		<-frames // was ready before the others
		if got := string((<-frames).JPEG); got != "9" {
			t.Errorf("frame = %s, want the latest one", got)
		}
	})
}

func TestWatchVideo_Ends(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(ctx context.Context, cancel func(), mac *fakeMac, m *RuntimeManager, id string){
		"when the reader leaves": func(_ context.Context, cancel func(), _ *fakeMac, _ *RuntimeManager, _ string) { cancel() },
		"with the session": func(ctx context.Context, _ func(), _ *fakeMac, m *RuntimeManager, id string) {
			_ = m.StopSession(ctx, id)
		},
		"with the simulator": func(_ context.Context, _ func(), mac *fakeMac, _ *RuntimeManager, _ string) {
			mac.device().end(nil)
		},
	} {
		for _, frameIsWaiting := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, frame is waiting %v", name, frameIsWaiting), func(t *testing.T) {
				t.Parallel()
				withFakeMac(t, func(t *testing.T, mac *fakeMac) {
					m := mac.manager(false)
					defer m.Shutdown(t.Context())
					id := mac.create(m)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					frames, err := m.WatchVideo(ctx, id, 30)
					if err != nil {
						t.Fatal(err)
					}
					if frameIsWaiting {
						mac.device().show("one")
						synctest.Wait()
					}
					end(t.Context(), cancel, mac, m, id)
					for range frames { // a stream that does not end is a deadlock here
					}
				})
			})
		}
	}
}
