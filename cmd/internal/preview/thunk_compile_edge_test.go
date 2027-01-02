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

const fixtureGetSet = `import SwiftUI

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

const fixtureGenericMethod = `import SwiftUI

struct GenericMethodView: View {
    var body: some View {
        Text("Hello")
    }

    func transform<T: CustomStringConvertible>(_ value: T) -> String {
        value.description
    }
}
`

const fixtureSubscript = `import SwiftUI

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

const fixtureStaticProperty = `import SwiftUI

struct StaticPropView: View {
    static var defaultTitle: String {
        "Default"
    }
    var body: some View {
        Text(StaticPropView.defaultTitle)
    }
}
`

// These are stored properties, and swiftc cannot replace their observers: with the flags of a thunk
// it crashes, and without them the replacement for a @Published property has no effect.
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

const fixtureOverloadedMethods = `import SwiftUI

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

// The thunk does not repeat @ViewBuilder, because swiftc takes it from the property.
const fixtureViewBuilder = `import SwiftUI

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

const fixtureActorStore = `import Foundation

actor DataStore {
    var formatted: String {
        "stored"
    }

    func fetch() -> String {
        "fetched"
    }
}
`

const fixtureActorView = `import SwiftUI

struct ActorView: View {
    var body: some View {
        Text("Hello")
    }
}
`

// swiftc could replace an initializer, generic or not. But outside of the module it does not know
// that "title" and "isOn" have default values, and rejects one that does not assign them.
const fixtureLimitInit = `import SwiftUI

struct InitView: View {
    let text: String
    var title = "title"
    @State private var isOn = false

    init(text: String) {
        self.text = text
    }

    init<S: StringProtocol>(content: S) {
        self.text = String(content)
    }

    var body: some View {
        Text(text)
    }
}
`

const fixtureFreeFunction = `import SwiftUI

func globalHelper() -> String {
    "global"
}

// swiftc does not infer the result builder of a function that is not in a type.
@ViewBuilder func globalRow(_ isLong: Bool) -> some View {
    Text("a")
    if isLong { Text("b") }
}

private func privateHelper() -> Int { 1 }

fileprivate var privateSize: Int { 1 }

struct FreeFuncView: View {
    var body: some View {
        Text(globalHelper())
        globalRow(privateHelper() == privateSize)
    }
}
`

// Declarations with the same names as the private ones in the other file.
const fixtureFreeFunctionNamesakes = `import SwiftUI

private func privateHelper() -> Int { 2 }

private var privateSize: Int { 2 }

struct FreeFuncNamesakeView: View {
    var body: some View {
        Text("\(privateHelper() + privateSize)")
    }
}
`

// swiftc ignores what tells these declarations apart, except for other, other(_:) and view.
const fixtureLimitTwins = `import SwiftUI

struct Twins<T> {
    func describe<V: View>(_ value: V) -> Int { 1 }
    func describe<V: StringProtocol>(_ value: V) -> Int { 2 }
    func label(_ value: some View) -> Int { 1 }
    func label(_ value: some StringProtocol) -> Int { 2 }
    func other<V: View>(_ value: V) -> Int { 1 }
    func other<V: StringProtocol>(_ value: V) -> String { "" }
    func other<V: View>(_ value: V) -> some View { value }
    func other<V: StringProtocol>(_ value: V) -> some View { Text(value) }
}

extension Twins where T == Int {
    var count: Int { 1 }
    static var size: Int { 1 }
    var other: Int { 1 }
    var view: some View { Text("a") }
}

extension Twins where T == String {
    var count: Int { 2 }
    static var size: Int { 2 }
    var other: String { "" }
    var view: some View { Color.red }
}

struct TwinsView: View {
    var body: some View { Text("a") }
}
`

// swiftc does not make these replaceable, or a thunk cannot name or contain them.
const fixtureLimitDeclarations = `import SwiftUI

struct Amount {
    var value = 1
    static func + (a: Amount, b: Amount) -> Amount { a }
    var twice: Int { _read { yield value } }
    subscript() -> Int { value }
}

public struct Inlined {
    @inlinable public func size() -> Int { 1 }
    @inlinable public var count: Int { 1 }
}

func < (a: Amount, b: Amount) -> Bool { a.value < b.value }

@_cdecl("hoge") func exported() {}

struct DeclarationsView: View {
    var body: some View { Text("a") }
}
`

const fixtureMultipleUnnamedPreviews = `import SwiftUI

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

const fixtureGenericTypeAnnotation = `import SwiftUI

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
		{
			name:     "GetSetProperty",
			sources:  map[string]string{"GetSetView.swift": fixtureGetSet},
			target:   "GetSetView.swift",
			replaced: "GetSetView.body GetSetView.title",
		},
		{
			name:     "GenericMethod",
			sources:  map[string]string{"GenericMethodView.swift": fixtureGenericMethod},
			target:   "GenericMethodView.swift",
			replaced: "GenericMethodView.body GenericMethodView.transform(_:)",
		},
		{
			name:     "Subscript",
			sources:  map[string]string{"SubscriptView.swift": fixtureSubscript},
			target:   "SubscriptView.swift",
			replaced: "SubscriptView.body SubscriptView.subscript(_:)",
		},
		{
			name:     "StaticProperty",
			sources:  map[string]string{"StaticPropView.swift": fixtureStaticProperty},
			target:   "StaticPropView.swift",
			replaced: "StaticPropView.body StaticPropView.defaultTitle",
		},
		{
			name: "TopLevel",
			sources: map[string]string{
				"FreeFuncView.swift":         fixtureFreeFunction,
				"FreeFuncNamesakeView.swift": fixtureFreeFunctionNamesakes,
			},
			target: "FreeFuncView.swift",
			replaced: "FreeFuncNamesakeView.body FreeFuncView.body globalHelper() globalRow(_:) " +
				"privateHelper() privateHelper() privateSize privateSize",
		},
		{
			name:     "OverloadedMethods",
			sources:  map[string]string{"OverloadView.swift": fixtureOverloadedMethods},
			target:   "OverloadView.swift",
			replaced: "OverloadView.body OverloadView.process(value:) OverloadView.process(value:)",
		},
		{
			name:     "ViewBuilder",
			sources:  map[string]string{"ViewBuilderView.swift": fixtureViewBuilder},
			target:   "ViewBuilderView.swift",
			replaced: "ViewBuilderView.body ViewBuilderView.content",
		},
		{
			name:     "MultipleUnnamedPreviews_FirstSelected",
			sources:  map[string]string{"MultiPreviewView.swift": fixtureMultipleUnnamedPreviews},
			target:   "MultiPreviewView.swift",
			replaced: "MultiPreviewView.body",
			shows:    ".padding()",
		},
		{
			name:     "GenericTypeAnnotation",
			sources:  map[string]string{"GenericTypeView.swift": fixtureGenericTypeAnnotation},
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
				"ActorView.swift": fixtureActorView,
				"DataStore.swift": fixtureActorStore,
			},
			target:   "ActorView.swift",
			replaced: "ActorView.body DataStore.fetch() DataStore.formatted",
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

// Members that thunks leave alone, so that editing them rebuilds the app.
func TestThunks_Limitations(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "Observers",
			sources:  map[string]string{"ObserverView.swift": fixtureLimitWillSetDidSet},
			target:   "ObserverView.swift",
			replaced: "ObserverView.body",
		},
		{
			name:     "Initializers",
			sources:  map[string]string{"InitView.swift": fixtureLimitInit},
			target:   "InitView.swift",
			replaced: "InitView.body",
		},
		{
			name:    "Twins",
			sources: map[string]string{"TwinsView.swift": fixtureLimitTwins},
			target:  "TwinsView.swift",
			replaced: "Twins.other Twins.other Twins.other(_:) Twins.other(_:) Twins.other(_:) Twins.other(_:) " +
				"Twins.view Twins.view TwinsView.body",
		},
		{
			name:     "Declarations",
			sources:  map[string]string{"DeclarationsView.swift": fixtureLimitDeclarations},
			target:   "DeclarationsView.swift",
			replaced: "DeclarationsView.body",
		},
	})
}
