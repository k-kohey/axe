package preview

import "testing"

func TestThunks_Regressions(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name: "MethodIncluded",
			sources: map[string]string{"GreetMethodView.swift": `import SwiftUI

struct GreetMethodView: View {
    var body: some View {
        Text(greet(name: "World"))
    }

    func greet(name: String) -> String {
        "Hello, \(name)"
    }
}
`},
			target:   "GreetMethodView.swift",
			replaced: "GreetMethodView.body GreetMethodView.greet(name:)",
		},
		{
			name: "MethodNoArgs",
			sources: map[string]string{"RefreshMethodView.swift": `import SwiftUI

struct RefreshMethodView: View {
    var body: some View {
        Text("Hello")
    }

    func refresh() {
        print("refreshing")
    }
}
`},
			target:   "RefreshMethodView.swift",
			replaced: "RefreshMethodView.body RefreshMethodView.refresh()",
		},
		{
			name: "OverloadedMethodsIncluded",
			sources: map[string]string{"OverloadMethodView.swift": `import SwiftUI

struct OverloadMethodView: View {
    var body: some View {
        Text("Hello")
    }

    func log() {
        print("no params")
    }

    func log(message: String) {
        print(message)
    }

    func log(message: String, level: Int) {
        print("[\(level)] \(message)")
    }
}
`},
			target:   "OverloadMethodView.swift",
			replaced: "OverloadMethodView.body OverloadMethodView.log() OverloadMethodView.log(message:) OverloadMethodView.log(message:level:)",
		},
		{
			name: "ShortNameCollision_TwoParents",
			sources: map[string]string{"CardsView.swift": `import SwiftUI

struct FeatureX {
    struct Card: View {
        var body: some View { Text("X") }
    }
}

struct FeatureY {
    struct Card: View {
        var body: some View { Text("Y") }
    }
}

struct CardsView: View {
    var body: some View {
        VStack {
            FeatureX.Card()
            FeatureY.Card()
        }
    }
}

#Preview {
    CardsView()
}
`},
			target:   "CardsView.swift",
			replaced: "CardsView.body FeatureX.Card.body FeatureY.Card.body",
		},
		{
			name: "ShortNameCollision_ParentChild",
			sources: map[string]string{"WrapperView.swift": `import SwiftUI

struct Container {
    struct Container: View {
        var label: String { "Inner" }
        var body: some View { Text(label) }
    }
    var dummy: String { "outer" }
}

struct WrapperView: View {
    var body: some View {
        Container.Container()
    }
}

#Preview {
    WrapperView()
}
`},
			target:   "WrapperView.swift",
			replaced: "Container.Container.body Container.Container.label Container.dummy WrapperView.body",
		},
		{
			name: "ShortNameCollision_Triple",
			sources: map[string]string{"TableView.swift": `import SwiftUI

struct SectionA {
    struct Cell: View {
        var body: some View { Text("A") }
    }
}

struct SectionB {
    struct Cell: View {
        var body: some View { Text("B") }
    }
}

struct SectionC {
    struct Cell: View {
        var body: some View { Text("C") }
    }
}

struct TableView: View {
    var body: some View {
        VStack {
            SectionA.Cell()
            SectionB.Cell()
            SectionC.Cell()
        }
    }
}

#Preview {
    TableView()
}
`},
			target:   "TableView.swift",
			replaced: "SectionA.Cell.body SectionB.Cell.body SectionC.Cell.body TableView.body",
		},
		{
			name: "ShortNameCollision_DifferentDepth",
			sources: map[string]string{"AppView.swift": `import SwiftUI

struct Screens {
    struct Content: View {
        var body: some View { Text("Screens.Content") }
    }
}

struct Settings {
    struct Advanced {
        struct Content: View {
            var body: some View { Text("Settings.Advanced.Content") }
        }
    }
}

struct AppView: View {
    var body: some View {
        VStack {
            Screens.Content()
            Settings.Advanced.Content()
        }
    }
}

#Preview {
    AppView()
}
`},
			target:   "AppView.swift",
			replaced: "AppView.body Screens.Content.body Settings.Advanced.Content.body",
		},
		{
			name: "ShortNameCollision_ExtensionNested",
			sources: map[string]string{"CardView.swift": `import SwiftUI

struct Theme {
    struct Style {
        var color: Color { .blue }
    }
}

struct CardView: View {
    var body: some View {
        Text("Card").foregroundColor(Theme.Style().color)
    }
}

extension CardView {
    struct Style {
        var font: String { "body" }
    }
}

#Preview {
    CardView()
}
`},
			target:   "CardView.swift",
			replaced: "CardView.Style.font CardView.body Theme.Style.color",
		},
		{
			name: "DepOnlyImport",
			sources: map[string]string{
				"ImportMergeHost.swift": `import SwiftUI

struct ImportMergeHost: View {
    var body: some View {
        MapDepView()
    }
}

#Preview {
    VStack {
        ImportMergeHost()
        Map()
    }
}
`,
				"MapDepView.swift": `import SwiftUI
import MapKit

struct MapDepView: View {
    var body: some View {
        Map()
    }
}
`,
			},
			target:   "ImportMergeHost.swift",
			replaced: "ImportMergeHost.body MapDepView.body",
		},
		{
			name: "ConditionalImportInThunk",
			sources: map[string]string{"ConditionalImportView.swift": `import SwiftUI
#if canImport(MapKit)
import MapKit
#endif

struct ConditionalImportView: View {
    var region: MKCoordinateRegion {
        MKCoordinateRegion()
    }

    var body: some View {
        Text("Lat: \(region.center.latitude)")
    }
}

#Preview {
    ConditionalImportView()
}
`},
			target:   "ConditionalImportView.swift",
			replaced: "ConditionalImportView.body ConditionalImportView.region",
		},
		{
			name: "ExtensionOnlyTarget",
			sources: map[string]string{
				"ExtOnlyTarget.swift": `import SwiftUI

struct ExtOnlyTarget: View {
    var body: some View {
        Text(extra)
    }
}
`,
				"ExtOnlyTarget+Preview.swift": `import SwiftUI

extension ExtOnlyTarget {
    var extra: String { "Extension" }
}

#Preview {
    ExtOnlyTarget()
}
`,
			},
			target:   "ExtOnlyTarget+Preview.swift",
			replaced: "ExtOnlyTarget.body ExtOnlyTarget.extra",
		},
	})
}
