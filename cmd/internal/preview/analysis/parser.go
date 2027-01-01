package analysis

import (
	"fmt"
	"log/slog"
	"strconv"
)

// ExpressionPreview returns the #Preview block whose body is expr: a Swift expression or
// several statements. Compiler errors in it are reported at --expr:<line>.
//
// The directive has no closing one because it cannot be nested: the thunk template closes it.
// It precedes the macro because @Previewable must come first in the macro's body.
//
// @available lets an app with an older deployment target use @Previewable and UIKit views,
// because #Preview accepts them only from iOS 17.
func ExpressionPreview(expr string) PreviewBlock {
	return PreviewBlock{
		StartLine: 1,
		Source:    "#sourceLocation(file: \"--expr\", line: 1)\n@available(iOS 17.0, *) #Preview { " + expr + "\n}",
	}
}

// SelectPreview selects a preview block by name or 0-based index string. A number that is no
// index can be a name, as in #Preview("2024"). If selector is empty, returns the first block.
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

	idx, notNumber := strconv.Atoi(selector)
	if notNumber == nil && idx >= 0 && idx < len(blocks) {
		return blocks[idx], nil
	}

	for _, b := range blocks {
		if b.Title == selector {
			return b, nil
		}
	}
	if notNumber == nil {
		return PreviewBlock{}, fmt.Errorf("preview index %d out of range (0-%d)", idx, len(blocks)-1)
	}
	return PreviewBlock{}, fmt.Errorf("no preview with title %q found", selector)
}
