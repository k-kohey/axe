package preview

import (
	"os"
	"slices"
	"testing"
)

func TestCleanOldDylibs(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		keepAfter int
		removed   []string
	}{
		"none is old":             {keepAfter: 0},
		"none is old after start": {keepAfter: -1},
		"old ones of every kind": {keepAfter: 2, removed: []string{
			"thunk_0.dylib", "thunk_0_HogeView.swift", "thunk_0__main.swift", "thunk_1.dylib", "thunk_1.o",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			all := []string{
				"thunk_0.dylib", "thunk_0_HogeView.swift", "thunk_0__main.swift", "thunk_1.dylib", "thunk_1.o",
				"loader.dylib", "thunk_10.dylib", "thunk_10_HogeView.swift", "thunk_2.dylib", "thunk_2_HogeView.swift",
			}
			for _, file := range all {
				writeFixtureFile(t, dir, file, "")
			}

			cleanOldDylibs(dir, tt.keepAfter)

			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var left []string
			for _, entry := range entries {
				left = append(left, entry.Name())
			}
			want := slices.DeleteFunc(slices.Clone(all), func(file string) bool { return slices.Contains(tt.removed, file) })
			slices.Sort(want)
			if !slices.Equal(left, want) {
				t.Errorf("left %q, want %q", left, want)
			}
		})
	}
}
