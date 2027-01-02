package simdevice

import (
	"bytes"
	"cmp"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/faketool"
)

// compile makes a program out of the files without any warning, and returns its path.
func compile(t *testing.T, files ...string) string {
	t.Helper()
	tool := filepath.Join(t.TempDir(), "tool")
	args := slices.Concat(compilerArgs, []string{"-Werror", "-o", tool}, files)
	if out, err := exec.CommandContext(t.Context(), "xcrun", args...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return tool
}

func helperFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("helper/*.m")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	return files
}

func TestHelperCompilesWithoutWarnings(t *testing.T) {
	t.Parallel()
	compile(t, helperFiles(t)...)
}

// TestHelper runs the real helper with the simulator of testdata/simulator.m.
func TestHelper(t *testing.T) {
	t.Parallel()
	files := slices.DeleteFunc(helperFiles(t), func(file string) bool { return file == "helper/device.m" })
	helper := compile(t, append(files, "testdata/simulator.m")...)
	// connect returns the connection, and a function that ends it and returns the input that arrived.
	connect := func(t *testing.T, special string) (*Device, func() []string) {
		t.Helper()
		log := filepath.Join(t.TempDir(), "inputs")
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		d, err := start(ctx, exec.Command(helper, "", log, special))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Stop() })
		return d, func() []string {
			t.Helper()
			if err := d.Stop(); err != nil {
				t.Errorf("Stop() = %v", err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			return strings.Split(strings.TrimSpace(string(data)), "\n")
		}
	}

	touch := func(phase Phase, x float64) func(*Device) error {
		return func(d *Device) error { return d.Touch(t.Context(), phase, x, 0.5) }
	}
	text := func(text string) func(*Device) error {
		return func(d *Device) error { return d.Type(t.Context(), text) }
	}
	for name, tt := range map[string]struct {
		special string
		steps   []func(*Device) error
		failed  int    // the step that returns an error, counted from 1
		failure string // what it says, if not "no Hoge"
		want    []string
	}{
		"drag": {steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchMove, 0.2), touch(TouchMove, 0.3), touch(TouchUp, 0.4)},
			want: []string{"down 0.1,0.5", "down 0.2,0.5", "down 0.3,0.5", "up 0.4,0.5"}},
		"cancelled": {steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchMove, 0.2), touch(TouchCancel, 0.3), touch(TouchDown, 0.4), touch(TouchUp, 0.4)},
			want: []string{"down 0.1,0.5", "down 0.2,0.5", "up 0.3,0.5 cancelled", "down 0.4,0.5", "up 0.4,0.5"}},
		"cannot be cancelled": {special: "has other messages", steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchCancel, 0.1)},
			failed: 2, failure: "cannot cancel", want: []string{"down 0.1,0.5", "up 0.1,0.5", "up 0.1,0.5"}},
		"without a finger on the screen": {steps: []func(*Device) error{
			touch(TouchMove, 0.1), touch(TouchUp, 0.1), touch(TouchDown, 0.2), touch(TouchUp, 0.2), touch(TouchMove, 0.3), touch(TouchUp, 0.3)},
			want: []string{"down 0.2,0.5", "up 0.2,0.5"}},
		"down again because an up got lost": {steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchMove, 0.2), touch(TouchDown, 0.3), touch(TouchUp, 0.3)},
			want: []string{"down 0.1,0.5", "down 0.2,0.5", "up 0.2,0.5", "down 0.3,0.5", "up 0.3,0.5"}},
		"finger on the screen at the end": {steps: []func(*Device) error{touch(TouchDown, 0.1)},
			want: []string{"down 0.1,0.5", "up 0.1,0.5"}},
		"down fails": {special: "refuses input 1", steps: []func(*Device) error{touch(TouchDown, 0.1)}, failed: 1,
			want: []string{"down 0.1,0.5 refused", "up 0.1,0.5"}},
		"up fails": {special: "refuses input 2", steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchUp, 0.2)}, failed: 2,
			want: []string{"down 0.1,0.5", "up 0.2,0.5 refused", "up 0.2,0.5"}},
		"up fails, and there is another touch": {special: "refuses input 2",
			steps: []func(*Device) error{touch(TouchDown, 0.1), touch(TouchUp, 0.2), touch(TouchDown, 0.3), touch(TouchUp, 0.3)}, failed: 2,
			want: []string{"down 0.1,0.5", "up 0.2,0.5 refused", "up 0.2,0.5", "down 0.3,0.5", "up 0.3,0.5"}},
		"text": {steps: []func(*Device) error{text("aB")},
			want: []string{"key 4 down", "key 4 up", "key 225 down", "key 5 down", "key 5 up", "key 225 up"}},
		"text fails, and there is another one": {special: "refuses input 2", steps: []func(*Device) error{text("Ba"), text("c")}, failed: 1,
			want: []string{"key 225 down", "key 5 down refused", "key 5 up", "key 225 up", "key 6 down", "key 6 up"}},
		"text fails at the end": {special: "refuses input 2", steps: []func(*Device) error{text("B")}, failed: 1,
			want: []string{"key 225 down", "key 5 down refused", "key 5 up", "key 225 up"}},
		"axe ends within a request": {steps: []func(*Device) error{touch(TouchDown, 0.1), func(d *Device) error { _, err := io.WriteString(d.stdin, `{"id":9,"do":"to`); return err }},
			want: []string{"down 0.1,0.5", "up 0.1,0.5"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, inputs := connect(t, tt.special)
			for i, step := range tt.steps {
				if err := step(d); i+1 == tt.failed {
					expectError(t, "refused input", err, cmp.Or(tt.failure, "no Hoge"))
				} else if err != nil {
					t.Errorf("step %d: %v", i+1, err)
				}
			}
			if got := inputs(); !slices.Equal(got, tt.want) {
				t.Errorf("inputs = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("frames", func(t *testing.T) {
		t.Parallel()
		d, _ := connect(t, "")
		if w, h := d.Size(); w != 402 || h != 874 {
			t.Errorf("Size() = %d, %d", w, h)
		}
		// next returns the gray of the next frame, or 0 if the screen stays as it is.
		var number uint64
		next := func() int {
			t.Helper()
			frame, err := d.Frame(t.Context(), number)
			if err != nil {
				t.Fatal(err)
			}
			if frame == nil {
				return 0
			}
			if frame.Number <= number || frame.Width != 602 || frame.Height != 1310 {
				t.Errorf("frame %d after %d has %d x %d", frame.Number, number, frame.Width, frame.Height)
			}
			number = frame.Number
			return gray(t, frame.JPEG, jpeg.Decode)
		}
		for next() != 0 { // the first ones, until the screen has settled
		}
		for want := 200; want >= 100; want -= 50 {
			if err := d.Touch(t.Context(), TouchDown, 0.5, 0.5); err != nil {
				t.Fatal(err)
			}
			if err := d.Touch(t.Context(), TouchUp, 0.5, 0.5); err != nil {
				t.Fatal(err)
			}
			want -= 50 // for the up
			last := 0
			for got := next(); got != 0; got = next() {
				last = got
			}
			if max(last-want, want-last) > 3 {
				t.Errorf("the last frame has the gray %d, want %d", last, want)
			}
			picture, err := d.Screenshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := gray(t, picture, png.Decode); got != want {
				t.Errorf("the screenshot has the gray %d, want %d", got, want)
			}
		}
	})
	t.Run("the screen comes late", func(t *testing.T) {
		t.Parallel()
		d, _ := connect(t, "has its screen late")
		if frame, err := d.Frame(t.Context(), 0); frame == nil || err != nil {
			t.Errorf("Frame() = %v, %v", frame, err)
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		t.Parallel()
		d, _ := connect(t, "shuts down")
		expectError(t, "Err", d.Err(), "the simulator is not running anymore")
	})
	t.Run("no simulator", func(t *testing.T) {
		t.Parallel()
		_, err := start(t.Context(), exec.Command(helper, "", filepath.Join(t.TempDir(), "inputs"), "does not exist"))
		expectError(t, "start", err, "there is no simulator")
	})
}

// gray returns the color in the middle of a picture.
func gray(t *testing.T, data []byte, decode func(io.Reader) (image.Image, error)) int {
	t.Helper()
	img, err := decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	middle := img.Bounds().Max.Div(2)
	return int(color.GrayModel.Convert(img.At(middle.X, middle.Y)).(color.Gray).Y)
}

func TestCompileHelper(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "cache")
	path, err := compileHelper(t.Context(), cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), path).CombinedOutput(); err == nil || !strings.Contains(string(out), "usage") {
		t.Errorf("the helper without arguments: %v, %s", err, out)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Errorf("files = %v, %v, want only the helper", left, err)
	}

	xcrun := faketool.Install(t, "xcrun", "echo 'helper.m:1:1: error: no Hoge' >&2; exit 1")
	if again, err := compileHelper(t.Context(), cacheDir); again != path || err != nil {
		t.Errorf("the second time: %s, %v, want %s", again, err, path)
	}
	if calls := xcrun.Calls(t); len(calls) != 0 {
		t.Errorf("compiled again: %q", calls)
	}
	otherDir := t.TempDir()
	if _, err := compileHelper(t.Context(), otherDir); err == nil || !strings.Contains(err.Error(), "no Hoge") {
		t.Errorf("error = %v, want what the compiler says", err)
	}
	if left, _ := filepath.Glob(otherDir + "/*/*"); len(left) != 0 {
		t.Errorf("a failed build leaves %v", left)
	}
}

func TestPictures(t *testing.T) {
	t.Parallel()
	tool := compile(t, "testdata/picture.m", "helper/picture.m")
	for _, tt := range []struct {
		name                  string
		width, height         int
		scale                 string
		jpegWidth, jpegHeight int // always even
	}{
		{"iPhone 16 Pro", 1206, 2622, "0.5", 602, 1310},
		{"iPad mini", 1488, 2266, "0.5", 744, 1132},
		{"full size", 750, 1334, "1", 750, 1334},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pngFile, jpegFile := filepath.Join(t.TempDir(), "a.png"), filepath.Join(t.TempDir(), "a.jpg")
			out, err := exec.CommandContext(t.Context(), tool, strconv.Itoa(tt.width), strconv.Itoa(tt.height), tt.scale, pngFile, jpegFile).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			expectHalves(t, pngFile, png.Decode, tt.width, tt.height, 0)
			expectHalves(t, jpegFile, jpeg.Decode, tt.jpegWidth, tt.jpegHeight, 6) // JPEG has losses
		})
	}
}

// expectHalves checks that the picture is red on the left and blue on the right, up to its edges.
func expectHalves(t *testing.T, file string, decode func(io.Reader) (image.Image, error), width, height, tolerance int) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	img, err := decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if want := image.Rect(0, 0, width, height); img.Bounds() != want {
		t.Fatalf("%s: size = %v, want %v", file, img.Bounds(), want)
	}
	red, blue := color.RGBA{200, 40, 20, 255}, color.RGBA{20, 40, 200, 255}
	for _, y := range []int{0, height / 2, height - 1} {
		for x, want := range map[int]color.RGBA{0: red, width/2 - 20: red, width/2 + 20: blue, width - 1: blue} {
			got := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			for _, difference := range []int{int(got.R) - int(want.R), int(got.G) - int(want.G), int(got.B) - int(want.B)} {
				if max(difference, -difference) > tolerance {
					t.Errorf("%s: color at %d,%d = %v, want %v", filepath.Base(file), x, y, got, want)
					break
				}
			}
		}
	}
}
