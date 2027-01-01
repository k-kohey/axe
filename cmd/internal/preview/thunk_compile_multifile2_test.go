package preview

// Multi-file thunk generation edge cases — part 2.
//
// Deeper scenarios: import merging, stale cache, conditional compilation,
// same type extended in multiple files, transitive imports, etc.

import (
	"testing"
)

// ============================================================
// Multi2-1: Preview body references type from dependency's import
//
// Target imports SwiftUI only.
// Dependency imports MapKit.
// Preview body uses Map() from MapKit.
// The main thunk only includes target's imports → Map() is unknown.
// ============================================================

// Multi2-1: Preview body references type from dependency's import.
// Coverage moved to thunk_compile_regression_test.go (TestRegression_DepOnlyImport).

// ============================================================
// Multi2-2: Same type extended in multiple dependency files
//
// BaseView is defined in one file.
// ExtA.swift adds computed property "labelA" via extension.
// ExtB.swift adds computed property "labelB" via extension.
// Both extension files are dependencies.
// ============================================================

const fixtureMulti2MultiExtBase = `import SwiftUI

struct MultiExtView: View {
    var body: some View {
        VStack {
            Text(labelA)
            Text(labelB)
        }
    }
}

#Preview {
    MultiExtView()
}
`

const fixtureMulti2MultiExtA = `import SwiftUI

extension MultiExtView {
    var labelA: String {
        "Label A"
    }
}
`

const fixtureMulti2MultiExtB = `import SwiftUI

extension MultiExtView {
    var labelB: String {
        "Label B"
    }
}
`

// ============================================================
// Multi2-3: Dependency file with #Preview block
//
// Both target and dependency have #Preview blocks.
// Only the target's #Preview should be used.
// But stripping #Preview from the dependency may shift line numbers
// differently than expected.
// ============================================================

//nolint:gosec // G101 false positive: "DepPreview" is not a credential
const fixtureMulti2DepWithPreviewTarget = `import SwiftUI

struct DepPreviewHost: View {
    var body: some View {
        DepPreviewChild()
    }
}

#Preview {
    DepPreviewHost()
}
`

//nolint:gosec // G101 false positive
const fixtureMulti2DepWithPreviewDep = `import SwiftUI

struct DepPreviewChild: View {
    var title: String {
        "Child"
    }

    var body: some View {
        Text(title)
    }
}

#Preview {
    DepPreviewChild()
}
`

// ============================================================
// Multi2-4: Dependency with #Preview BEFORE computed properties
//
// The #Preview block appears in the MIDDLE of the dep file,
// BEFORE computed properties. Stripping shifts line numbers
// of all subsequent properties.
// ============================================================

const fixtureMulti2DepPreviewMidTarget = `import SwiftUI

struct MidPreviewHost: View {
    var body: some View {
        MidPreviewChild()
    }
}

#Preview {
    MidPreviewHost()
}
`

const fixtureMulti2DepPreviewMidDep = `import SwiftUI

struct MidPreviewChild: View {
    var body: some View {
        VStack {
            Text(topLabel)
            Text(bottomLabel)
        }
    }
}

#Preview {
    MidPreviewChild()
}

extension MidPreviewChild {
    var topLabel: String {
        "Top"
    }

    var bottomLabel: String {
        "Bottom"
    }
}
`

// ============================================================
// Multi2-5: Dependency has conditional compilation changing members
//
// #if DEBUG adds extra computed properties.
// Index Store is built without DEBUG → members differ from parser.
// ============================================================

const fixtureMulti2ConditionalTarget = `import SwiftUI

struct ConditionalHost: View {
    var body: some View {
        ConditionalChild()
    }
}

#Preview {
    ConditionalHost()
}
`

const fixtureMulti2ConditionalDep = `import SwiftUI

struct ConditionalChild: View {
    var body: some View {
        VStack {
            Text(title)
            #if DEBUG
            Text(debugInfo)
            #endif
        }
    }

    var title: String {
        "Title"
    }

    #if DEBUG
    var debugInfo: String {
        "Debug Mode"
    }
    #endif
}
`

func TestThunks_MissingIndexStoreForDep(t *testing.T) {
	t.Parallel()
	const target = `import SwiftUI

struct MissingIndexHost: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    MissingIndexHost()
}
`
	const dependency = `import SwiftUI

struct MissingIndexDep {
    var info: String {
        "info"
    }
}
`
	module := buildSources(t, map[string]string{"MissingIndexHost.swift": target})
	module.test(t, thunkCase{
		sources:  map[string]string{"MissingIndexHost.swift": target, "MissingIndexDep.swift": dependency},
		target:   "MissingIndexHost.swift",
		replaced: "MissingIndexHost.body",
	})
}

// ============================================================
// Multi2-7: Dep file has very different line numbers after #Preview stripping
//
// Dep file has MULTIPLE #Preview blocks (e.g. 3) in the middle,
// causing a large line offset for subsequent properties.
// ============================================================

const fixtureMulti2ManyPreviewsTarget = `import SwiftUI

struct ManyPrevHost: View {
    var body: some View {
        ManyPrevChild()
    }
}

#Preview {
    ManyPrevHost()
}
`

const fixtureMulti2ManyPreviewsDep = `import SwiftUI

struct ManyPrevChild: View {
    var body: some View {
        Text(label)
    }
}

#Preview("A") {
    ManyPrevChild()
}

#Preview("B") {
    ManyPrevChild()
        .padding()
}

#Preview("C") {
    ManyPrevChild()
        .background(Color.blue)
}

extension ManyPrevChild {
    var label: String {
        "After many previews"
    }
}
`

// ============================================================
// Multi2-8: Two dep files extend same type with same property name
//
// ExtA adds `var badge: String` to SharedView.
// ExtB also adds `var badge: String` to SharedView.
// This is invalid Swift (duplicate declaration), but tests
// how the thunk generator handles it.
// ============================================================

const fixtureMulti2DupExtBase = `import SwiftUI

struct SharedView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    SharedView()
}
`

const fixtureMulti2DupExtA = `import SwiftUI

extension SharedView {
    var badgeA: String {
        "A"
    }
}
`

const fixtureMulti2DupExtB = `import SwiftUI

extension SharedView {
    var badgeB: String {
        "B"
    }
}
`

// ============================================================
// Multi2-9: Dep file has same property name as target's property
//
// Target: var title: String { "Target" }
// Dep:    var title: String { "Dep" }  (different type)
// Both get per-file thunks with __preview__title.
// Should be independent.
// ============================================================

const fixtureMulti2SamePropTarget = `import SwiftUI

struct SamePropHost: View {
    var title: String {
        "Host Title"
    }
    var body: some View {
        VStack {
            Text(title)
            SamePropChild()
        }
    }
}

#Preview {
    SamePropHost()
}
`

const fixtureMulti2SamePropDep = `import SwiftUI

struct SamePropChild: View {
    var title: String {
        "Child Title"
    }
    var body: some View {
        Text(title)
    }
}
`

// ============================================================
// Multi2-10: Target imports dependency's module-level type alias
//
// Dep defines typealias. Target uses it.
// ============================================================

const fixtureMulti2TypeAliasDep = `import SwiftUI

typealias StyledText = Text
`

const fixtureMulti2TypeAliasTarget = `import SwiftUI

struct TypeAliasHost: View {
    var label: StyledText {
        StyledText("Aliased")
    }
    var body: some View {
        label
    }
}

#Preview {
    TypeAliasHost()
}
`

func TestThunks_MultiFile2(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name: "SameTypeExtendedInMultipleFiles",
			sources: map[string]string{
				"MultiExtView.swift": fixtureMulti2MultiExtBase,
				"ExtA.swift":         fixtureMulti2MultiExtA,
				"ExtB.swift":         fixtureMulti2MultiExtB,
			},
			target:   "MultiExtView.swift",
			replaced: "MultiExtView.body MultiExtView.labelA MultiExtView.labelB",
		},
		{
			name: "DependencyAlsoHasPreview",
			sources: map[string]string{
				"DepPreviewHost.swift":  fixtureMulti2DepWithPreviewTarget,
				"DepPreviewChild.swift": fixtureMulti2DepWithPreviewDep,
			},
			target:   "DepPreviewHost.swift",
			replaced: "DepPreviewChild.body DepPreviewChild.title DepPreviewHost.body",
			shows:    "DepPreviewHost()",
		},
		{
			name: "DepPreviewBeforeExtensionProperties",
			sources: map[string]string{
				"MidPreviewHost.swift":  fixtureMulti2DepPreviewMidTarget,
				"MidPreviewChild.swift": fixtureMulti2DepPreviewMidDep,
			},
			target:   "MidPreviewHost.swift",
			replaced: "MidPreviewChild.body MidPreviewChild.bottomLabel MidPreviewChild.topLabel MidPreviewHost.body",
		},
		{
			// The module is built without DEBUG, so debugInfo does not exist in it, although the
			// parser sees it.
			name: "ConditionalCompilationMembers",
			sources: map[string]string{
				"ConditionalHost.swift":  fixtureMulti2ConditionalTarget,
				"ConditionalChild.swift": fixtureMulti2ConditionalDep,
			},
			target:   "ConditionalHost.swift",
			replaced: "ConditionalChild.body ConditionalChild.title ConditionalHost.body",
		},
		{
			name: "DepWithManyPreviewsBeforeExtension",
			sources: map[string]string{
				"ManyPrevHost.swift":  fixtureMulti2ManyPreviewsTarget,
				"ManyPrevChild.swift": fixtureMulti2ManyPreviewsDep,
			},
			target:   "ManyPrevHost.swift",
			replaced: "ManyPrevChild.body ManyPrevChild.label ManyPrevHost.body",
		},
		{
			name: "TwoExtFilesSameType",
			sources: map[string]string{
				"SharedView.swift":   fixtureMulti2DupExtBase,
				"SharedView+A.swift": fixtureMulti2DupExtA,
				"SharedView+B.swift": fixtureMulti2DupExtB,
			},
			target:   "SharedView.swift",
			replaced: "SharedView.badgeA SharedView.badgeB SharedView.body",
		},
		{
			name: "SamePropertyNameAcrossFiles",
			sources: map[string]string{
				"SamePropHost.swift":  fixtureMulti2SamePropTarget,
				"SamePropChild.swift": fixtureMulti2SamePropDep,
			},
			target:   "SamePropHost.swift",
			replaced: "SamePropChild.body SamePropChild.title SamePropHost.body SamePropHost.title",
		},
		{
			name: "TypeAliasInDependency",
			sources: map[string]string{
				"TypeAlias.swift":     fixtureMulti2TypeAliasDep,
				"TypeAliasHost.swift": fixtureMulti2TypeAliasTarget,
			},
			target:   "TypeAliasHost.swift",
			replaced: "TypeAliasHost.body TypeAliasHost.label",
		},
	})
}
