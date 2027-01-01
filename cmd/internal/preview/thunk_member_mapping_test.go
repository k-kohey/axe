package preview

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

// bodiesByMember returns the trimmed body of each member the thunk replaces, by "Type.member".
// Members that are replaced more than once get all their bodies, which never compiles.
func bodiesByMember(files []analysis.FileThunkData) map[string]string {
	bodies := make(map[string]string)
	add := func(typeName, name, source string) {
		key := typeName + "." + name
		source = strings.Join(strings.Fields(source), " ")
		if previous, ok := bodies[key]; ok {
			source = previous + " AND " + source
		}
		bodies[key] = source
	}
	for _, f := range files {
		for _, t := range f.Types {
			for _, p := range t.Properties {
				add(t.Name, p.Name, p.Source)
			}
			for _, m := range t.Methods {
				add(t.Name, m.Selector, m.Source)
			}
		}
	}
	return bodies
}

// An edit moves the lines that the Index Store of the last build refers to. Every body still has
// to end up in the member it belongs to.
func TestHotReload_KeepsBodiesInTheirMembers(t *testing.T) {
	t.Parallel()
	const pad = "\n\n\n\n\n"
	tests := []struct {
		name, source, edited string
		built, reloaded      map[string]string
	}{
		{
			name:     "views in one file, lines removed",
			source:   "struct A: View {\nfunc helper() -> Int {" + pad + "1 }\nvar body: some View {\nText(\"A\") }\n}\nstruct B: View {\n\n\nvar body: some View {\nText(\"B\") }\n}\n",
			edited:   "struct A: View {\nfunc helper() -> Int {1 }\nvar body: some View {\nText(\"A\") }\n}\nstruct B: View {\n\n\nvar body: some View {\nText(\"B\") }\n}\n",
			built:    map[string]string{"A.helper()": "1", "A.body": `Text("A")`, "B.body": `Text("B")`},
			reloaded: map[string]string{"A.helper()": "1", "A.body": `Text("A")`, "B.body": `Text("B")`},
		},
		{
			name:     "same type name in two namespaces",
			source:   "enum X { struct Card: View { var body: some View {\nText(\"X\") } } }\nenum Y { struct Card: View { var body: some View {\nText(\"Y\") } } }\n",
			edited:   "enum X { struct Card: View { var body: some View {\n\nText(\"X2\") } } }\nenum Y { struct Card: View { var body: some View {\nText(\"Y\") } } }\n",
			built:    map[string]string{"X.Card.body": `Text("X")`, "Y.Card.body": `Text("Y")`},
			reloaded: map[string]string{"X.Card.body": `Text("X2")`, "Y.Card.body": `Text("Y")`},
		},
		{
			name:     "static and instance member",
			source:   "struct A: View {\nvar body: some View {\nText(\"A\") }\nstatic func label() -> Int { 1 }\nfunc label() -> Int { 2 }\n}\n",
			edited:   "struct A: View {\nvar body: some View {\n\nText(\"A\") }\nstatic func label() -> Int { 1 }\nfunc label() -> Int { 3 }\n}\n",
			built:    map[string]string{"A.body": `Text("A")`, "A.label()": "2"},
			reloaded: map[string]string{"A.body": `Text("A")`, "A.label()": "3"},
		},
		{
			name:     "conditional member",
			source:   "struct A: View {\nvar body: some View {\nText(\"A\") }\n#if os(macOS)\nvar label: Int { 1 }\n#else\nvar label: Int { 2 }\n#endif\n}\n",
			edited:   "struct A: View {\nvar body: some View {\n\n\nText(\"A\") }\n#if os(macOS)\nvar label: Int { 1 }\n#else\nvar label: Int { 3 }\n#endif\n}\n",
			built:    map[string]string{"A.body": `Text("A")`, "A.label": "2"},
			reloaded: map[string]string{"A.body": `Text("A")`, "A.label": "3"},
		},
		{
			name:     "extension of a sugared type",
			source:   "struct A: View {\nvar body: some View {\nText(\"A\") }\n}\nextension [Int] {\nvar total: Int { 1 }\n}\n",
			edited:   "struct A: View {\nvar body: some View {\n\nText(\"A\") }\n}\nextension [Int] {\nvar total: Int { 2 }\n}\n",
			built:    map[string]string{"A.body": `Text("A")`, "[Int].total": "1"},
			reloaded: map[string]string{"A.body": `Text("A")`, "[Int].total": "2"},
		},
		{
			name:     "namesakes of members that cannot be replaced",
			source:   "struct A: View {\nvar body: some View {\nText(\"A\") }\nstatic var title: String { \"static\" }\nvar title: String { get { \"instance\" } }\n}\nenum X { struct Card { var name: String { get { \"X\" } } } }\nenum Y { struct Card { var name: String { \"Y\" } } }\n",
			edited:   "struct A: View {\nvar body: some View {\n\nText(\"A2\") }\nstatic var title: String { \"static\" }\nvar title: String { get { \"instance\" } }\n}\nenum X { struct Card { var name: String { get { \"X\" } } } }\nenum Y { struct Card { var name: String { \"Y\" } } }\n",
			built:    map[string]string{"A.body": `Text("A")`, "Y.Card.name": `"Y"`},
			reloaded: map[string]string{"A.body": `Text("A2")`, "Y.Card.name": `"Y"`},
		},
		{
			name:     "protocol with a default implementation",
			source:   "protocol P { var title: String { get }\nfunc greet() -> Int }\nextension P {\nvar title: String { \"P\" }\nfunc greet() -> Int { 1 }\n}\nstruct A: View {\nvar body: some View {\nText(\"A\") }\n}\n",
			edited:   "protocol P { var title: String { get }\nfunc greet() -> Int }\nextension P {\nvar title: String { \n\"P2\" }\nfunc greet() -> Int { 1 }\n}\nstruct A: View {\nvar body: some View {\nText(\"A\") }\n}\n",
			built:    map[string]string{"P.title": `"P"`, "P.greet()": "1", "A.body": `Text("A")`},
			reloaded: map[string]string{"P.title": `"P2"`, "P.greet()": "1", "A.body": `Text("A")`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			job, path := buildEditableFixture(t, "import SwiftUI\n"+tt.source+fixturePreview)
			target, err := job.resolveTarget(context.Background(), 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := bodiesByMember(target.files); !maps.Equal(got, tt.built) {
				t.Errorf("after the build = %v\nwant %v", got, tt.built)
			}
			ws := newWatchState(&launchThunk{target: target, code: readBaseline([]string{path})}, nil, "0", nil, &buildLog{}, 0, 0)
			writeFixtureFile(t, filepath.Dir(path), filepath.Base(path), "import SwiftUI\n"+tt.edited+fixturePreview)
			analysis.ResetCache()
			plan := ws.plan(job, target, ws.readCode(target), false)
			if plan.missing != nil {
				t.Fatalf("the edit is not hot-reloaded: %v", plan.missing)
			}
			if got := bodiesByMember(plan.target.files); !maps.Equal(got, tt.reloaded) {
				t.Errorf("after the edit = %v\nwant %v", got, tt.reloaded)
			}
		})
	}
}
