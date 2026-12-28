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

type previewKey struct{ source, title string }

// Match repeated titles (including unnamed previews) in declaration order.
func jsonRenderer(causes map[string][]string, baseline string) func([]reportCapture, []captureFailure, string, string) (string, error) {
	return func(captures []reportCapture, _ []captureFailure, cwd, _ string) (string, error) {
		if causes != nil {
			root, err := gitOutput(context.Background(), "rev-parse", "--show-toplevel")
			if err != nil {
				return "", err
			}
			cwd = root
		}
		prior := map[previewKey][]string{}
		if baseline != "" {
			data, err := os.ReadFile(filepath.Join(baseline, manifestFile))
			if err != nil {
				return "", err
			}
			var entries []manifestEntry
			if err = json.Unmarshal(data, &entries); err != nil {
				return "", err
			}
			for _, entry := range entries {
				if filepath.Dir(entry.Image) != reportAssetsDirName || filepath.Ext(entry.Image) != ".png" {
					return "", fmt.Errorf("invalid baseline image %q", entry.Image)
				}
				key := previewKey{entry.Source, entry.Title}
				prior[key] = append(prior[key], entry.Image)
			}
		}
		entries := make([]manifestEntry, 0, len(captures))
		for _, c := range captures {
			entry := manifestEntry{Source: resolveSourceDisplay(c.file, cwd), Line: c.startLine, Title: c.title, Image: c.imageRef, Causes: causes[c.file]}
			key := previewKey{entry.Source, entry.Title}
			if images := prior[key]; len(images) > 0 {
				entry.Before = images[0]
				prior[key] = images[1:]
				old, err := os.ReadFile(filepath.Join(baseline, entry.Before))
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
