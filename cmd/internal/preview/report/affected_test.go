package report

import (
	"context"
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
