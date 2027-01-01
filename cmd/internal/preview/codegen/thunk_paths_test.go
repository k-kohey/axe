package codegen

import (
	"slices"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

func TestPerFileThunkPaths(t *testing.T) {
	t.Parallel()
	types := []analysis.TypeInfo{{Name: "HogeView"}}
	files := []analysis.FileThunkData{
		{AbsPath: "/upper/ItemView.swift", Types: types},
		{AbsPath: "/lower/itemView.swift", Types: types}, // the same file for the file system of macOS
		{AbsPath: "/other/ItemView.swift", Types: types},
		{AbsPath: "/nothing/ToReplace.swift"},
		{AbsPath: "/reserved/_main.swift", Types: types},
	}
	want := []string{
		"/thunk/thunk_3_ItemView.swift",
		"/thunk/thunk_3_itemView_1.swift",
		"/thunk/thunk_3_ItemView_2.swift",
		"",
		"/thunk/thunk_3__main_1.swift",
	}
	if got := PerFileThunkPaths(files, "/thunk", 3); !slices.Equal(got, want) {
		t.Errorf("paths = %q\nwant    %q", got, want)
	}
}
