package preview

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fakeScreenWidth  = 60
	fakeScreenHeight = 120
)

var (
	wallpaper  = color.RGBA{R: 0x11, G: 0x38, B: 0xa0, A: 0xff}
	frameColor = color.RGBA{R: 0xff, B: 0xff, A: 0xff}
)

// fakeScreen simulates the screen while the system opens the app.
type fakeScreen struct {
	mu sync.Mutex
	// opening holds where the app is in the next screenshots. After the last one it
	// fills the screen.
	opening []image.Rectangle
	// windowless is how many ShowLaunchFrame commands come before the app has a window.
	windowless int
	// lingering is how many screenshots still show the frame after it was removed.
	lingering int

	framed   bool
	commands []string
}

// handle answers a launch frame command and reports whether command was one.
func (s *fakeScreen) handle(conn net.Conn, command string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, filepath.Base(command))
	switch command {
	case "axe:show-launch-frame":
		if s.windowless > 0 {
			s.windowless--
			_, _ = fmt.Fprintf(conn, "ERR:no window\n")
			return true
		}
		s.framed = true
	case "axe:hide-launch-frame":
		s.framed = false
	default:
		return false
	}
	_, _ = fmt.Fprintf(conn, "OK\n")
	return true
}

func (s *fakeScreen) png() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	app := image.Rect(0, 0, fakeScreenWidth, fakeScreenHeight)
	if len(s.opening) > 0 {
		app, s.opening = s.opening[0], s.opening[1:]
	}
	framed := s.framed
	if !framed && s.lingering > 0 {
		s.lingering--
		framed = true
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, drawScreen(app, framed)); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// drawScreen draws a white app on the wallpaper.
func drawScreen(app image.Rectangle, framed bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, fakeScreenWidth, fakeScreenHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(wallpaper), image.Point{}, draw.Src)
	if framed {
		draw.Draw(img, app, image.NewUniform(frameColor), image.Point{}, draw.Src)
		app = app.Inset(4)
	}
	draw.Draw(img, app, image.White, image.Point{}, draw.Src)
	return img
}

// startSessionWithScreen returns a session whose app opens as screen says, and a source file.
func startSessionWithScreen(t *testing.T, setup func(*fakeScreen)) (*PreviewSession, *fakeScreen, string) {
	t.Helper()
	cfg := setupSessionTest(t)
	copier := cfg.Copier.(*sessionFileCopier)
	products := filepath.Dir(copier.src)
	buildDir := filepath.Dir(filepath.Dir(filepath.Dir(products)))
	cfg.Preparer = sessionPreparer(t, cfg.PC, buildDir, copier.bs)

	sess, err := NewPreviewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	screen := &cfg.RuntimeManager.(*fakeSimRuntimeManager).screen
	setup(screen)
	startFakeSocket(t, sess)

	source := filepath.Join(t.TempDir(), "HogeView.swift")
	if err := os.WriteFile(source, []byte("import SwiftUI\nstruct HogeView: View { var body: some View { Text(\"\") } }\n#Preview { HogeView() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return sess, screen, source
}

func TestCapturePreview_ScreenshotAfterLaunchAnimation(t *testing.T) {
	t.Parallel()

	full := image.Rect(0, 0, fakeScreenWidth, fakeScreenHeight)
	tests := []struct {
		name  string
		setup func(*fakeScreen)
	}{
		{"already open", func(*fakeScreen) {}},
		{"opening", func(s *fakeScreen) {
			s.opening = []image.Rectangle{{}, {}, image.Rect(10, 20, 30, 60), image.Rect(2, 2, 58, 118)}
		}},
		{"stuck for a moment", func(s *fakeScreen) {
			s.opening = slices.Repeat([]image.Rectangle{image.Rect(10, 20, 30, 60)}, 5)
		}},
		{"frame removed late", func(s *fakeScreen) { s.lingering = 3 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sess, _, source := startSessionWithScreen(t, tt.setup)
			if err := sess.CapturePreview(t.Context(), CaptureRequest{SourceFile: source, PreviewSelector: "0"}); err != nil {
				t.Fatal(err)
			}
			data, err := sess.Screenshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			want := drawScreen(full, false)
			for y := range fakeScreenHeight {
				for x := range fakeScreenWidth {
					if color.RGBAModel.Convert(got.At(x, y)) != want.RGBAAt(x, y) {
						t.Fatalf("pixel (%d, %d) = %v, want %v", x, y, got.At(x, y), want.RGBAAt(x, y))
					}
				}
			}
		})
	}
}

// An app that does not fill the screen never reaches its corners.
func TestCapturePreview_AppInWindow(t *testing.T) {
	t.Parallel()

	sess, _, source := startSessionWithScreen(t, func(s *fakeScreen) {
		s.opening = slices.Repeat([]image.Rectangle{image.Rect(10, 10, 50, 110)}, 1000)
	})
	if err := sess.CapturePreview(t.Context(), CaptureRequest{SourceFile: source, PreviewSelector: "0"}); err != nil {
		t.Fatal(err)
	}
}

// A screenshot of something else must not pass as the preview.
func TestCapturePreview_AppNeverAppears(t *testing.T) {
	t.Parallel()

	sess, _, source := startSessionWithScreen(t, func(s *fakeScreen) {
		s.opening = make([]image.Rectangle, 10_000)
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := sess.CapturePreview(ctx, CaptureRequest{SourceFile: source, PreviewSelector: "0"})
	if err == nil || !strings.Contains(err.Error(), "waiting for the app to appear on the screen") {
		t.Fatalf("error = %v, want one about the app not appearing", err)
	}
}

// The loader mounts the preview in the window, so the window must exist first.
func TestCapturePreview_MountsAfterWindowExists(t *testing.T) {
	t.Parallel()

	sess, screen, source := startSessionWithScreen(t, func(s *fakeScreen) { s.windowless = 2 })
	if err := sess.CapturePreview(t.Context(), CaptureRequest{SourceFile: source, PreviewSelector: "0"}); err != nil {
		t.Fatal(err)
	}
	screen.mu.Lock()
	defer screen.mu.Unlock()
	const show = "axe:show-launch-frame"
	if len(screen.commands) < 4 || !slices.Equal(screen.commands[:3], []string{show, show, show}) || !strings.HasSuffix(screen.commands[3], ".dylib") {
		t.Errorf("commands = %v, want three attempts to show the frame before the dylib", screen.commands)
	}
}

func TestNewLaunchFrame(t *testing.T) {
	t.Parallel()

	full := image.Rect(0, 0, fakeScreenWidth, fakeScreenHeight)
	rounded := drawScreen(full, true)
	rounded.Set(0, 0, wallpaper)
	dimmed := drawScreen(full, true)
	draw.Draw(dimmed, full, image.NewUniform(color.RGBA{A: 0x66}), image.Point{}, draw.Over)

	tests := []struct {
		name        string
		img         image.Image
		visible     bool
		fillsScreen bool
	}{
		{"home screen", drawScreen(image.Rectangle{}, false), false, false},
		{"app without frame", drawScreen(full, false), false, false},
		{"app opening", drawScreen(image.Rect(10, 20, 30, 60), true), true, false},
		{"corners still rounded", rounded, true, false},
		{"app open", drawScreen(full, true), true, true},
		{"app open behind an alert", dimmed, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := newLaunchFrame(tt.img)
			if visible := got.pixels > 0; visible != tt.visible || got.fillsScreen != tt.fillsScreen {
				t.Errorf("newLaunchFrame = %+v, want visible %v, fillsScreen %v", got, tt.visible, tt.fillsScreen)
			}
		})
	}
}
