package analysis

import (
	"fmt"
	"log/slog"
	"slices"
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

// SelectPreview returns the preview block that PreviewIndex finds.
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

	i, err := PreviewIndex(blocks, selector)
	if err != nil {
		return PreviewBlock{}, err
	}
	return blocks[i], nil
}

// PreviewIndex finds a preview block by name or 0-based index string. A number that is no index can
// be a name, as in #Preview("2024"). An empty selector stands for the first block.
func PreviewIndex(blocks []PreviewBlock, selector string) (int, error) {
	if selector == "" {
		selector = "0"
	}
	idx, notNumber := strconv.Atoi(selector)
	if notNumber == nil && idx >= 0 && idx < len(blocks) {
		return idx, nil
	}
	if i := slices.IndexFunc(blocks, func(b PreviewBlock) bool { return b.Title == selector }); i >= 0 {
		return i, nil
	}
	if notNumber == nil {
		return 0, fmt.Errorf("preview index %d out of range (0-%d)", idx, len(blocks)-1)
	}
	return 0, fmt.Errorf("no preview with title %q found", selector)
}
