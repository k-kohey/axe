package preview

// SwiftUI macro / property wrapper tests for thunk generation.
//
// SwiftUI relies heavily on macros (@Observable, @Previewable, @Entry)
// and property wrappers (@State, @Binding, @FocusState, @Environment).
// These tests verify that thunk generation handles them correctly.

import (
	"testing"
)

// ============================================================
// Macro 1: @FocusState in View
//
// @FocusState is a property wrapper. The View has a stored property
// with @FocusState, and the computed body uses $focusedField.
// ============================================================

const fixtureFocusState = `import SwiftUI

struct FocusView: View {
    enum Field {
        case username
        case password
    }

    @FocusState private var focusedField: Field?

    var body: some View {
        VStack {
            TextField("Username", text: .constant(""))
                .focused($focusedField, equals: .username)
            SecureField("Password", text: .constant(""))
                .focused($focusedField, equals: .password)
        }
    }
}

#Preview {
    FocusView()
}
`

// ============================================================
// Macro 2: @Observable (Swift 5.9 macro)
//
// @Observable generates conformance and storage transformation.
// The thunk must handle computed properties inside @Observable classes.
// ============================================================

const fixtureObservable = `import SwiftUI

@Observable
class UserModel {
    var name: String = "World"

    var greeting: String {
        "Hello, \(name)"
    }
}

struct ObservableView: View {
    var model = UserModel()
    var body: some View {
        Text(model.greeting)
    }
}

#Preview {
    ObservableView()
}
`

// ============================================================
// Macro 4: @Previewable @FocusState, declared over several lines
// ============================================================

const fixturePreviewableFocusState = `import SwiftUI

struct FocusFormView: View {
    enum Field {
        case email
    }

    var focused: FocusState<Field?>.Binding

    var body: some View {
        TextField("Email", text: .constant(""))
            .focused(focused, equals: .email)
    }
}

#Preview {
    @Previewable
    @FocusState
    var focused: FocusFormView.Field?
    FocusFormView(focused: $focused)
}
`

// ============================================================
// Macro 5: @Environment with custom key
//
// @Environment(\.customKey) requires the key to be defined.
// Using built-in keys like colorScheme for simplicity.
// ============================================================

const fixtureEnvironmentView = `import SwiftUI

struct ThemeView: View {
    @Environment(\.colorScheme) var colorScheme
    @Environment(\.dynamicTypeSize) var typeSize

    var themeDescription: String {
        colorScheme == .dark ? "dark" : "light"
    }

    var body: some View {
        Text(themeDescription)
    }
}

#Preview {
    ThemeView()
        .environment(\.colorScheme, .dark)
}
`

// ============================================================
// Macro 6: @Previewable @State with complex type
//
// @Previewable @State with array, dictionary, optional types.
// ============================================================

const fixturePreviewableComplexState = `import SwiftUI

struct ListContentView: View {
    var items: [String]
    var body: some View {
        ForEach(items, id: \.self) { item in
            Text(item)
        }
    }
}

#Preview {
    @Previewable @State var items = ["Apple", "Banana", "Cherry"]
    ListContentView(items: items)
}
`

// ============================================================
// Macro 7: several @Previewable @State in one preview
// ============================================================

const fixturePreviewableMultipleWrappers = `import SwiftUI

struct EditorView: View {
    @Binding var text: String
    var isEditing: Bool

    var body: some View {
        if isEditing {
            TextField("Edit", text: $text)
        } else {
            Text(text)
        }
    }
}

#Preview {
    @Previewable @State var editing = true
    @Previewable @State var content = "Hello"
    EditorView(text: $content, isEditing: editing)
}
`

// ============================================================
// Macro 8: @Observable class as @Previewable @State
//
// Using @Observable class inside @Previewable @State in preview.
// ============================================================

const fixturePreviewableObservable = `import SwiftUI

@Observable
class CounterModel {
    var count = 0
}

struct CounterContentView: View {
    var model: CounterModel
    var body: some View {
        Text("\(model.count)")
    }
}

#Preview {
    @Previewable @State var model = CounterModel()
    CounterContentView(model: model)
}
`

// ============================================================
// Macro 9: @AppStorage in View
//
// @AppStorage is a property wrapper backed by UserDefaults.
// ============================================================

const fixtureAppStorage = `import SwiftUI

struct SettingsContentView: View {
    @AppStorage("username") var username = "Guest"

    var displayName: String {
        username.isEmpty ? "Anonymous" : username
    }

    var body: some View {
        Text(displayName)
    }
}

#Preview {
    SettingsContentView()
}
`

// ============================================================
// Macro 10: @SceneStorage in View
// ============================================================

const fixtureSceneStorage = `import SwiftUI

struct RestorationView: View {
    @SceneStorage("selectedTab") var selectedTab = 0

    var tabLabel: String {
        "Tab \(selectedTab)"
    }

    var body: some View {
        Text(tabLabel)
    }
}

#Preview {
    RestorationView()
}
`

// ============================================================
// Macro 11: @MainActor annotated View
//
// @MainActor annotation may affect @_dynamicReplacement behavior.
// ============================================================

const fixtureMainActor = `import SwiftUI

@MainActor
struct MainActorView: View {
    var label: String {
        "MainActor"
    }

    var body: some View {
        Text(label)
    }
}

#Preview {
    MainActorView()
}
`

// ============================================================
// Macro 12: @MainActor annotated computed property
// ============================================================

const fixtureMainActorProperty = `import SwiftUI

struct ActorPropertyView: View {
    @MainActor
    var configuredLabel: String {
        "Configured"
    }

    var body: some View {
        Text(configuredLabel)
    }
}

#Preview {
    ActorPropertyView()
}
`

// ============================================================
// Macro 13: #Preview with no @Previewable but complex body
//
// Preview body with if/else, ForEach, etc.
// ============================================================

const fixturePreviewComplexBody = `import SwiftUI

struct SimpleItemView: View {
    let title: String
    var body: some View {
        Text(title)
    }
}

#Preview {
    VStack {
        ForEach(0..<5) { i in
            SimpleItemView(title: "Item \(i)")
        }
    }
    .padding()
}
`

func TestThunks_Macros(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "FocusState",
			sources:  map[string]string{"FocusView.swift": fixtureFocusState},
			target:   "FocusView.swift",
			replaced: "FocusView.body",
		},
		{
			name:     "Observable",
			sources:  map[string]string{"ObservableView.swift": fixtureObservable},
			target:   "ObservableView.swift",
			replaced: "ObservableView.body UserModel.greeting",
		},
		{
			name:     "PreviewableFocusState",
			sources:  map[string]string{"FocusFormView.swift": fixturePreviewableFocusState},
			target:   "FocusFormView.swift",
			replaced: "FocusFormView.body",
		},
		{
			name:     "EnvironmentProperties",
			sources:  map[string]string{"ThemeView.swift": fixtureEnvironmentView},
			target:   "ThemeView.swift",
			replaced: "ThemeView.body ThemeView.themeDescription",
		},
		{
			name:     "PreviewableComplexState",
			sources:  map[string]string{"ListContentView.swift": fixturePreviewableComplexState},
			target:   "ListContentView.swift",
			replaced: "ListContentView.body",
		},
		{
			name:     "PreviewableMultipleWrappers",
			sources:  map[string]string{"EditorView.swift": fixturePreviewableMultipleWrappers},
			target:   "EditorView.swift",
			replaced: "EditorView.body",
		},
		{
			name:     "PreviewableObservable",
			sources:  map[string]string{"CounterContentView.swift": fixturePreviewableObservable},
			target:   "CounterContentView.swift",
			replaced: "CounterContentView.body",
		},
		{
			name:     "AppStorage",
			sources:  map[string]string{"SettingsContentView.swift": fixtureAppStorage},
			target:   "SettingsContentView.swift",
			replaced: "SettingsContentView.body SettingsContentView.displayName",
		},
		{
			name:     "SceneStorage",
			sources:  map[string]string{"RestorationView.swift": fixtureSceneStorage},
			target:   "RestorationView.swift",
			replaced: "RestorationView.body RestorationView.tabLabel",
		},
		{
			name:     "MainActor",
			sources:  map[string]string{"MainActorView.swift": fixtureMainActor},
			target:   "MainActorView.swift",
			replaced: "MainActorView.body MainActorView.label",
		},
		{
			name:     "MainActorProperty",
			sources:  map[string]string{"ActorPropertyView.swift": fixtureMainActorProperty},
			target:   "ActorPropertyView.swift",
			replaced: "ActorPropertyView.body ActorPropertyView.configuredLabel",
		},
		{
			name:     "PreviewComplexBody",
			sources:  map[string]string{"SimpleItemView.swift": fixturePreviewComplexBody},
			target:   "SimpleItemView.swift",
			replaced: "SimpleItemView.body",
		},
	})
}
