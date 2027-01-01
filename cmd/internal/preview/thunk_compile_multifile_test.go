package preview

// Multi-file thunk generation edge cases.
//
// These tests focus on scenarios where multiple source files interact
// in ways that may break thunk generation: name collisions across files,
// same basenames, cross-file extensions, etc.

import (
	"testing"
)

// ============================================================
// Multi 1: Same basename files from different directories
//
// Two dependency files both named "ItemView.swift" but in different dirs.
// @_private(sourceFile: "ItemView.swift") is identical for both.
// The per-file thunks may import the wrong file's private types.
// Also, the thunk filenames collide (thunk_0_ItemView.swift).
// ============================================================

// Multi 1: Same basename files from different directories — known bug.
// Fixtures and test moved to thunk_compile_known_bugs_test.go (TestKnownBug_SameBasenameDifferentDirs).

// ============================================================
// Multi 2: Same type name in different dependency files
//
// FileA.swift defines struct Helper with computed property.
// FileB.swift defines struct Helper with different computed property.
// Both are dependency files.
// ============================================================

const fixtureMultiSameTypeA = `import SwiftUI

struct Helper {
    var label: String {
        "Helper A"
    }
}

struct HelperViewA: View {
    var body: some View {
        Text(Helper().label)
    }
}
`

const fixtureMultiSameTypeB = `import SwiftUI

struct AnotherHelper {
    var label: String {
        "Another Helper"
    }
}

struct HelperViewB: View {
    var body: some View {
        Text(AnotherHelper().label)
    }
}
`

const fixtureMultiSameTypeTarget = `import SwiftUI

struct SameTypeHost: View {
    var body: some View {
        VStack {
            HelperViewA()
            HelperViewB()
        }
    }
}

#Preview {
    SameTypeHost()
}
`

// ============================================================
// Multi 3: Cross-file extension — dependency extends target's type
//
// Target file defines TargetView.
// Dependency file has extension TargetView { var extra: ... }
// The dependency's extension members should appear in the dep's thunk.
// ============================================================

const fixtureMultiCrossExtTarget = `import SwiftUI

struct ExtendedView: View {
    var body: some View {
        Text(subtitle)
    }
}

#Preview {
    ExtendedView()
}
`

const fixtureMultiCrossExtDep = `import SwiftUI

extension ExtendedView {
    var subtitle: String {
        "Subtitle from extension"
    }
}
`

// ============================================================
// Multi 4: Dependency has nested type with same short name as target's nested type
//
// Target: struct Host { struct Row: View { ... } }
// Dep:    struct Data { struct Row { var text: String { ... } } }
//
// Since members are mapped per file, this should be fine.
// But verify no cross-file name confusion happens.
// ============================================================

const fixtureMultiCrossNestTarget = `import SwiftUI

struct Host {
    struct Row: View {
        var body: some View {
            Text("Host.Row")
        }
    }
}

struct CrossNestHostView: View {
    var body: some View {
        Host.Row()
    }
}

#Preview {
    CrossNestHostView()
}
`

const fixtureMultiCrossNestDep = `import SwiftUI

struct DataGroup {
    struct Row {
        var text: String {
            "DataGroup.Row"
        }
    }
}

struct DataGroupView: View {
    var body: some View {
        Text(DataGroup.Row().text)
    }
}
`

// ============================================================
// Multi 6: Dependency file has no computed properties (stored only)
//
// The dependency has only stored properties — no thunk should be
// generated for it, or it should be an empty extension.
// ============================================================

const fixtureMultiStoredOnlyDep = `import SwiftUI

struct Config {
    let title: String
    let count: Int
}
`

const fixtureMultiStoredOnlyTarget = `import SwiftUI

struct StoredDepHost: View {
    var body: some View {
        let c = Config(title: "Hello", count: 5)
        Text("\(c.title): \(c.count)")
    }
}

#Preview {
    StoredDepHost()
}
`

// ============================================================
// Multi 7: Target file is extension-only (no struct declaration)
//
// Target file has only "extension SomeView { ... }" but no struct.
// SourceFile() requires at least one View with body → should error.
// ============================================================

// Multi 7: Target file is extension-only.
// Coverage moved to thunk_compile_regression_test.go (TestRegression_ExtensionOnlyTarget).

// ============================================================
// Multi 8: Two dependency files with same private type name
//
// FileA has `private struct Styles { ... }` and
// FileB has `private struct Styles { ... }`.
// Per-file thunks should isolate them.
// ============================================================

const fixtureMultiPrivateCollisionA = `import SwiftUI

private struct Styles {
    var primary: Color { .blue }
}

struct StyledViewA: View {
    var color: Color { Styles().primary }
    var body: some View {
        Text("A").foregroundColor(color)
    }
}
`

const fixtureMultiPrivateCollisionB = `import SwiftUI

private struct Styles {
    var primary: Color { .green }
}

struct StyledViewB: View {
    var color: Color { Styles().primary }
    var body: some View {
        Text("B").foregroundColor(color)
    }
}
`

const fixtureMultiPrivateCollisionTarget = `import SwiftUI

struct PrivCollisionHost: View {
    var body: some View {
        VStack {
            StyledViewA()
            StyledViewB()
        }
    }
}

#Preview {
    PrivCollisionHost()
}
`

// ============================================================
// Multi 9: Dependency uses a different module (import Foundation only)
//
// Some dependency files may not import SwiftUI at all.
// The Index Store would report a different module for them.
// ============================================================

const fixtureMultiNonSwiftUIDep = `import Foundation

struct DataFormatter {
    var formatted: String {
        "formatted"
    }
}
`

const fixtureMultiNonSwiftUITarget = `import SwiftUI

struct FormatterHost: View {
    var body: some View {
        Text(DataFormatter().formatted)
    }
}

#Preview {
    FormatterHost()
}
`

// ============================================================
// Multi 10: Dependency file has same short name nested type as target
//           AND target file also has same short name nested type
//
// Target: struct Screen { struct Header: View { ... } }
// Dep:    struct Panel  { struct Header: View { ... } }
//
// Per-file isolation means each file's qualifiedNames is independent.
// But if BOTH types end up in the SAME per-file thunk somehow
// (e.g., both defined in the target file), it would break.
// This test verifies the cross-file case is safe.
// ============================================================

const fixtureMultiCrossShortTarget = `import SwiftUI

struct Screen {
    struct Header: View {
        var body: some View {
            Text("Screen.Header")
        }
    }
}

struct CrossShortHost: View {
    var body: some View {
        VStack {
            Screen.Header()
            Panel.Header()
        }
    }
}

#Preview {
    CrossShortHost()
}
`

const fixtureMultiCrossShortDep = `import SwiftUI

struct Panel {
    struct Header: View {
        var body: some View {
            Text("Panel.Header")
        }
    }
}
`

// ============================================================
// Multi 11: Dependency chain (A -> B -> C)
//
// Target references B, B references C.
// All three files are dependencies.
// ============================================================

const fixtureChainA = `import SwiftUI

struct ChainHost: View {
    var body: some View {
        ChainB()
    }
}

#Preview {
    ChainHost()
}
`

const fixtureChainB = `import SwiftUI

struct ChainB: View {
    var label: String { "B" }
    var body: some View {
        VStack {
            Text(label)
            ChainC()
        }
    }
}
`

const fixtureChainC = `import SwiftUI

struct ChainC: View {
    var detail: String { "C" }
    var body: some View {
        Text(detail)
    }
}
`

func TestThunks_MultiFile(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name: "SameTypeNameInDeps",
			sources: map[string]string{
				"HelperA.swift":      fixtureMultiSameTypeA,
				"HelperB.swift":      fixtureMultiSameTypeB,
				"SameTypeHost.swift": fixtureMultiSameTypeTarget,
			},
			target:   "SameTypeHost.swift",
			replaced: "AnotherHelper.label Helper.label HelperViewA.body HelperViewB.body SameTypeHost.body",
		},
		{
			name: "CrossFileExtension",
			sources: map[string]string{
				"ExtendedView.swift":     fixtureMultiCrossExtTarget,
				"ExtendedView+Ext.swift": fixtureMultiCrossExtDep,
			},
			target:   "ExtendedView.swift",
			replaced: "ExtendedView.body ExtendedView.subtitle",
		},
		{
			name: "CrossFileNestedSameShortName",
			sources: map[string]string{
				"CrossNestHost.swift": fixtureMultiCrossNestTarget,
				"DataGroupView.swift": fixtureMultiCrossNestDep,
			},
			target:   "CrossNestHost.swift",
			replaced: "CrossNestHostView.body DataGroup.Row.text DataGroupView.body Host.Row.body",
		},
		{
			name: "ManyDependencies",
			sources: map[string]string{
				"CompA.swift": `import SwiftUI
struct CompA: View {
    var label: String { "A" }
    var body: some View { Text(label) }
}
`,
				"CompB.swift": `import SwiftUI
struct CompB: View {
    var label: String { "B" }
    var body: some View { Text(label) }
}
`,
				"CompC.swift": `import SwiftUI
struct CompC: View {
    var label: String { "C" }
    var body: some View { Text(label) }
}
`,
				"CompD.swift": `import SwiftUI
struct CompD: View {
    var label: String { "D" }
    var body: some View { Text(label) }
}
`,
				"CompE.swift": `import SwiftUI
struct CompE: View {
    var label: String { "E" }
    var body: some View { Text(label) }
}
`,
				"CompF.swift": `import SwiftUI
struct CompF: View {
    var label: String { "F" }
    var body: some View { Text(label) }
}
`,
				"CompG.swift": `import SwiftUI
struct CompG: View {
    var label: String { "G" }
    var body: some View { Text(label) }
}
`,
				"ManyDepsHost.swift": `import SwiftUI
struct ManyDepsHost: View {
    var body: some View {
        VStack {
            CompA()
            CompB()
            CompC()
            CompD()
            CompE()
            CompF()
            CompG()
        }
    }
}

#Preview {
    ManyDepsHost()
}
`,
			},
			target:   "ManyDepsHost.swift",
			replaced: "CompA.body CompA.label CompB.body CompB.label CompC.body CompC.label CompD.body CompD.label CompE.body CompE.label CompF.body CompF.label CompG.body CompG.label ManyDepsHost.body",
		},
		{
			name: "DepWithNoComputedProperties",
			sources: map[string]string{
				"Config.swift":        fixtureMultiStoredOnlyDep,
				"StoredDepHost.swift": fixtureMultiStoredOnlyTarget,
			},
			target:   "StoredDepHost.swift",
			replaced: "StoredDepHost.body",
		},
		{
			name: "PrivateTypeCollisionAcrossFiles",
			sources: map[string]string{
				"StyledViewA.swift":       fixtureMultiPrivateCollisionA,
				"StyledViewB.swift":       fixtureMultiPrivateCollisionB,
				"PrivCollisionHost.swift": fixtureMultiPrivateCollisionTarget,
			},
			target:   "PrivCollisionHost.swift",
			replaced: "PrivCollisionHost.body StyledViewA.body StyledViewA.color StyledViewB.body StyledViewB.color Styles.primary Styles.primary",
		},
		{
			name: "DepWithoutSwiftUIImport",
			sources: map[string]string{
				"DataFormatter.swift": fixtureMultiNonSwiftUIDep,
				"FormatterHost.swift": fixtureMultiNonSwiftUITarget,
			},
			target:   "FormatterHost.swift",
			replaced: "DataFormatter.formatted FormatterHost.body",
		},
		{
			name: "CrossFileShortNameNoCollision",
			sources: map[string]string{
				"CrossShortHost.swift": fixtureMultiCrossShortTarget,
				"PanelHeader.swift":    fixtureMultiCrossShortDep,
			},
			target:   "CrossShortHost.swift",
			replaced: "CrossShortHost.body Panel.Header.body Screen.Header.body",
		},
		{
			name: "DependencyChain",
			sources: map[string]string{
				"ChainHost.swift": fixtureChainA,
				"ChainB.swift":    fixtureChainB,
				"ChainC.swift":    fixtureChainC,
			},
			target:   "ChainHost.swift",
			replaced: "ChainB.body ChainB.label ChainC.body ChainC.detail ChainHost.body",
		},
	})
}
