package analysis

import (
	"fmt"
	"log/slog"
	"strconv"
)

// SelectPreview selects a preview block by name or 0-based index string.
// If selector is empty, returns the first block.
func SelectPreview(blocks []PreviewBlock, selector string) (PreviewBlock, error) {
	if len(blocks) == 0 {
		return PreviewBlock{}, fmt.Errorf("no #Preview blocks found (PreviewProvider is not supported)")
	}

	// Log available previews when multiple exist
	if len(blocks) > 1 {
		for i, b := range blocks {
			if b.Title != "" {
				slog.Info("Found preview", "index", i, "title", b.Title)
			} else {
				slog.Info("Found preview", "index", i, "title", "(unnamed)")
			}
		}
	}

	if selector == "" {
		return blocks[0], nil
	}

	// Try as index first
	if idx, err := strconv.Atoi(selector); err == nil {
		if idx < 0 || idx >= len(blocks) {
			return PreviewBlock{}, fmt.Errorf("preview index %d out of range (0-%d)", idx, len(blocks)-1)
		}
		return blocks[idx], nil
	}

	// Try as title
	for _, b := range blocks {
		if b.Title == selector {
			return b, nil
		}
	}
	return PreviewBlock{}, fmt.Errorf("no preview with title %q found", selector)
}
