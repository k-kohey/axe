package simruntime

import (
	"bytes"
	"errors"
	"fmt"
	"hash/maphash"
	"image"
	"image/jpeg"
	"math"
)

// frameEncoder turns the raw frames of one video into JPEGs.
type frameEncoder struct {
	stride        int // pixels per row in the raw frames, which can be more than the screen has
	width, height int

	buf      bytes.Buffer
	seed     maphash.Seed
	lastHash uint64
	last     []byte // the JPEG of the last frame
}

// encode returns the JPEG of a raw BGRA frame, which it changes. idb_companion sends 30 frames per
// second also of a screen that does not change, so the same frame gets the same JPEG again: to compress
// it each time would take half a CPU core.
func (e *frameEncoder) encode(data []byte, screenW, screenH int) ([]byte, error) {
	if e.width == 0 {
		stride, height := detectFrameDimensions(len(data), screenW, screenH)
		if stride == 0 {
			return nil, errors.New("unknown frame dimensions")
		}
		e.stride, e.width, e.height = stride, visibleWidth(stride, height, screenW, screenH), height
		e.seed = maphash.MakeSeed()
	}
	if err := validateFrameSize(data, e.stride, e.height); err != nil {
		return nil, err
	}
	hash := maphash.Bytes(e.seed, data)
	if e.last != nil && hash == e.lastHash {
		return e.last, nil
	}
	encoded, err := e.compress(data)
	if err != nil {
		return nil, err
	}
	e.last, e.lastHash = encoded, hash
	return encoded, nil
}

func (e *frameEncoder) compress(data []byte) ([]byte, error) {
	for i := 0; i+2 < len(data); i += 4 {
		data[i], data[i+2] = data[i+2], data[i]
	}
	img := &image.NRGBA{
		Pix:    data,
		Stride: e.stride * 4,
		Rect:   image.Rect(0, 0, e.width, e.height),
	}
	e.buf.Reset()
	if err := jpeg.Encode(&e.buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, fmt.Errorf("encoding JPEG: %w", err)
	}
	return bytes.Clone(e.buf.Bytes()), nil
}

// visibleWidth returns how many pixels of a row show the screen. The rows of idb_companion are aligned
// in memory, so they can end with a few black pixels, which would also shift the touches that a client
// gives as a fraction of the width.
func visibleWidth(stride, height, screenW, screenH int) int {
	width := float64(height) * float64(screenW) / float64(screenH)
	return min(stride, int(math.Ceil(width-0.01)))
}

// maxPadding is how many pixels of a row may not belong to the screen. The rows of idb_companion have
// been multiples of 64 bytes, which are 16 pixels.
const maxPadding = 32

// detectFrameDimensions returns how long a row is in memory, in pixels, and how many rows there are. Of
// the sizes that are possible, it takes the one with the least padding.
func detectFrameDimensions(dataSize, screenW, screenH int) (stride, height int) {
	if dataSize%4 != 0 || screenW == 0 || screenH == 0 {
		return 0, 0
	}
	totalPixels := dataSize / 4
	aspect := float64(screenW) / float64(screenH)
	approxW := int(math.Sqrt(float64(totalPixels) * aspect)) // without any padding
	// Both sides of the screen are rounded to whole pixels, so the rows can seem too short.
	rounding := (1 + aspect) / 2
	least := float64(maxPadding)
	for w := max(approxW-1, 1); w < approxW+maxPadding; w++ {
		if totalPixels%w != 0 {
			continue
		}
		h := totalPixels / w
		if padding := float64(w) - float64(h)*aspect; padding >= -rounding && padding < least {
			stride, height, least = w, h, padding
		}
	}
	return stride, height
}

func validateFrameSize(data []byte, width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid frame dimensions %dx%d", width, height)
	}
	if len(data) != width*height*4 {
		return fmt.Errorf("frame size mismatch: got %d, want %d", len(data), width*height*4)
	}
	return nil
}
