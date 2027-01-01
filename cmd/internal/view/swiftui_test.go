package view

import (
	"reflect"
	"testing"
)

func TestParseSwiftUIJSON(t *testing.T) {
	size := &Size{Width: 50, Height: 10}
	for _, tt := range []struct {
		name    string
		input   string
		compact bool
		want    []SwiftUINode
	}{
		{"nothing", `[]`, true, nil},
		{
			"all properties",
			`[{"type":"SwiftUI.Text","value":"Text(\"Hello\")","transform":"T","size":"(50.0, 10.0)","position":"( -1.5 ,2)"}]`, true,
			[]SwiftUINode{{
				Name: "Text", Type: "SwiftUI.Text", Value: `Text("Hello")`, Transform: "T", Size: size, Position: &Point{X: -1.5, Y: 2},
			}},
		},
		{
			"type without module", `[{"type":"Text","size":" (50, 10) "}]`, true,
			[]SwiftUINode{{Name: "Text", Size: size}},
		},
		{
			"generic type", `[{"type":"SwiftUI.ModifiedContent<App.Row, SwiftUI.Padding>","size":"(50, 10)"}]`, true,
			[]SwiftUINode{{
				Name: "ModifiedContent<App.Row, SwiftUI.Padding>", Type: "SwiftUI.ModifiedContent<App.Row, SwiftUI.Padding>", Size: size,
			}},
		},
		{
			"generic type without module", `[{"type":"List<App.Row>","size":"(50, 10)"}]`, true,
			[]SwiftUINode{{Name: "List<App.Row>", Size: size}},
		},
		{
			"no type", `[{"size":"(50, 10)"}]`, true,
			[]SwiftUINode{{Name: "Unknown", Size: size}},
		},
		{
			"compact skips children without a size but not their children",
			`[{"type":"Stack","children":[{"type":"A","children":[{"type":"B","children":[{"type":"Text","size":"(50, 10)"}]}]},{"type":"Sized","size":"(50, 10)"}]}]`, true,
			[]SwiftUINode{{Name: "Stack", Children: []SwiftUINode{{Name: "Text", Size: size}, {Name: "Sized", Size: size}}}},
		},
		{
			"full keeps children without a size",
			`[{"type":"Stack","children":[{"type":"A","children":[{"type":"Text","size":"(50, 10)"}]}]}]`, false,
			[]SwiftUINode{{Name: "Stack", Children: []SwiftUINode{{Name: "A", Children: []SwiftUINode{{Name: "Text", Size: size}}}}}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSwiftUIJSON([]byte(tt.input), tt.compact)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
	if got, err := ParseSwiftUIJSON([]byte("not json"), true); err == nil {
		t.Errorf("invalid JSON: got %+v", got)
	}
}

func TestParseTupleRejects(t *testing.T) {
	for _, input := range []string{"", "1, 2", "(1, 2", "1, 2)", "1(1, 2)", "(1)", "(a, 2)", "(1, b)", "(1, 2, 3)"} {
		if a, b, ok := parseTuple(input); ok {
			t.Errorf("parseTuple(%q) = %v, %v", input, a, b)
		}
	}
}
