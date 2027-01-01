package preview

// Real-world project pattern tests for thunk generation.
//
// These test patterns commonly found in production SwiftUI projects
// that may not be covered by simple fixtures.

import (
	"testing"
)

// ============================================================
// Pattern 1: Generic View (struct MyView<T>: View)
//
// Generic types are common in reusable UI components.
// ============================================================

const fixtureGenericView = `import SwiftUI

struct GenericCard<Content: View>: View {
    let content: Content

    var headerText: String {
        "Header"
    }

    var body: some View {
        VStack {
            Text(headerText)
            content
        }
    }
}

struct GenericCardHost: View {
    var body: some View {
        GenericCard(content: Text("Hello"))
    }
}

#Preview {
    GenericCardHost()
}
`

// Check that computed property inside generic type gets thunk

// ============================================================
// Pattern 2: Extension-only file (no type declaration, only extensions)
//
// Common pattern: extension MyView { ... } in a separate file.
// The file has no struct/class declaration — only extensions.
// ============================================================

const fixtureExtensionOnlyBase = `import SwiftUI

struct ProfileView: View {
    var body: some View {
        Text(displayName)
    }
}
`

const fixtureExtensionOnlyExt = `import SwiftUI

extension ProfileView {
    var displayName: String {
        "John Doe"
    }
}
`

// ============================================================
// Pattern 3: Enum conforming to View
//
// While unusual, enums can conform to View with a computed body.
// ============================================================

const fixtureEnumView = `import SwiftUI

enum StatusBadge: View {
    case success
    case failure

    var color: Color {
        switch self {
        case .success: return .green
        case .failure: return .red
        }
    }

    var body: some View {
        Circle()
            .fill(color)
            .frame(width: 10, height: 10)
    }
}

struct StatusView: View {
    var body: some View {
        StatusBadge.success
    }
}

#Preview {
    StatusView()
}
`

// ============================================================
// Pattern 4: View with conditional compilation across platform
//
// #if os(iOS) / #if canImport(UIKit) etc.
// Common in cross-platform projects.
// ============================================================

const fixtureConditionalPlatform = `import SwiftUI

struct PlatformView: View {
    var platformName: String {
        #if os(iOS)
        "iOS"
        #elseif os(macOS)
        "macOS"
        #else
        "Unknown"
        #endif
    }

    var body: some View {
        Text(platformName)
    }
}

#Preview {
    PlatformView()
}
`

// ============================================================
// Pattern 5: View using existential types (any Protocol)
//
// Swift 5.7+ existential syntax.
// ============================================================

const fixtureExistentialType = `import SwiftUI

protocol Displayable {
    var displayText: String { get }
}

struct Item: Displayable {
    var displayText: String { "Item" }
}

struct ExistentialView: View {
    var item: any Displayable = Item()

    var formattedText: String {
        item.displayText.uppercased()
    }

    var body: some View {
        Text(formattedText)
    }
}

#Preview {
    ExistentialView()
}
`

// ============================================================
// Pattern 6: View with primary associated type (some Collection<Int>)
//
// Swift 5.7+ primary associated type syntax.
// ============================================================

const fixturePrimaryAssocType = `import SwiftUI

struct NumberListView: View {
    var numbers: some Collection<Int> {
        [1, 2, 3, 4, 5]
    }

    var body: some View {
        ForEach(Array(numbers), id: \.self) { n in
            Text("\(n)")
        }
    }
}

#Preview {
    NumberListView()
}
`

// ============================================================
// Pattern 7: nonisolated computed property
//
// nonisolated is a decl modifier like mutating.
// The thunk may not preserve it.
// ============================================================

const fixtureNonisolated = `import SwiftUI

@MainActor
struct IsolatedView: View {
    nonisolated var identifier: String {
        "view-id"
    }

    var body: some View {
        Text(identifier)
    }
}

#Preview {
    IsolatedView()
}
`

// ============================================================
// Pattern 8: Large View with many computed properties (10+)
//
// Tests performance and correctness at scale.
// ============================================================

const fixtureManyProperties = `import SwiftUI

struct DashboardView: View {
    var metric1: String { "100" }
    var metric2: String { "200" }
    var metric3: String { "300" }
    var metric4: String { "400" }
    var metric5: String { "500" }
    var metric6: String { "600" }
    var metric7: String { "700" }
    var metric8: String { "800" }
    var metric9: String { "900" }
    var metric10: String { "1000" }

    var summary: String {
        "\(metric1)-\(metric10)"
    }

    var body: some View {
        VStack {
            Text(metric1)
            Text(metric2)
            Text(metric3)
            Text(metric4)
            Text(metric5)
            Text(summary)
        }
    }
}

#Preview {
    DashboardView()
}
`

// ============================================================
// Pattern 9: View using SwiftData @Model (if available)
//
// @Model is a macro that generates conformance and storage.
// ============================================================

const fixtureSwiftDataModel = `import SwiftUI
import SwiftData

@Model
class TodoItem {
    var title: String
    var isDone: Bool

    init(title: String, isDone: Bool = false) {
        self.title = title
        self.isDone = isDone
    }

    var displayTitle: String {
        isDone ? "✓ \(title)" : title
    }
}

struct TodoRowView: View {
    var item: TodoItem

    var body: some View {
        Text(item.displayTitle)
    }
}
`

// ============================================================
// Pattern 10: View with access control modifiers
//
// public, internal, fileprivate, private on computed properties.
// ============================================================

const fixtureAccessControl = `import SwiftUI

public struct PublicView: View {
    public var publicProp: String {
        "public"
    }
    internal var internalProp: String {
        "internal"
    }
    fileprivate var fileprivateProp: String {
        "fileprivate"
    }
    private var privateProp: String {
        "private"
    }
    public var body: some View {
        VStack {
            Text(publicProp)
            Text(internalProp)
            Text(fileprivateProp)
            Text(privateProp)
        }
    }
}

#Preview {
    PublicView()
}
`

// Check all access levels produce thunks

// ============================================================
// Pattern 11: View with protocol conformance in extension
//
// Protocol methods defined in extension.
// ============================================================

const fixtureProtocolExtension = `import SwiftUI

protocol Configurable {
    var configuration: String { get }
}

struct ConfigView: View {
    var body: some View {
        Text(configuration)
    }
}

extension ConfigView: Configurable {
    var configuration: String {
        "Default Config"
    }
}

#Preview {
    ConfigView()
}
`

// ============================================================
// Pattern 13: View with #available check
//
// Runtime availability checks are common in production.
// ============================================================

const fixtureAvailabilityCheck = `import SwiftUI

struct AvailView: View {
    var styledText: some View {
        if #available(iOS 17.0, *) {
            Text("Modern")
                .fontDesign(.rounded)
        } else {
            Text("Legacy")
        }
    }

    var body: some View {
        styledText
    }
}

#Preview {
    AvailView()
}
`

// ============================================================
// Pattern 14: View with multiple #Preview blocks (named)
//
// Real projects often have multiple named previews.
// ============================================================

const fixtureMultipleNamedPreviews = `import SwiftUI

struct MultiPreviewTarget: View {
    var style: String = "default"

    var styledLabel: String {
        "[\(style)]"
    }

    var body: some View {
        Text(styledLabel)
    }
}

#Preview("Default") {
    MultiPreviewTarget()
}

#Preview("Custom") {
    MultiPreviewTarget(style: "custom")
}

#Preview("Large") {
    MultiPreviewTarget(style: "large")
        .font(.largeTitle)
}
`

// ============================================================
// Pattern 15: View with @ViewBuilder function
//
// @ViewBuilder on a function (not property).
// Since methods are not included (Root Cause A), this tests
// whether the @ViewBuilder attribute causes additional issues.
// ============================================================

const fixtureViewBuilderFunc = `import SwiftUI

struct BuilderFuncView: View {
    @ViewBuilder
    var header: some View {
        Text("Header")
            .font(.headline)
    }

    @ViewBuilder
    var footer: some View {
        Text("Footer")
            .font(.footnote)
    }

    var body: some View {
        VStack {
            header
            Spacer()
            footer
        }
    }
}

#Preview {
    BuilderFuncView()
}
`

// Check that @ViewBuilder properties get thunks

// ============================================================
// Pattern 16: private computed property returning some View
//
// @_private(sourceFile:) で private メンバーにアクセスする際、
// opaque return type (some View) の具体型解決が別コンパイル単位で正しく動作するか確認。
// SwiftUI で頻出する ViewBuilder 分割パターン。
// ============================================================

const fixturePrivateSomeView = `import SwiftUI

struct PrivateSomeViewTest: View {
    private var header: some View {
        Text("Header")
            .font(.headline)
    }

    private var content: some View {
        VStack {
            Text("Line 1")
            Text("Line 2")
        }
    }

    var body: some View {
        VStack {
            header
            content
        }
    }
}

#Preview {
    PrivateSomeViewTest()
}
`

// ============================================================
// Pattern 17: @ViewBuilder + private + some View
// ============================================================

const fixturePrivateViewBuilderSomeView = `import SwiftUI

struct PrivateViewBuilderTest: View {
    @ViewBuilder
    private var conditionalContent: some View {
        if Bool.random() {
            Text("A")
        } else {
            Text("B")
        }
    }

    var body: some View {
        conditionalContent
    }
}

#Preview {
    PrivateViewBuilderTest()
}
`

func TestThunks_RealWorld(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "GenericView",
			sources:  map[string]string{"GenericCard.swift": fixtureGenericView},
			target:   "GenericCard.swift",
			replaced: "GenericCard.body GenericCard.headerText GenericCardHost.body",
		},
		{
			name: "ExtensionOnlyFile",
			sources: map[string]string{
				"ProfileView.swift":     fixtureExtensionOnlyBase,
				"ProfileView+Ext.swift": fixtureExtensionOnlyExt,
			},
			target:   "ProfileView.swift",
			replaced: "ProfileView.body ProfileView.displayName",
		},
		{
			name:     "EnumView",
			sources:  map[string]string{"StatusView.swift": fixtureEnumView},
			target:   "StatusView.swift",
			replaced: "StatusBadge.body StatusBadge.color StatusView.body",
		},
		{
			name:     "ConditionalPlatform",
			sources:  map[string]string{"PlatformView.swift": fixtureConditionalPlatform},
			target:   "PlatformView.swift",
			replaced: "PlatformView.body PlatformView.platformName",
		},
		{
			name:     "ExistentialType",
			sources:  map[string]string{"ExistentialView.swift": fixtureExistentialType},
			target:   "ExistentialView.swift",
			replaced: "ExistentialView.body ExistentialView.formattedText Item.displayText",
		},
		{
			name:     "PrimaryAssociatedType",
			sources:  map[string]string{"NumberListView.swift": fixturePrimaryAssocType},
			target:   "NumberListView.swift",
			replaced: "NumberListView.body NumberListView.numbers",
		},
		{
			name:     "NonisolatedProperty",
			sources:  map[string]string{"IsolatedView.swift": fixtureNonisolated},
			target:   "IsolatedView.swift",
			replaced: "IsolatedView.body IsolatedView.identifier",
		},
		{
			name:     "ManyComputedProperties",
			sources:  map[string]string{"DashboardView.swift": fixtureManyProperties},
			target:   "DashboardView.swift",
			replaced: "DashboardView.body DashboardView.metric1 DashboardView.metric10 DashboardView.metric2 DashboardView.metric3 DashboardView.metric4 DashboardView.metric5 DashboardView.metric6 DashboardView.metric7 DashboardView.metric8 DashboardView.metric9 DashboardView.summary",
		},
		{
			name:     "SwiftDataModel",
			sources:  map[string]string{"TodoRowView.swift": fixtureSwiftDataModel},
			target:   "TodoRowView.swift",
			replaced: "TodoItem.displayTitle TodoRowView.body",
		},
		{
			name:     "AccessControlModifiers",
			sources:  map[string]string{"PublicView.swift": fixtureAccessControl},
			target:   "PublicView.swift",
			replaced: "PublicView.body PublicView.fileprivateProp PublicView.internalProp PublicView.privateProp PublicView.publicProp",
		},
		{
			name:     "ProtocolConformanceInExtension",
			sources:  map[string]string{"ConfigView.swift": fixtureProtocolExtension},
			target:   "ConfigView.swift",
			replaced: "ConfigView.body ConfigView.configuration",
		},
		{
			name:     "AvailabilityCheck",
			sources:  map[string]string{"AvailView.swift": fixtureAvailabilityCheck},
			target:   "AvailView.swift",
			replaced: "AvailView.body AvailView.styledText",
		},
		{
			name:     "MultipleNamedPreviews",
			sources:  map[string]string{"MultiPreviewTarget.swift": fixtureMultipleNamedPreviews},
			target:   "MultiPreviewTarget.swift",
			replaced: "MultiPreviewTarget.body MultiPreviewTarget.styledLabel",
		},
		{
			name:     "ViewBuilderProperties",
			sources:  map[string]string{"BuilderFuncView.swift": fixtureViewBuilderFunc},
			target:   "BuilderFuncView.swift",
			replaced: "BuilderFuncView.body BuilderFuncView.footer BuilderFuncView.header",
		},
		{
			name:     "PrivateSomeViewComputedProperty",
			sources:  map[string]string{"PrivateSomeViewTest.swift": fixturePrivateSomeView},
			target:   "PrivateSomeViewTest.swift",
			replaced: "PrivateSomeViewTest.body PrivateSomeViewTest.content PrivateSomeViewTest.header",
		},
		{
			name:     "PrivateViewBuilderSomeView",
			sources:  map[string]string{"PrivateViewBuilderTest.swift": fixturePrivateViewBuilderSomeView},
			target:   "PrivateViewBuilderTest.swift",
			replaced: "PrivateViewBuilderTest.body PrivateViewBuilderTest.conditionalContent",
		},
	})
}
