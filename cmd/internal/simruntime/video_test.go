package simruntime

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// bgraFrame returns a frame as idb sends it, in one color.
func bgraFrame(width, height int, c color.RGBA) []byte {
	return bytes.Repeat([]byte{c.B, c.G, c.R, 255}, width*height)
}

var (
	red  = color.RGBA{R: 200, G: 40, A: 255}
	blue = color.RGBA{B: 200, G: 40, A: 255}
)

// A frame does not say how wide it is. idb sends it at half the resolution of the screen.
func TestDetectFrameDimensions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		device           string
		screenW, screenH int // points
		width, height    int // of a frame
	}{
		{"iPhone SE", 375, 667, 375, 667},
		{"iPhone 16", 393, 852, 590, 1278},
		{"iPhone 16 Pro", 402, 874, 603, 1311},
		{"iPhone 17 Pro Max", 440, 956, 660, 1434},
		{"iPhone in landscape", 844, 390, 1266, 585},
		{"iPhone 16 in landscape", 852, 393, 1278, 590},
		{"iPad mini", 744, 1133, 744, 1133},
		{"iPad Pro 13-inch", 1032, 1376, 1032, 1376},
		{"data that is not a whole frame", 375, 667, 0, 0},
	}
	for _, tt := range tests {
		size := tt.width * tt.height * 4
		if size == 0 {
			size = 375*667*4 + 2
		}
		if w, h := detectFrameDimensions(size, tt.screenW, tt.screenH); w != tt.width || h != tt.height {
			t.Errorf("%s: %dx%d, want %dx%d", tt.device, w, h, tt.width, tt.height)
		}
	}
	if w, h := detectFrameDimensions(1000*1000*4, 375, 667); w != 0 || h != 0 {
		t.Errorf("a frame that does not fit to the screen: %dx%d, want none", w, h)
	}
	if w, h := detectFrameDimensions(375*667*4, 0, 0); w != 0 || h != 0 {
		t.Errorf("unknown screen: %dx%d, want none", w, h)
	}
}

func decode(t *testing.T, frame VideoFrame) color.RGBA {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(frame.JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if want := image.Rect(0, 0, frame.Width, frame.Height); img.Bounds() != want {
		t.Errorf("image = %v, want %v", img.Bounds(), want)
	}
	return color.RGBAModel.Convert(img.At(frame.Width/2, frame.Height/2)).(color.RGBA)
}

// resembles allows for the losses of JPEG.
func resembles(a, b color.RGBA) bool {
	near := func(a, b uint8) bool { return max(a, b)-min(a, b) < 10 }
	return near(a.R, b.R) && near(a.G, b.G) && near(a.B, b.B)
}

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
		client := mac.client()
		if client.fps != 30 {
			t.Errorf("%d frames per second without a wish, want 30", client.fps)
		}

		for _, c := range []color.RGBA{red, blue} { // one buffer serves all frames
			client.frames <- bgraFrame(39, 84, c)
			frame := <-frames
			if frame.SessionID != id || frame.Width != 39 || frame.Height != 84 || !frame.Time.Equal(time.Now()) {
				t.Errorf("frame = %s %dx%d %v", frame.SessionID, frame.Width, frame.Height, frame.Time)
			}
			if got := decode(t, frame); !resembles(got, c) {
				t.Errorf("color = %v, want %v", got, c)
			}
		}

		client.frames <- []byte("broken")
		synctest.Wait() // so that it is not skipped as an old frame
		client.frames <- bgraFrame(39, 84, red)
		if got := decode(t, <-frames); !resembles(got, red) {
			t.Errorf("color after a broken frame = %v, want %v", got, red)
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
		const sent = 7
		for i := range sent {
			mac.client().frames <- bgraFrame(39, 84, color.RGBA{R: uint8(i * 30), A: 255})
			synctest.Wait()
		}
		var got []int
		for len(got) == 0 || got[len(got)-1] != sent-1 {
			got = append(got, (int(decode(t, <-frames).R)+15)/30)
			synctest.Wait()
		}
		if !slices.IsSorted(got) || len(got) == sent {
			t.Errorf("frames %v of %d arrived, want that old ones are skipped", got, sent)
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
			mac.client().companion.end(nil)
		},
	} {
		for _, readerIsSlow := range []bool{false, true} {
			name := fmt.Sprintf("%s, slow reader %v", name, readerIsSlow)
			t.Run(name, func(t *testing.T) {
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
					if readerIsSlow {
						for range 4 {
							mac.client().frames <- bgraFrame(39, 84, red)
							synctest.Wait()
						}
					}
					end(t.Context(), cancel, mac, m, id)
					for range frames { // a stream that does not end is a deadlock here
					}
				})
			})
		}
	}
}

// The rows of a frame can be longer than the screen is wide, which must not show.
func TestWatchVideo_CutsThePaddingOfRows(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		device                string
		screenW, screenH      int
		stride, width, height int
	}{
		{"iPhone Air", 420, 912, 640, 630, 1368},
		{"iPad Pro 13-inch", 1032, 1376, 1040, 1032, 1376},
		{"iPhone SE", 375, 667, 384, 375, 667},
		{"iPad", 810, 1080, 816, 810, 1080},
		{"iPad Pro 11-inch", 834, 1210, 848, 834, 1210},
		{"iPhone 16 Pro", 402, 874, 603, 603, 1311},
	} {
		row := append(bgraFrame(tt.width, 1, red), make([]byte, 4*(tt.stride-tt.width))...)
		var encoder frameEncoder
		encoded, err := encoder.encode(bytes.Repeat(row, tt.height), tt.screenW, tt.screenH)
		if err != nil {
			t.Errorf("%s: %v", tt.device, err)
			continue
		}
		img, err := jpeg.Decode(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if want := image.Rect(0, 0, tt.width, tt.height); img.Bounds() != want {
			t.Errorf("%s: image = %v, want %v", tt.device, img.Bounds(), want)
		}
		for _, y := range []int{0, tt.height - 1} {
			if got := color.RGBAModel.Convert(img.At(tt.width-1, y)).(color.RGBA); !resembles(got, red) {
				t.Errorf("%s: color at the right edge = %v, want %v", tt.device, got, red)
			}
		}
	}
}

func TestFrameEncoder_CompressesAPictureOnce(t *testing.T) {
	t.Parallel()
	var encoder frameEncoder
	encode := func(c color.RGBA) *byte {
		t.Helper()
		encoded, err := encoder.encode(bgraFrame(39, 84, c), 390, 844)
		if err != nil {
			t.Fatal(err)
		}
		return &encoded[0]
	}
	first := encode(red)
	if encode(red) != first {
		t.Error("the same picture was compressed again")
	}
	if encode(blue) == first {
		t.Error("another picture looks the same")
	}
}
