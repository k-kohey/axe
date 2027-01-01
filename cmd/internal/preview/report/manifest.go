package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
)

const manifestFile = "previews.json"

type manifestEntry struct {
	Source string   `json:"source"`
	Line   int      `json:"line"`
	Title  string   `json:"title"`
	Image  string   `json:"image"`
	Before string   `json:"before,omitempty"`
	Causes []string `json:"causes,omitempty"`
}

// baseline is an earlier JSON report. The zero value has no pictures.
type baseline struct {
	dir    string
	images map[previewKey][]string // in the order of declaration
}

type previewKey struct{ source, title string }

type previewID struct {
	file  string
	index int
}

func readBaseline(dir string) (baseline, error) {
	if dir == "" {
		return baseline{}, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err != nil {
		return baseline{}, fmt.Errorf("reading baseline: %w", err)
	}
	var entries []manifestEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return baseline{}, fmt.Errorf("reading baseline: %w", err)
	}
	images := map[previewKey][]string{}
	for _, entry := range entries {
		if filepath.Dir(entry.Image) != reportAssetsDirName || filepath.Ext(entry.Image) != ".png" {
			return baseline{}, fmt.Errorf("invalid baseline image %q", entry.Image)
		}
		key := previewKey{entry.Source, entry.Title}
		images[key] = append(images[key], entry.Image)
	}
	return baseline{dir: dir, images: images}, nil
}

// match finds the picture of each preview. Repeated titles, including unnamed previews, match in
// the order of declaration, whether or not a preview could be captured this time.
func (b baseline) match(blocks []fileBlocks, root string) map[previewID]string {
	seen := map[previewKey]int{}
	matches := map[previewID]string{}
	for _, fb := range blocks {
		for index, pb := range fb.previews {
			key := previewKey{resolveSourceDisplay(fb.file, root), pb.Title}
			if images := b.images[key]; seen[key] < len(images) {
				matches[previewID{fb.file, index}] = images[seen[key]]
				seen[key]++
			}
		}
	}
	return matches
}

// manifest lists the previews that are not in the baseline or look different there.
func (r report) manifest(base baseline, captures []reportCapture, root string) (string, error) {
	if r.causes != nil {
		var err error
		if root, err = gitOutput(context.Background(), "rev-parse", "--show-toplevel"); err != nil {
			return "", err
		}
	}
	before := base.match(r.blocks, root)
	entries := make([]manifestEntry, 0, len(captures))
	for _, c := range captures {
		entry := manifestEntry{
			Source: resolveSourceDisplay(c.file, root),
			Line:   c.startLine,
			Title:  c.title,
			Image:  c.imageRef,
			Before: before[previewID{c.file, c.index}],
			Causes: r.causes[c.file],
		}
		if entry.Before != "" {
			old, err := os.ReadFile(filepath.Join(base.dir, entry.Before))
			if err != nil {
				return "", err
			}
			same, err := samePixels(old, c.png)
			if err != nil {
				return "", err
			}
			if same {
				continue
			}
		}
		entries = append(entries, entry)
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	return string(data) + "\n", err
}

func samePixels(a, b []byte) (bool, error) {
	decode := func(data []byte) (*image.RGBA, error) {
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		out := image.NewRGBA(img.Bounds())
		draw.Draw(out, out.Bounds(), img, image.Point{}, draw.Src)
		return out, nil
	}
	first, err := decode(a)
	if err != nil {
		return false, err
	}
	second, err := decode(b)
	if err != nil {
		return false, err
	}
	return first.Rect == second.Rect && bytes.Equal(first.Pix, second.Pix), nil
}
