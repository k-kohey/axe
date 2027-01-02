package preview

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/codegen"
)

const (
	compileTestTarget     = "arm64-apple-ios17.0-simulator"
	compileTestModuleName = "TestModule"

	// For one run of the compiler. It only ends a run that hangs: the first ones on a fresh CI
	// runner load SwiftUI without any cache and at the same time, which took more than a minute.
	compileTestTimeout = 5 * time.Minute
)

// --- Test helpers ---

// thunkCase is a target file, with the files it depends on, whose thunks have to compile.
type thunkCase struct {
	name    string
	dir     string            // folder of the sources when the thunks are generated
	sources map[string]string // by file name
	target  string
	// Every member that the thunks replace, as sorted "Type.selector", or "selector" at the top
	// level. A thunk without
	// replacements compiles too, but takes hot reload away.
	replaced string
	shows    string // part of the one #Preview in the main thunk
}

// testThunks compiles the sources of all cases into one module, because building a module takes
// most of the time of a case. File and type names have to be unique among the cases.
func testThunks(t *testing.T, cases []thunkCase) {
	t.Helper()
	t.Parallel()
	all := make(map[string]string)
	for _, c := range cases {
		for name, source := range c.sources {
			if _, ok := all[name]; ok {
				t.Fatalf("%s: another case has a file with the name %s", c.name, name)
			}
			all[name] = source
		}
	}
	module := buildSources(t, all)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			module.test(t, c)
		})
	}
}

// fixtureModule is a compiled module that thunks can refer to.
type fixtureModule struct {
	dir     string // of the .swiftmodule
	sources string // the folder of the sources that it was built from
	index   *analysis.IndexStoreCache
}

func buildSources(t *testing.T, sources map[string]string) fixtureModule {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for name, source := range sources {
		paths = append(paths, writeFixtureFile(t, dir, name, stripPreviewBlocks(source)))
	}
	moduleDir, index := buildFixtureModule(t, paths, compileTestModuleName, simulatorSDKPath(t))
	return fixtureModule{dir: moduleDir, sources: dir, index: index}
}

func (m fixtureModule) test(t *testing.T, c thunkCase) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), c.dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	index := make(map[string]*pb.IndexFileData)
	for name, source := range c.sources {
		path := writeFixtureFile(t, dir, name, source)
		if data := m.index.FileData(filepath.Join(m.sources, name)); data != nil {
			index[path] = data
		}
	}
	cache := analysis.NewIndexStoreCache(index, map[string][]string{})

	var files []analysis.FileThunkData
	for _, name := range slices.Sorted(maps.Keys(c.sources)) {
		parse := analysis.DependencyFile
		if name == c.target {
			parse = analysis.SourceFile
		}
		file, err := parse(filepath.Join(dir, name), cache, "")
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	paths := generateTestThunks(t, files, filepath.Join(t.TempDir(), "thunk"), filepath.Join(dir, c.target))

	if out, err := typecheckThunks(t, paths, m.dir); err != nil {
		t.Errorf("thunks do not compile: %v\n%s\n%s", err, out, readAll(t, paths))
	}
	if got := replacedMembers(t, paths); got != c.replaced {
		t.Errorf("replaced members:\n got %s\nwant %s", got, c.replaced)
	}
	main := readAll(t, slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !strings.HasSuffix(p, "__main.swift") }))
	if strings.Count(main, "#Preview") != 1 || !strings.Contains(main, c.shows) {
		t.Errorf("the main thunk has to show one #Preview with %q:\n%s", c.shows, main)
	}
}

var replacementPattern = regexp.MustCompile(`(?m)^extension (\S+ )|^(}$)|@_dynamicReplacement\(for: (.+?)\) (?:.* )?private (?:var |func |subscript[(<])`)

// replacedMembers lists the members that the per-file thunks replace. Only extensions of the thunks
// may end with a brace at the start of a line.
func replacedMembers(t *testing.T, thunkPaths []string) string {
	t.Helper()
	var members []string
	for _, path := range thunkPaths {
		if !isPerFileThunk(path) {
			continue
		}
		typeName := ""
		for _, match := range replacementPattern.FindAllStringSubmatch(readAll(t, []string{path}), -1) {
			switch {
			case match[1] != "":
				typeName = strings.TrimSpace(match[1]) + "."
			case match[2] != "":
				typeName = ""
			default:
				members = append(members, typeName+match[3])
			}
		}
	}
	slices.Sort(members)
	return strings.Join(members, " ")
}

func readAll(t *testing.T, paths []string) string {
	t.Helper()
	var all strings.Builder
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(data)
	}
	return all.String()
}

var sdkPath = sync.OnceValues(func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xcrun", "--sdk", "iphonesimulator", "--show-sdk-path").Output()
	return strings.TrimSpace(string(out)), err
})

// simulatorSDKPath returns the iOS simulator SDK path via xcrun.
// Skips the test if Xcode is not available.
func simulatorSDKPath(t *testing.T) string {
	t.Helper()
	path, err := sdkPath()
	if err != nil {
		t.Skipf("Xcode not available: %v", err)
	}
	return path
}

// writeFixtureFile writes Swift source to a file and returns its path.
func writeFixtureFile(t *testing.T, dir, fileName, source string) string {
	t.Helper()
	p := filepath.Join(dir, fileName)
	if err := os.WriteFile(p, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// buildFixtureModule compiles Swift sources into a .swiftmodule with an index store.
// Returns the module directory and an IndexStoreCache loaded from the built index store.
func buildFixtureModule(t *testing.T, srcFiles []string, moduleName, sdk string) (string, *analysis.IndexStoreCache) {
	t.Helper()
	return buildFixtureModuleFor(t, srcFiles, moduleName, sdk, compileTestTarget)
}

func buildFixtureModuleFor(t *testing.T, srcFiles []string, moduleName, sdk, target string, flags ...string) (string, *analysis.IndexStoreCache) {
	t.Helper()
	outDir := t.TempDir()
	indexStorePath := filepath.Join(outDir, "index-store")

	swiftCtx, swiftCancel := context.WithTimeout(context.Background(), compileTestTimeout)
	defer swiftCancel()

	args := []string{
		"xcrun", "swiftc",
		"-emit-module",
		"-emit-module-path", filepath.Join(outDir, moduleName+".swiftmodule"),
		"-module-name", moduleName,
		"-parse-as-library",
		"-sdk", sdk,
		"-target", target,
		"-enable-testing",
		"-Xfrontend", "-enable-implicit-dynamic",
		"-Xfrontend", "-enable-private-imports",
		"-index-store-path", indexStorePath,
	}
	args = append(args, flags...)
	args = append(args, srcFiles...)

	cmd := exec.CommandContext(swiftCtx, args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building fixture module: %v\n%s", err, out)
	}

	// Load Index Store cache for source file parsing.
	// Use the first source file's directory as source root.
	// Separate context: LoadIndexStore may block while ensureIndexReader
	// builds axe-index-reader from source on first run (CI), taking 2+ minutes.
	indexCtx, indexCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer indexCancel()
	sourceRoot := filepath.Dir(srcFiles[0])
	cache, cacheErr := analysis.LoadIndexStore(indexCtx, indexStorePath, analysis.IndexStoreScope{SourceRoot: sourceRoot})
	if cacheErr != nil {
		t.Fatalf("loading index store: %v", cacheErr)
	}

	return outDir, cache
}

// typecheckThunks runs swiftc -typecheck on the generated thunks against fixture modules.
func typecheckThunks(t *testing.T, thunkPaths []string, moduleDirs ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), compileTestTimeout)
	defer cancel()
	args := []string{
		"swiftc",
		"-typecheck",
		"-sdk", simulatorSDKPath(t),
		"-target", compileTestTarget,
		"-enable-testing",
		"-module-name", compileTestModuleName + "_PreviewReplacement_Test_0",
		"-parse-as-library",
		"-Xfrontend", "-disable-previous-implementation-calls-in-dynamic-replacements",
		"-Xfrontend", "-enable-private-imports",
	}
	for _, dir := range moduleDirs {
		args = append(args, "-I", dir)
	}
	return exec.CommandContext(ctx, "xcrun", append(args, thunkPaths...)...).CombinedOutput()
}

// generateTestThunks generates the thunks of a target file. A fixture that is not about
// its #Preview may leave it out; an empty one is added because a thunk needs one.
func generateTestThunks(t *testing.T, files []analysis.FileThunkData, thunkDir, targetPath string) []string {
	t.Helper()
	src, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "#Preview") {
		src = append(src, "\n#Preview { EmptyView() }\n"...)
		if err := os.WriteFile(targetPath, src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	thunkPaths, err := codegen.GenerateThunks(files, compileTestModuleName, thunkDir, "", targetPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	return thunkPaths
}

// isPerFileThunk reports whether path is neither the main thunk nor the preview support.
func isPerFileThunk(path string) bool {
	return !strings.HasPrefix(filepath.Base(path), "thunk_0__")
}

// stripPreviewBlocks removes #Preview { ... } blocks from Swift source.
// Used to build fixture modules without preview macros that may require
// a newer SDK or macro plugin. Only used in tests; relies on well-formed
// fixtures with balanced braces.
func stripPreviewBlocks(src string) string {
	lines := strings.Split(src, "\n")
	var result []string
	inPreview := false
	braceDepth := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inPreview && strings.HasPrefix(trimmed, "#Preview") {
			inPreview = true
			braceDepth = strings.Count(line, "{") - strings.Count(line, "}")
			if braceDepth <= 0 {
				inPreview = false
			}
			continue
		}
		if inPreview {
			braceDepth += strings.Count(line, "{") - strings.Count(line, "}")
			if braceDepth <= 0 {
				inPreview = false
			}
			continue
		}
		result = append(result, line)
	}
	return strings.Join(result, "\n")
}

// --- Fixture Swift sources ---
//
// Minimal, self-contained Swift files that exercise different
// thunk template code paths. #Preview blocks are stripped before
// module build (swiftc -emit-module) but retained for axe-parser
// parsing and thunk generation.

// Case 1 & 11: body-only View, no #Preview.
// Verifies basic @_dynamicReplacement and empty axe_preview_refresh.
const fixtureSimpleView = `import SwiftUI

struct SimpleView: View {
    var body: some View {
        Text("Hello")
    }
}
`

// Case 2: multiple computed properties in one type.
const fixtureMultipleProperties = `import SwiftUI

struct FooView: View {
    var backgroundColor: Color {
        Color.blue
    }
    var body: some View {
        Text("Hello")
            .background(backgroundColor)
    }
}
`

// Case 3: method with parameters.
// Verifies @_dynamicReplacement(for: selector) + signature match.
const fixtureWithMethod = `import SwiftUI

struct GreetView: View {
    var body: some View {
        Text(greet(name: "World"))
    }

    func greet(name: String) -> String {
        "Hello, \(name)"
    }
}
`

// Case 4: nested type (Outer.Inner).
// Verifies extension OuterView.InnerView {} is valid Swift.
const fixtureNestedType = `import SwiftUI

struct OuterView: View {
    struct InnerView: View {
        var body: some View {
            Text("Inner")
        }
    }
    var body: some View {
        InnerView()
    }
}
`

// Case 5: simple #Preview block.
// Verifies _AxePreviewWrapper + import struct generation.
const fixtureWithPreview = `import SwiftUI

struct PreviewableView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    PreviewableView()
}
`

// Case 6: @Previewable @State in #Preview.
// Verifies wrapper struct property generation.
const fixturePreviewableState = `import SwiftUI

struct StatefulView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    @Previewable @State var text = "Hello"
    StatefulView()
}
`

// Case 7: @Previewable @State passed as a binding.
const fixturePreviewableBinding = `import SwiftUI

struct BindingView: View {
    @Binding var isOn: Bool
    var body: some View {
        Toggle("Toggle", isOn: $isOn)
    }
}

#Preview {
    @Previewable @State var isOn = true
    BindingView(isOn: $isOn)
}
`

// Case 8: external import (MapKit).
// Verifies extra imports are propagated to the thunk.
const fixtureExternalImport = `import SwiftUI
import MapKit

struct MapView: View {
    var body: some View {
        Map()
    }
}
`

// Case 9 (parent): multi-file combined thunk.
const fixtureParentView = `import SwiftUI

struct ParentView: View {
    var body: some View {
        ChildView()
    }
}

#Preview {
    ParentView()
}
`

// Case 9 (child): dependency file for multi-file test.
const fixtureChildView = `import SwiftUI

struct ChildView: View {
    var body: some View {
        Text("Child")
    }
}
`

// Case 9b: 3-file combined thunk.
// Verifies multiple @_private imports and merged extensions.
const fixtureListView = `import SwiftUI

struct ListView: View {
    var body: some View {
        VStack {
            HeaderView()
            RowView()
        }
    }
}

#Preview {
    ListView()
}
`

const fixtureHeaderView = `import SwiftUI

struct HeaderView: View {
    var title: String { "Header" }
    var body: some View {
        Text(title)
    }
}
`

const fixtureRowView = `import SwiftUI

struct RowView: View {
    var body: some View {
        Text("Row")
    }
}
`

// Case 9c: dependency with method.
// Verifies @_dynamicReplacement for methods across files.
const fixtureCallerView = `import SwiftUI

struct CallerView: View {
    var body: some View {
        Text(HelperView().format(value: 42))
    }
}

#Preview {
    CallerView()
}
`

const fixtureHelperWithMethod = `import SwiftUI

struct HelperView: View {
    var body: some View {
        Text("Helper")
    }

    func format(value: Int) -> String {
        "Value: \(value)"
    }
}
`

// Case 9d: dependency with external import.
// Verifies extra imports are merged from all files.
const fixtureMainView = `import SwiftUI

struct MainView: View {
    var body: some View {
        VStack {
            MapDetailView()
        }
    }
}

#Preview {
    MainView()
}
`

const fixtureMapDetailView = `import SwiftUI
import MapKit

struct MapDetailView: View {
    var body: some View {
        Map()
    }
}
`

// Case 9e: non-View dependency across files.
// Verifies import struct is only generated for target View types,
// not for helper types in dependency files.
const fixtureDisplayView = `import SwiftUI

struct DisplayView: View {
    var body: some View {
        Text(Formatter().formatted)
    }
}

#Preview {
    DisplayView()
}
`

const fixtureFormatter = `import SwiftUI

struct Formatter {
    var formatted: String {
        "formatted"
    }
}
`

// Case A: method with no parameters.
// Verifies @_dynamicReplacement(for: refresh()) selector matching.
const fixtureMethodNoParams = `import SwiftUI

struct RefreshView: View {
    var body: some View {
        Text("Hello")
    }

    func refresh() {
        print("refreshing")
    }
}
`

// Case A': method with underscore labels.
// Verifies @_dynamicReplacement(for: add(_:_:)) selector matching.
const fixtureMethodUnderscoreLabel = `import SwiftUI

struct CalcView: View {
    var body: some View {
        Text("Calc")
    }

    func add(_ a: Int, _ b: Int) -> Int {
        a + b
    }
}
`

// Case B: multiple views in one file with #Preview.
// Verifies import struct for both types and preview wrapper resolution.
const fixtureMultipleViewsWithPreview = `import SwiftUI

struct AlphaView: View {
    var body: some View {
        TextField("", text: .constant(""))
    }
}

struct BetaView: View {
    var body: some View {
        SecureField("", text: .constant(""))
    }
}

#Preview {
    AlphaView()
}
`

// Case C: multiple @Previewable declarations.
// Verifies wrapper struct with multiple properties compiles.
const fixtureMultiplePreviewables = `import SwiftUI

struct MultiPropView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    @Previewable @State var name = "World"
    @Previewable @State var count = 42
    MultiPropView()
}
`

// Case D: path with special characters.
// The source itself is normal; the test writes it to a directory
// with quotes and backslashes to verify escapeSwiftString produces
// valid Swift string literals at compile time.
const fixturePathEscaping = `import SwiftUI

struct EscapeView: View {
    var body: some View {
        Text("Hello")
    }
}

#Preview {
    EscapeView()
}
`

// Case 10: non-View type alongside a View.
// Verifies import struct is only generated for View-conforming types.
const fixtureNonViewType = `import SwiftUI

struct DataHelper {
    var formatted: String {
        "formatted"
    }
}

struct DataView: View {
    var body: some View {
        Text("Data")
    }
}

#Preview {
    DataView()
}
`

// Private type collision fixtures.
// Two files define the same private struct name. With per-file thunks,
// each file only imports its own @_private scope, so there is no collision.
const fixtureCollisionFileA = `import SwiftUI

private struct DataFormatter {
    var text: String { "formatted A" }
}

struct CollisionViewA: View {
    var body: some View {
        Text(DataFormatter().text)
    }
}
`

const fixtureCollisionFileB = `import SwiftUI

private struct DataFormatter {
    var text: String { "formatted B" }
}

struct CollisionViewB: View {
    var body: some View {
        Text(DataFormatter().text)
    }
}
`

// Case G: delegate method in protocol conformance extension.
// Verifies that a method declared in an extension (for protocol conformance)
// is correctly generated as a @_dynamicReplacement func (not var).
// Bug: if the method is mis-identified as a property, the parameter "error"
// disappears from scope, and Swift 6 confuses bare "error" with the #error macro.
const fixtureDelegateProtocol = `import Foundation

protocol ErrorHandler {
    func handleError(error: any Error)
}
`

const fixtureDelegateView = `import SwiftUI

enum AppError: Error, Equatable {
    case notFound
}

class DelegateViewModel: ObservableObject {
    // Stored property with the same name as the delegate method.
    // The Index Store lists a getter for it, although it is not computed.
    var handleError: ((any Error) -> Void)? = nil
}

extension DelegateViewModel: ErrorHandler {
    func handleError(error: any Error) {
        if case AppError.notFound = error {
            print("not found")
        }
    }
}

struct DelegateView: View {
    @StateObject var vm = DelegateViewModel()
    var body: some View {
        Text("Hello")
    }
}
`

// Case F: catch block enum case pattern matching.
const fixtureErrorCatchPattern = `import SwiftUI

enum DataError: Error {
    case notFound
    case permissionDenied
}

struct CatchPatternView: View {
    var body: some View {
        Text("Hello")
    }

    func loadData() throws -> String {
        do {
            throw DataError.notFound
        } catch DataError.notFound {
            return "Not Found"
        } catch DataError.permissionDenied {
            return "Permission Denied"
        }
    }
}
`

// Case F2: "if case" pattern matching on Error existential.
// "if case SomeEnum.case = error" is the idiomatic way to match
// errors in Swift without a custom ~= operator.
const fixtureErrorIfCasePattern = `import SwiftUI

enum IfCaseAppError: Error {
    case networkFailure
    case timeout
}

struct IfCaseErrorView: View {
    var body: some View {
        Text("Hello")
    }

    func describeError(error: Error) -> String {
        if case IfCaseAppError.networkFailure = error {
            return "Network Failure"
        } else if case IfCaseAppError.timeout = error {
            return "Timeout"
        }
        return "Unknown"
    }
}
`

// Case F3: switch pattern matching on Error existential.
const fixtureErrorSwitchPattern = `import SwiftUI

enum FetchError: Error {
    case badURL
    case unauthorized
    case serverError
}

struct SwitchErrorView: View {
    var body: some View {
        Text("Hello")
    }

    func errorMessage(for error: Error) -> String {
        switch error {
        case FetchError.badURL:
            return "Bad URL"
        case FetchError.unauthorized:
            return "Unauthorized"
        case FetchError.serverError:
            return "Server Error"
        default:
            return "Unknown"
        }
    }
}
`

// Case F4: Equatable ~= with same-type operands (standard library ~=).
// When both sides are the same Equatable type, the standard ~= applies.
const fixtureEquatablePatternMatching = `import SwiftUI

enum Status: Equatable {
    case active
    case inactive
}

struct StatusView: View {
    var body: some View {
        Text("Hello")
    }

    func isActive(status: Status) -> Bool {
        Status.active ~= status
    }
}
`

// Case F5: explicit ~= with the implicit catch block "error" variable.
// Reproduces the reported pattern: if (myError ~= error) {}
// where error is the implicit catch variable.
const fixtureExplicitTildeEqWithImplicitError = `import SwiftUI

enum MyError: Error, Equatable {
    case notFound
    case unauthorized
}

func ~= (pattern: MyError, value: Error) -> Bool {
    guard let value = value as? MyError else { return false }
    return pattern == value
}

struct TildeEqView: View {
    var body: some View {
        Text("Hello")
    }

    func doWork() -> String {
        do {
            throw MyError.notFound
        } catch {
            if (MyError.notFound ~= error) {
                return "Not Found"
            }
        }
        return "OK"
    }
}
`

// Case F6: cross-file error catch pattern matching.
// Error type is defined in a separate file from the View.
const fixtureErrorTypesCrossFile = `import Foundation

enum NetworkError: Error {
    case connectionLost
    case timeout
}
`

const fixtureCrossFileErrorView = `import SwiftUI

struct CrossFileErrorView: View {
    var body: some View {
        Text("Hello")
    }

    func describeError(error: Error) -> String {
        switch error {
        case NetworkError.connectionLost:
            return "Connection Lost"
        case NetworkError.timeout:
            return "Timeout"
        default:
            return "Error"
        }
    }
}

#Preview {
    CrossFileErrorView()
}
`

// Case E: #Preview referencing a private type.
// The main thunk uses @_private(sourceFile:) import for the target file,
// so private types defined in that file are visible in the preview wrapper.
const fixturePreviewWithPrivateType = `import SwiftUI

private struct PrivateContent: View {
    var body: some View {
        Text("Private")
    }
}

struct WrapperView: View {
    var body: some View {
        PrivateContent()
    }
}

#Preview {
    PrivateContent()
}
`

// --- Test ---

// TestThunkCompilation verifies that thunks generated by codegen.GenerateThunks
// pass swiftc -typecheck against a fixture module.
// This is a compilation integration test (category A in the design doc):
// it catches template bugs (syntax errors, selector mismatches, missing
// imports) that string-matching tests cannot detect.
func TestThunks(t *testing.T) {
	testThunks(t, []thunkCase{
		{
			name:     "SimpleView_NoPreview",
			sources:  map[string]string{"SimpleView.swift": fixtureSimpleView},
			target:   "SimpleView.swift",
			replaced: "SimpleView.body",
		},
		{
			name:     "MultipleProperties",
			sources:  map[string]string{"FooView.swift": fixtureMultipleProperties},
			target:   "FooView.swift",
			replaced: "FooView.backgroundColor FooView.body",
		},
		{
			name:     "WithMethod",
			sources:  map[string]string{"GreetView.swift": fixtureWithMethod},
			target:   "GreetView.swift",
			replaced: "GreetView.body GreetView.greet(name:)",
		},
		{
			name:     "NestedType",
			sources:  map[string]string{"OuterView.swift": fixtureNestedType},
			target:   "OuterView.swift",
			replaced: "OuterView.InnerView.body OuterView.body",
		},
		{
			name:     "WithPreview",
			sources:  map[string]string{"PreviewableView.swift": fixtureWithPreview},
			target:   "PreviewableView.swift",
			replaced: "PreviewableView.body",
		},
		{
			name:     "PreviewableState",
			sources:  map[string]string{"StatefulView.swift": fixturePreviewableState},
			target:   "StatefulView.swift",
			replaced: "StatefulView.body",
		},
		{
			name:     "PreviewableBinding",
			sources:  map[string]string{"BindingView.swift": fixturePreviewableBinding},
			target:   "BindingView.swift",
			replaced: "BindingView.body",
		},
		{
			name:     "ExternalImport",
			sources:  map[string]string{"MapView.swift": fixtureExternalImport},
			target:   "MapView.swift",
			replaced: "MapView.body",
		},
		{
			name: "MultiFile",
			sources: map[string]string{
				"ParentView.swift": fixtureParentView,
				"ChildView.swift":  fixtureChildView,
			},
			target:   "ParentView.swift",
			replaced: "ChildView.body ParentView.body",
		},
		{
			name: "MultiFile_ThreeFiles",
			sources: map[string]string{
				"ListView.swift":   fixtureListView,
				"HeaderView.swift": fixtureHeaderView,
				"RowView.swift":    fixtureRowView,
			},
			target:   "ListView.swift",
			replaced: "HeaderView.body HeaderView.title ListView.body RowView.body",
		},
		{
			name: "MultiFile_DepWithMethod",
			sources: map[string]string{
				"CallerView.swift": fixtureCallerView,
				"HelperView.swift": fixtureHelperWithMethod,
			},
			target:   "CallerView.swift",
			replaced: "CallerView.body HelperView.body HelperView.format(value:)",
		},
		{
			name: "MultiFile_DepWithExternalImport",
			sources: map[string]string{
				"MainView.swift":      fixtureMainView,
				"MapDetailView.swift": fixtureMapDetailView,
			},
			target:   "MainView.swift",
			replaced: "MainView.body MapDetailView.body",
		},
		{
			name: "MultiFile_NonViewDep",
			sources: map[string]string{
				"DisplayView.swift": fixtureDisplayView,
				"Formatter.swift":   fixtureFormatter,
			},
			target:   "DisplayView.swift",
			replaced: "DisplayView.body Formatter.formatted",
		},
		{
			name:     "MethodNoParams",
			sources:  map[string]string{"RefreshView.swift": fixtureMethodNoParams},
			target:   "RefreshView.swift",
			replaced: "RefreshView.body RefreshView.refresh()",
		},
		{
			name:     "MethodUnderscoreLabel",
			sources:  map[string]string{"CalcView.swift": fixtureMethodUnderscoreLabel},
			target:   "CalcView.swift",
			replaced: "CalcView.add(_:_:) CalcView.body",
		},
		{
			name:     "MultipleViewsWithPreview",
			sources:  map[string]string{"Views.swift": fixtureMultipleViewsWithPreview},
			target:   "Views.swift",
			replaced: "AlphaView.body BetaView.body",
		},
		{
			name:     "MultiplePreviewables",
			sources:  map[string]string{"MultiPropView.swift": fixtureMultiplePreviewables},
			target:   "MultiPropView.swift",
			replaced: "MultiPropView.body",
		},
		{
			name:     "NonViewType",
			sources:  map[string]string{"DataView.swift": fixtureNonViewType},
			target:   "DataView.swift",
			replaced: "DataHelper.formatted DataView.body",
		},
		{
			name: "PrivateTypeCollision",
			sources: map[string]string{
				"CollisionViewA.swift": fixtureCollisionFileA,
				"CollisionViewB.swift": fixtureCollisionFileB,
			},
			target:   "CollisionViewA.swift",
			replaced: "CollisionViewA.body CollisionViewB.body DataFormatter.text DataFormatter.text",
		},
		{
			name:     "PreviewWithPrivateType",
			sources:  map[string]string{"WrapperView.swift": fixturePreviewWithPrivateType},
			target:   "WrapperView.swift",
			replaced: "PrivateContent.body WrapperView.body",
		},
		{
			name: "DelegateMethodInExtension",
			sources: map[string]string{
				"ErrorHandler.swift": fixtureDelegateProtocol,
				"DelegateView.swift": fixtureDelegateView,
			},
			target:   "DelegateView.swift",
			replaced: "DelegateView.body DelegateViewModel.handleError(error:)",
		},
		{
			name:     "ErrorCatchPattern",
			sources:  map[string]string{"CatchPatternView.swift": fixtureErrorCatchPattern},
			target:   "CatchPatternView.swift",
			replaced: "CatchPatternView.body CatchPatternView.loadData()",
		},
		{
			name:     "ErrorIfCasePattern",
			sources:  map[string]string{"IfCaseErrorView.swift": fixtureErrorIfCasePattern},
			target:   "IfCaseErrorView.swift",
			replaced: "IfCaseErrorView.body IfCaseErrorView.describeError(error:)",
		},
		{
			name:     "ErrorSwitchPattern",
			sources:  map[string]string{"SwitchErrorView.swift": fixtureErrorSwitchPattern},
			target:   "SwitchErrorView.swift",
			replaced: "SwitchErrorView.body SwitchErrorView.errorMessage(for:)",
		},
		{
			name:     "EquatablePatternMatching",
			sources:  map[string]string{"StatusView.swift": fixtureEquatablePatternMatching},
			target:   "StatusView.swift",
			replaced: "StatusView.body StatusView.isActive(status:)",
		},
		{
			name: "CrossFileErrorPattern",
			sources: map[string]string{
				"ErrorTypes.swift":         fixtureErrorTypesCrossFile,
				"CrossFileErrorView.swift": fixtureCrossFileErrorView,
			},
			target:   "CrossFileErrorView.swift",
			replaced: "CrossFileErrorView.body CrossFileErrorView.describeError(error:)",
		},
		{
			name:     "ExplicitTildeEqWithImplicitError",
			sources:  map[string]string{"TildeEqView.swift": fixtureExplicitTildeEqWithImplicitError},
			target:   "TildeEqView.swift",
			replaced: "TildeEqView.body TildeEqView.doWork()",
		},
		{
			name:     "PathEscaping",
			dir:      `path with "quotes"`,
			sources:  map[string]string{`My\View.swift`: fixturePathEscaping},
			target:   `My\View.swift`,
			replaced: "EscapeView.body",
		},
	})
}
