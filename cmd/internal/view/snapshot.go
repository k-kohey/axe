package view

import "bytes"

// pngMagic is the first 8 bytes of any valid PNG file.
var pngMagic = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// validatePNG checks that data starts with PNG magic bytes.
func validatePNG(data []byte) bool {
	return bytes.HasPrefix(data, pngMagic)
}
