package report

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
)

func TestSelectAffected(t *testing.T) {
	root := t.TempDir()
	paths := []string{"Parent.swift", "Card.swift", "Child.swift", "Other.swift"}
	files := map[string]*pb.IndexFileData{}
	types := map[string][]string{}
	for _, name := range paths {
		path := filepath.Join(root, name)
		files[path] = &pb.IndexFileData{ModuleName: "App"}
		if err := os.WriteFile(path, []byte("import SwiftUI\n#Preview { Text(\"demo\") }"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	parent, card, child := filepath.Join(root, paths[0]), filepath.Join(root, paths[1]), filepath.Join(root, paths[2])
	types["Card"] = []string{card}
	// A same-named declaration in another file won the single-path lookup.
	types["Child"] = []string{filepath.Join(root, paths[3])}
	files[child].Types = []*pb.IndexTypeInfo{{Name: "Parent.Child"}}
	files[parent].ReferencedTypeNames = []string{"Card"}
	files[card].ReferencedTypeNames = []string{"Child"}
	files[child].ModuleName = "Library"
	cache := analysis.NewIndexStoreCache(files, types)
	blocks, causes, err := selectAffected(context.Background(), root, paths, []string{paths[2]}, cache, &build.Settings{ModuleName: "App"})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[0].file != parent || blocks[1].file != card || len(causes[parent]) != 1 || causes[parent][0] != paths[2] {
		t.Fatalf("unexpected selection: %v %v", blocks, causes)
	}

	// Build info names the files of the app, whose modules do not have to be called like it.
	bs := &build.Settings{ModuleName: "HogeApp", SourceModules: map[string]string{parent: "App", card: "App", child: "Library"}}
	blocks, _, err = selectAffected(context.Background(), root, paths, []string{paths[2]}, cache, bs)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 || blocks[2].file != child {
		t.Fatalf("unexpected selection with build info: %v", blocks)
	}
}

func TestBaselinePixels(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	encode := func(level png.CompressionLevel) []byte {
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: level}
		if err := enc.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	original := encode(png.NoCompression)
	same := encode(png.BestCompression)
	img.Set(0, 0, color.White)
	changed := encode(png.BestCompression)
	ref := reportAssetsDirName + "/old.png"
	if err := os.Mkdir(filepath.Join(dir, reportAssetsDirName), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ref), original, 0600); err != nil {
		t.Fatal(err)
	}
	old := []manifestEntry{{Source: "A.swift", Image: ref}, {Source: "A.swift", Image: ref}}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, manifestFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	captures := []reportCapture{
		{file: "A.swift", png: same, startLine: 4},
		{file: "A.swift", png: changed, startLine: 9},
		{file: "A.swift", title: "New", png: changed, startLine: 11},
	}
	manifest, err := jsonRenderer(nil, dir)(captures, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var entries []manifestEntry
	if err = json.Unmarshal([]byte(manifest), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Before != ref || entries[0].Line != 9 || entries[1].Before != "" {
		t.Fatal(manifest)
	}
}
