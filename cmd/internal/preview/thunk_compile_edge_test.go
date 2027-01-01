package preview

// Thunk generation edge-case / limitation tests.
//
// This file documents what the thunk generator can and cannot handle.
// Each fixture is labelled "Edge" (expected to work) or "Limit" (known limitation).
// "Limit" tests verify the behaviour is correct (skipped gracefully, no crash)
// even when thunk generation cannot produce a dynamic replacement.

import (
	"testing"
)

// ============================================================
// Fixtures: edge cases that SHOULD work
// ============================================================

// Edge 1: async method
const fixtureAsyncMethod = `import SwiftUI

struct AsyncView: View {
    var body: some View {
        Text("Hello")
    }

    func fetchData() async -> String {
        "fetched"
    }
}
`

// Edge 2: throwing method
const fixtureThrowingMethod = `import SwiftUI

struct ThrowingView: View {
    var body: some View {
        Text("Hello")
    }

    func loadData() throws -> String {
        "loaded"
    }
}
`

// Edge 3: async throws method
const fixtureAsyncThrowsMethod = `import SwiftUI

struct AsyncThrowsView: View {
    var body: some View {
        Text("Hello")
    }

    func fetchOrFail() async throws -> String {
        "ok"
    }
}
`

// Edge 4: method with default parameter value
const fixtureDefaultParam = `import SwiftUI

struct DefaultParamView: View {
    var body: some View {
        Text("Hello")
    }

    func configure(animated: Bool = true, delay: Double = 0.3) {
        print("configure")
    }
}
`

// Edge 5: method with closure parameter
const fixtureClosureParam = `import SwiftUI

struct ClosureParamView: View {
    var body: some View {
        Text("Hello")
    }

    func onTap(action: @escaping () -> Void) {
        action()
    }
}
`

// Edge 6: method with inout parameter
const fixtureInoutParam = `import SwiftUI

struct InoutView: View {
    var body: some View {
        Text("Hello")
    }

    func increment(value: inout Int) {
        value += 1
    }
}
`

// Edge 7: class-based View (rare but valid)
const fixtureClassView = `import SwiftUI

class ClassBasedView: ObservableObject {
    var formatted: String {
        "class-based"
    }
}
`

// Edge 8: deeply nested types (3 levels)
const fixtureDeeplyNested = `import SwiftUI

struct Level1: View {
    struct Level2: View {
        struct Level3: View {
            var body: some View {
                Text("Deep")
            }
        }
        var body: some View {
            Level3()
        }
    }
    var body: some View {
        Level2()
    }
}
`

// Edge 9: multiple protocol conformance
const fixtureMultiProtocol = `import SwiftUI

struct MultiProtoView: View, Identifiable {
    let id = UUID()
    var body: some View {
        Text("Hello")
    }
}
`

// Edge 10: fileprivate computed property
const fixtureFileprivateProperty = `import SwiftUI

struct FileprivateView: View {
    fileprivate var theme: Color {
        Color.blue
    }
    var body: some View {
        Text("Hello")
            .foregroundColor(theme)
    }
}
`

// Edge 11: property returning optional type
const fixtureOptionalProperty = `import SwiftUI

struct OptionalView: View {
    var optionalText: String? {
        nil
    }
    var body: some View {
        Text(optionalText ?? "default")
    }
}
`

// Edge 12: method with variadic parameter
const fixtureVariadicParam = `import SwiftUI

struct VariadicView: View {
    var body: some View {
        Text("Hello")
    }

    func log(messages: String...) {
        for m in messages {
            print(m)
        }
    }
}
`

// Edge 13: method returning Void explicitly
const fixtureExplicitVoid = `import SwiftUI

struct VoidReturnView: View {
    var body: some View {
        Text("Hello")
    }

    func doWork() -> Void {
        print("working")
    }
}
`

// Edge 15: multiple computed properties with different return types
const fixtureMixedReturnTypes = `import SwiftUI

struct MixedView: View {
    var count: Int {
        42
    }
    var label: String {
        "hello"
    }
    var color: Color {
        .blue
    }
    var body: some View {
        Text("\(label): \(count)")
            .foregroundColor(color)
    }
}
`

// Edge 16: #Preview with NavigationStack
const fixturePreviewNavigation = `import SwiftUI

struct NavView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    NavigationStack {
        NavView()
    }
}
`

// Edge 17: #Preview with .environment modifier
const fixturePreviewEnvironment = `import SwiftUI

struct EnvView: View {
    @Environment(\.colorScheme) var colorScheme
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    EnvView()
        .environment(\.colorScheme, .dark)
}
`

// Edge 18: method with tuple return
const fixtureTupleReturn = `import SwiftUI

struct TupleView: View {
    var body: some View {
        Text("Hello")
    }

    func pair() -> (Int, String) {
        (1, "one")
    }
}
`

// Edge 19: method with @discardableResult
const fixtureDiscardableResult = `import SwiftUI

struct DiscardableView: View {
    var body: some View {
        Text("Hello")
    }

    @discardableResult
    func perform() -> Bool {
        true
    }
}
`

// Edge 20: #Preview with multiple @Previewable
const fixturePreviewMixedPreviewable = `import SwiftUI

struct MixedPreviewableView: View {
    @Binding var text: String
    var body: some View {
        Text(text)
    }
}

#Preview {
    @Previewable @State var count = 0
    @Previewable @State var text = "hello"
    MixedPreviewableView(text: $text)
}
`

// Edge 21: computed property with complex generic return type
const fixtureGenericReturnType = `import SwiftUI

struct GenericReturnView: View {
    var items: [String] {
        ["a", "b", "c"]
    }
    var body: some View {
        ForEach(items, id: \.self) { item in
            Text(item)
        }
    }
}
`

// Edge 22: method with labeled tuple parameter
const fixtureLabeledTupleParam = `import SwiftUI

struct LabeledTupleView: View {
    var body: some View {
        Text("Hello")
    }

    func process(point: (x: Int, y: Int)) -> String {
        "\(point.x), \(point.y)"
    }
}
`

// ============================================================
// Fixtures: known limitations
// ============================================================

// Limit 1: explicit get/set computed property.
// MemberSourceExtractor skips these because #sourceLocation breaks
// the Swift parser when wrapping accessor keywords.
const fixtureLimitGetSet = `import SwiftUI

struct GetSetView: View {
    private var _title: String = "Hello"
    var title: String {
        get { _title }
        set { _title = newValue }
    }
    var body: some View {
        Text(title)
    }
}
`

// Limit 2: generic method.
// @_dynamicReplacement does not support generic parameters.
const fixtureLimitGenericMethod = `import SwiftUI

struct GenericMethodView: View {
    var body: some View {
        Text("Hello")
    }

    func transform<T: CustomStringConvertible>(_ value: T) -> String {
        value.description
    }
}
`

// Limit 3: subscript.
// MemberSourceExtractor does not extract subscripts at all.
const fixtureLimitSubscript = `import SwiftUI

struct SubscriptView: View {
    private let data = ["a", "b", "c"]

    subscript(index: Int) -> String {
        data[index]
    }

    var body: some View {
        Text(self[0])
    }
}
`

// Limit 4: static computed property.
// Index Store filters out static members (only INSTANCE_PROPERTY/INSTANCE_METHOD pass).
const fixtureLimitStaticProperty = `import SwiftUI

struct StaticPropView: View {
    static var defaultTitle: String {
        "Default"
    }
    var body: some View {
        Text(StaticPropView.defaultTitle)
    }
}
`

// Limit 5: willSet/didSet observer property.
// These are stored properties with observers, not computed properties.
// Index Store reports them as non-computed, so they are filtered out.
const fixtureLimitWillSetDidSet = `import SwiftUI

class ObserverModel: ObservableObject {
    @Published var count: Int = 0 {
        willSet { print("will set to \(newValue)") }
        didSet { print("did set from \(oldValue)") }
    }
}

struct ObserverView: View {
    @StateObject var model = ObserverModel()
    var body: some View {
        Text("\(model.count)")
    }
}
`

// Limit 6: overloaded methods with the same name and argument labels.
// The fallback map only keeps the first occurrence per (typeName, name, kind).
// When line numbers don't match exactly, the wrong overload may be selected.
const fixtureLimitOverloadedMethods = `import SwiftUI

struct OverloadView: View {
    var body: some View {
        Text("Hello")
    }

    func process(value: Int) -> String {
        "int: \(value)"
    }

    func process(value: String) -> String {
        "string: \(value)"
    }
}
`

// Limit 7: @ViewBuilder annotated computed property.
// The parser sees this as a regular computed property, but the generated thunk
// may not propagate the @ViewBuilder attribute, leading to type mismatches
// when the body contains multiple statements that rely on ViewBuilder.
const fixtureLimitViewBuilder = `import SwiftUI

struct ViewBuilderView: View {
    @ViewBuilder
    var content: some View {
        Text("Line 1")
        Text("Line 2")
    }
    var body: some View {
        content
    }
}
`

// Limit 8: actor type.
// While actors are parsed, @_dynamicReplacement may not work correctly
// with actor isolation because replacements bypass isolation checks.
const fixtureLimitActorStore = `import Foundation

actor DataStore {
    var formatted: String {
        "stored"
    }

    func fetch() -> String {
        "fetched"
    }
}
`

const fixtureLimitActorView = `import SwiftUI

struct ActorView: View {
    var body: some View {
        Text("Hello")
    }
}
`

// Limit 9: generic initializer.
// @_dynamicReplacement does not support generic parameters, so generic inits are skipped.
const fixtureLimitGenericInit = `import SwiftUI

struct GenericInitView: View {
    let text: String

    init<S: StringProtocol>(content: S) {
        self.text = String(content)
    }

    var body: some View {
        Text(text)
    }
}
`

// Limit 10: free function (not in a type).
// MemberSourceExtractor only extracts members within type/extension contexts.
const fixtureLimitFreeFunction = `import SwiftUI

func globalHelper() -> String {
    "global"
}

struct FreeFuncView: View {
    var body: some View {
        Text(globalHelper())
    }
}
`

// Limit 11: multiple unnamed #Preview blocks.
// Only the first one is selected by default. Others are ignored unless
// explicitly selected by index.
const fixtureLimitMultipleUnnamedPreviews = `import SwiftUI

struct MultiPreviewView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    MultiPreviewView()
        .padding()
}

#Preview {
    MultiPreviewView()
        .background(Color.red)
}
`

// Limit 12: property with explicit type annotation using generics.
// e.g. `var items: Array<String>` — the TypeExpr should be preserved correctly.
const fixtureLimitGenericTypeAnnotation = `import SwiftUI

struct GenericTypeView: View {
    var items: Array<String> {
        ["hello", "world"]
    }
    var body: some View {
        ForEach(items, id: \.self) { Text($0) }
    }
}
`

func TestThunks_EdgeCases(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "AsyncMethod",
			sources:  map[string]string{"AsyncView.swift": fixtureAsyncMethod},
			target:   "AsyncView.swift",
			replaced: "AsyncView.body AsyncView.fetchData()",
		},
		{
			name:     "ThrowingMethod",
			sources:  map[string]string{"ThrowingView.swift": fixtureThrowingMethod},
			target:   "ThrowingView.swift",
			replaced: "ThrowingView.body ThrowingView.loadData()",
		},
		{
			name:     "AsyncThrowsMethod",
			sources:  map[string]string{"AsyncThrowsView.swift": fixtureAsyncThrowsMethod},
			target:   "AsyncThrowsView.swift",
			replaced: "AsyncThrowsView.body AsyncThrowsView.fetchOrFail()",
		},
		{
			name:     "DefaultParam",
			sources:  map[string]string{"DefaultParamView.swift": fixtureDefaultParam},
			target:   "DefaultParamView.swift",
			replaced: "DefaultParamView.body DefaultParamView.configure(animated:delay:)",
		},
		{
			name:     "ClosureParam",
			sources:  map[string]string{"ClosureParamView.swift": fixtureClosureParam},
			target:   "ClosureParamView.swift",
			replaced: "ClosureParamView.body ClosureParamView.onTap(action:)",
		},
		{
			name:     "InoutParam",
			sources:  map[string]string{"InoutView.swift": fixtureInoutParam},
			target:   "InoutView.swift",
			replaced: "InoutView.body InoutView.increment(value:)",
		},
		{
			name:     "DeeplyNestedTypes",
			sources:  map[string]string{"Level1.swift": fixtureDeeplyNested},
			target:   "Level1.swift",
			replaced: "Level1.Level2.Level3.body Level1.Level2.body Level1.body",
		},
		{
			name:     "MultiProtocol",
			sources:  map[string]string{"MultiProtoView.swift": fixtureMultiProtocol},
			target:   "MultiProtoView.swift",
			replaced: "MultiProtoView.body",
		},
		{
			name:     "FileprivateProperty",
			sources:  map[string]string{"FileprivateView.swift": fixtureFileprivateProperty},
			target:   "FileprivateView.swift",
			replaced: "FileprivateView.body FileprivateView.theme",
		},
		{
			name:     "OptionalProperty",
			sources:  map[string]string{"OptionalView.swift": fixtureOptionalProperty},
			target:   "OptionalView.swift",
			replaced: "OptionalView.body OptionalView.optionalText",
		},
		{
			name:     "VariadicParam",
			sources:  map[string]string{"VariadicView.swift": fixtureVariadicParam},
			target:   "VariadicView.swift",
			replaced: "VariadicView.body VariadicView.log(messages:)",
		},
		{
			name:     "ExplicitVoidReturn",
			sources:  map[string]string{"VoidReturnView.swift": fixtureExplicitVoid},
			target:   "VoidReturnView.swift",
			replaced: "VoidReturnView.body VoidReturnView.doWork()",
		},
		{
			name:     "MixedReturnTypes",
			sources:  map[string]string{"MixedView.swift": fixtureMixedReturnTypes},
			target:   "MixedView.swift",
			replaced: "MixedView.body MixedView.color MixedView.count MixedView.label",
		},
		{
			name:     "PreviewNavigation",
			sources:  map[string]string{"NavView.swift": fixturePreviewNavigation},
			target:   "NavView.swift",
			replaced: "NavView.body",
		},
		{
			name:     "PreviewEnvironment",
			sources:  map[string]string{"EnvView.swift": fixturePreviewEnvironment},
			target:   "EnvView.swift",
			replaced: "EnvView.body",
		},
		{
			name:     "TupleReturn",
			sources:  map[string]string{"TupleView.swift": fixtureTupleReturn},
			target:   "TupleView.swift",
			replaced: "TupleView.body TupleView.pair()",
		},
		{
			name:     "DiscardableResult",
			sources:  map[string]string{"DiscardableView.swift": fixtureDiscardableResult},
			target:   "DiscardableView.swift",
			replaced: "DiscardableView.body DiscardableView.perform()",
		},
		{
			name:     "PreviewMixedPreviewable",
			sources:  map[string]string{"MixedPreviewableView.swift": fixturePreviewMixedPreviewable},
			target:   "MixedPreviewableView.swift",
			replaced: "MixedPreviewableView.body",
		},
		{
			name:     "GenericReturnType",
			sources:  map[string]string{"GenericReturnView.swift": fixtureGenericReturnType},
			target:   "GenericReturnView.swift",
			replaced: "GenericReturnView.body GenericReturnView.items",
		},
		{
			name:     "LabeledTupleParam",
			sources:  map[string]string{"LabeledTupleView.swift": fixtureLabeledTupleParam},
			target:   "LabeledTupleView.swift",
			replaced: "LabeledTupleView.body LabeledTupleView.process(point:)",
		},
	})
}

const fixtureClassUserView = `import SwiftUI

struct ClassUserView: View {
    @StateObject var model = ClassBasedView()
    var body: some View {
        Text(model.formatted)
    }
}

#Preview {
    ClassUserView()
}
`

// Code that thunks leave alone, and code that looks as if they would.
func TestThunks_Limitations(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "GetSetProperty_SkipsAccessor",
			sources:  map[string]string{"GetSetView.swift": fixtureLimitGetSet},
			target:   "GetSetView.swift",
			replaced: "GetSetView.body",
		},
		{
			// @_dynamicReplacement does not support generic parameters.
			name:     "GenericMethod_Skipped",
			sources:  map[string]string{"GenericMethodView.swift": fixtureLimitGenericMethod},
			target:   "GenericMethodView.swift",
			replaced: "GenericMethodView.body",
		},
		{
			name:     "Subscript_NotExtracted",
			sources:  map[string]string{"SubscriptView.swift": fixtureLimitSubscript},
			target:   "SubscriptView.swift",
			replaced: "SubscriptView.body",
		},
		{
			// The code of static members belongs to the skeleton.
			name:     "StaticProperty_FilteredOut",
			sources:  map[string]string{"StaticPropView.swift": fixtureLimitStaticProperty},
			target:   "StaticPropView.swift",
			replaced: "StaticPropView.body",
		},
		{
			// A property with observers is stored, not computed.
			name:     "WillSetDidSet_NotComputed",
			sources:  map[string]string{"ObserverView.swift": fixtureLimitWillSetDidSet},
			target:   "ObserverView.swift",
			replaced: "ObserverView.body",
		},
		{
			name:     "OverloadedMethods_BothReplaced",
			sources:  map[string]string{"OverloadView.swift": fixtureLimitOverloadedMethods},
			target:   "OverloadView.swift",
			replaced: "OverloadView.body OverloadView.process(value:) OverloadView.process(value:)",
		},
		{
			name:     "ViewBuilder",
			sources:  map[string]string{"ViewBuilderView.swift": fixtureLimitViewBuilder},
			target:   "ViewBuilderView.swift",
			replaced: "ViewBuilderView.body ViewBuilderView.content",
		},
		{
			name:     "GenericInit_Skipped",
			sources:  map[string]string{"GenericInitView.swift": fixtureLimitGenericInit},
			target:   "GenericInitView.swift",
			replaced: "GenericInitView.body",
		},
		{
			name:     "FreeFunction_NotExtracted",
			sources:  map[string]string{"FreeFuncView.swift": fixtureLimitFreeFunction},
			target:   "FreeFuncView.swift",
			replaced: "FreeFuncView.body",
		},
		{
			name:     "MultipleUnnamedPreviews_FirstSelected",
			sources:  map[string]string{"MultiPreviewView.swift": fixtureLimitMultipleUnnamedPreviews},
			target:   "MultiPreviewView.swift",
			replaced: "MultiPreviewView.body",
			shows:    ".padding()",
		},
		{
			name:     "GenericTypeAnnotation",
			sources:  map[string]string{"GenericTypeView.swift": fixtureLimitGenericTypeAnnotation},
			target:   "GenericTypeView.swift",
			replaced: "GenericTypeView.body GenericTypeView.items",
		},
		{
			name: "ClassView_Dependency",
			sources: map[string]string{
				"ClassUserView.swift":  fixtureClassUserView,
				"ClassBasedView.swift": fixtureClassView,
			},
			target:   "ClassUserView.swift",
			replaced: "ClassBasedView.formatted ClassUserView.body",
		},
		{
			name: "Actor_Dependency",
			sources: map[string]string{
				"ActorView.swift": fixtureLimitActorView,
				"DataStore.swift": fixtureLimitActorStore,
			},
			target:   "ActorView.swift",
			replaced: "ActorView.body DataStore.fetch() DataStore.formatted",
		},
	})
}
