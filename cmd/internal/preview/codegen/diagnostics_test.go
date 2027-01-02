package codegen

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

func TestFailingMembers(t *testing.T) {
	t.Parallel()
	member := func(position, line, bodyLine int, source string) analysis.Member {
		return analysis.Member{Position: position, Line: line, Bodies: []analysis.Body{{Line: bodyLine, Source: source}}}
	}
	files := []analysis.FileThunkData{
		{AbsPath: "/src/HogeView.swift", Types: []analysis.TypeInfo{{
			Members: []analysis.Member{
				member(0, 4, 5, "        Text(a)\n            .bold()"), // closes on line 7
				member(1, 8, 8, "1"),
				member(3, 9, 9, "2"),
				member(4, 20, 21, "3"),
			},
		}, {
			Members: []analysis.Member{ // at the top level
				{Position: 5, Line: 40, Bodies: []analysis.Body{{Accessor: "get", Line: 42, Source: "1"}, {Accessor: "set", Line: 45, Source: "2\n3"}}},
				{Position: 6, Line: 50, Bodies: []analysis.Body{{Accessor: "set", Line: 54, Source: "2"}, {Accessor: "get", Line: 51, Source: "1"}}},
			},
		}}},
		{AbsPath: "/src/PiyoView.swift", Types: []analysis.TypeInfo{
			// The members of a nested type come first.
			{Members: []analysis.Member{member(0, 6, 7, "Text(a)")}},
			{Members: []analysis.Member{member(1, 2, 3, "struct Nested {\n\n"), member(2, 20, 20, "1"), member(3, 20, 20, "2")}},
		}},
		{AbsPath: "/src/FugaView.swift", Types: []analysis.TypeInfo{{
			Members: []analysis.Member{member(0, 4, 5, "Text(b)")},
		}}},
		{AbsPath: "/src/Main.swift"},
	}
	const dir = "/thunks"
	hogeThunk := filepath.Join(dir, "thunk_2_HogeView.swift")
	mainThunk := filepath.Join(dir, "thunk_2__main.swift")

	tests := []struct {
		name   string
		output string
		want   map[string][]int
	}{
		{"declaration", "/src/HogeView.swift:4:5: error: x", map[string][]int{"/src/HogeView.swift": {0}}},
		{"body", "/src/HogeView.swift:6:5: error: x", map[string][]int{"/src/HogeView.swift": {0}}},
		{"closing brace", "/src/HogeView.swift:7:5: error: missing return", map[string][]int{"/src/HogeView.swift": {0}}},
		{"next member starts on the closing line", "/src/HogeView.swift:9:5: error: x", map[string][]int{"/src/HogeView.swift": {3}}},
		{"method", "/src/HogeView.swift:21:5: error: x", map[string][]int{"/src/HogeView.swift": {4}}},
		{
			"several files", "/src/HogeView.swift:8:5: error: x\n  1 | code\n/src/FugaView.swift:5:1: error: y",
			map[string][]int{"/src/HogeView.swift": {1}, "/src/FugaView.swift": {0}},
		},
		{"nested type on the closing line of an earlier member", "/src/PiyoView.swift:6:5: error: x", map[string][]int{"/src/PiyoView.swift": {0}}},
		{"two members in one line", "/src/PiyoView.swift:20:5: error: x", map[string][]int{"/src/PiyoView.swift": {2, 3}}},
		{
			"several members", "/src/HogeView.swift:4:5: error: x\n/src/HogeView.swift:8:5: error: y",
			map[string][]int{"/src/HogeView.swift": {0, 1}},
		},
		{"generated code of a file", hogeThunk + ":3:8: error: no such module", map[string][]int{"/src/HogeView.swift": {0, 1, 3, 4, 5, 6}}},
		{"first accessor", "/src/HogeView.swift:42:5: error: x", map[string][]int{"/src/HogeView.swift": {5}}},
		{"between accessors", "/src/HogeView.swift:44:5: error: x", map[string][]int{"/src/HogeView.swift": {5}}},
		{"end of the last accessor", "/src/HogeView.swift:47:5: error: x", map[string][]int{"/src/HogeView.swift": {5}}},
		{"after the last accessor", "/src/HogeView.swift:48:5: error: x", map[string][]int{}},
		{"setter in front of the getter", "/src/HogeView.swift:55:5: error: x", map[string][]int{"/src/HogeView.swift": {6}}},
		{"warning", "/src/HogeView.swift:4:5: warning: x", map[string][]int{}},
		{"#Preview", "/src/HogeView.swift:30:5: error: x", map[string][]int{}},
		{"main thunk", mainThunk + ":3:8: error: x", map[string][]int{}},
		{"no location", "error: link command failed", map[string][]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := &CompileError{Err: errors.New("exit status 1"), Output: tt.output}
			got := make(map[string][]int)
			for path, members := range err.FailingMembers(files, dir, 2) {
				got[path] = slices.Sorted(maps.Keys(members))
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("FailingMembers() = %v, want %v", got, tt.want)
			}
		})
	}
}
