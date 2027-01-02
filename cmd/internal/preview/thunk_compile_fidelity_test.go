package preview

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
)

// buildEditableFixture builds source into a module that thunks can be compiled against, and
// returns a job for it. The file at the returned path can be edited like in a watch session.
func buildEditableFixture(t *testing.T, source string, moduleFlags ...string) (thunkJob, string) {
	t.Helper()
	sdk := simulatorSDKPath(t)
	dir := t.TempDir()
	path := writeFixtureFile(t, dir, "FixtureView.swift", stripPreviewBlocks(source))
	index := filepath.Join(dir, "index")

	ctx, cancel := context.WithTimeout(context.Background(), compileTestTimeout)
	defer cancel()
	args := append([]string{
		"swiftc", "-emit-module", "-emit-module-path", filepath.Join(dir, compileTestModuleName+".swiftmodule"),
		"-module-name", compileTestModuleName, "-parse-as-library",
		"-sdk", sdk, "-target", compileTestTarget, "-enable-testing",
		"-Xfrontend", "-enable-implicit-dynamic", "-Xfrontend", "-enable-private-imports",
		"-index-store-path", index, path,
	}, moduleFlags...)
	if out, err := exec.CommandContext(ctx, "xcrun", args...).CombinedOutput(); err != nil {
		t.Fatalf("building fixture module: %v\n%s", err, out)
	}
	// Not ctx: the first use builds axe-index-reader, which can take minutes. Reading the store
	// has its own timeout.
	cache, err := analysis.LoadIndexStore(t.Context(), index, analysis.IndexStoreScope{SourceRoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, dir, "FixtureView.swift", source)
	analysis.ResetCache()

	return thunkJob{
		sourceFile: path,
		selector:   "0",
		cache:      cache,
		bs: &build.Settings{
			ModuleName:       compileTestModuleName,
			BuiltProductsDir: dir,
			DeploymentTarget: "17.0",
		},
		dirs: previewDirs{
			ProjectDirs: build.ProjectDirs{Build: filepath.Join(dir, "build")},
			Thunk:       filepath.Join(dir, "thunk"),
		},
		toolchain: defaultRunners().toolchain,
	}, path
}

const fixturePreview = "\n#Preview {\n    Text(\"p\")\n}\n"

// Valid declarations that a thunk has to repeat faithfully to compile. Each of them used to
// break the thunk, which took hot reload away from the whole preview.
const fidelityFixture = `import SwiftUI
#if os(iOS)
import MapKit
#endif

struct MainView: View {
    var body: some View { row(true) }
    @ViewBuilder func row(_ f: Bool) -> some View {
        if f { Text("a") } else { Image(systemName: "x") }
    }
    var region: MKCoordinateRegion { MKCoordinateRegion() }
    @available(
        iOS 18, *
    )
    var zoom: some View { Text("a").navigationTransition(.automatic) }
    @Sendable func load() async { }
    var ` + "`default`: String { \"x\" }" + `
    func ` + "`repeat`() -> Int { 1 }" + `
}

@available(iOS 18, *)
extension MainView {
    var zoomInExtension: some View { Text("a").navigationTransition(.automatic) }
}

@available(iOS 18, *)
struct NewView: View {
    var newTitle: some View { Text("a").navigationTransition(.automatic) }
    var body: some View { newTitle }
}

struct Counter {
    var n = 0
    mutating func increment() { n += 1 }
}

struct Card<Content: View>: View {
    let content: Content
    var body: some View { content }
}
extension Card where Content == Text {
    var boldContent: Text { content.bold() }
}
extension Card where Content == Image {
    var plainContent: Image { content }
}
extension Array where Element == Int {
    var total: Int { reduce(0, +) }
}
extension Color {
    var faded: Color { opacity(0.5) }
}
extension View {
    var framed: some View { padding() }
    func card(_ title: String) -> some View { overlay { Text(title) } }
}

struct Box<T> {
    let t: T
    func same(_ o: T) -> Bool where T: Equatable { t == o }
}

enum Kind {
    case a, b
    var title: String { switch self {
        case .a: "a"
        case .b: "b"
    } }
}

final class Model {
    @MainActor func deviceName() -> String { UIDevice.current.name }
    nonisolated func modelName() -> String { "a" }
}

actor Store {
    nonisolated var storeName: String { "a" }
    nonisolated func describe() -> String { "a" }
    func isolated() -> String { "a" }
}
nonisolated extension Store {
    var nameInExtension: String { "a" }
}
nonisolated struct Plain {
    var plainName: String { "a" }
}
`

func TestThunkRepeatsDeclarations(t *testing.T) {
	t.Parallel()
	want := []string{
		"row", "region", "zoom", "load", "`default`", "`repeat`", "zoomInExtension", "newTitle",
		"increment", "boldContent", "plainContent", "total", "faded", "framed", "card", "same", "title", "deviceName",
		"modelName", "storeName", "describe", "isolated", "nameInExtension", "plainName",
	}
	for _, version := range []string{"5", "6"} {
		t.Run("swift "+version, func(t *testing.T) {
			t.Parallel()
			job, _ := buildEditableFixture(t, fidelityFixture+fixturePreview, "-swift-version", version)
			job.bs.SwiftVersion = version
			target, err := job.resolveTarget(context.Background(), 0)
			if err != nil {
				t.Fatal(err)
			}
			replaced := memberNames(target.files[0])
			for _, name := range want {
				if !slices.Contains(replaced, name) {
					t.Errorf("%s is not replaced", name)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), compileTestTimeout)
			defer cancel()
			if _, err := job.compile(ctx, target.files); err != nil {
				t.Error(err)
			}
		})
	}
}

func memberNames(file analysis.FileThunkData) []string {
	var names []string
	for _, typ := range file.Types {
		for _, m := range typ.Members {
			names = append(names, m.Name)
		}
	}
	return names
}

// Bodies only parse the same way in the thunk when it is compiled with the module's flags.
func TestThunkUsesParsingFlagsOfModule(t *testing.T) {
	t.Parallel()
	flags := []string{"-D", "HOGE", "-enable-bare-slash-regex"}
	job, _ := buildEditableFixture(t, `import SwiftUI
struct S: View {
    #if HOGE
    let title = "a"
    #endif
    var body: some View {
        #if !HOGE
        missing
        #endif
        Text(title)
    }
    func hasDigit(_ s: String) -> Bool { s.contains(/[0-9]+/) }
}
`+fixturePreview, append([]string{"-swift-version", "5"}, flags...)...)
	job.bs.SwiftVersion = "5"
	job.bs.SwiftFlags = flags
	target, err := job.resolveTarget(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := job.compile(context.Background(), target.files); err != nil {
		t.Error(err)
	}
}

// A file whose only previewable content is #Preview has nothing to replace, but is previewable.
func TestThunkForFileWithOnlyPreview(t *testing.T) {
	t.Parallel()
	job, _ := buildEditableFixture(t, "import SwiftUI\nstruct Unrelated { let a = 1 }\n"+fixturePreview)
	target, err := job.resolveTarget(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := job.compile(context.Background(), target.files); err != nil {
		t.Error(err)
	}
}

// Runs the real compiler, because the exclusion depends on how it reports errors.
func TestCompileExcludingFailures(t *testing.T) {
	t.Parallel()
	const module = `import SwiftUI
struct S: View {
    var body: some View {
        Text(title)
    }
    var title: String {
        "a"
    }
    func count() -> Int {
        1
    }
    func size() -> Int {
        1
    }
}
` + fixturePreview
	job, path := buildEditableFixture(t, module)
	// Stand-ins for code that is valid in the module but not in a thunk: an error of the type
	// checker, and one that is only found once everything type-checks.
	edited := `import SwiftUI
struct S: View {
    var body: some View {
        Text(title)
    }
    var title: String {
        notInTheModule
    }
    func count() -> Int {
        print("no return")
    }
    func size() -> Int {
        1
    }
}
` + fixturePreview
	writeFixtureFile(t, filepath.Dir(path), filepath.Base(path), edited)
	analysis.ResetCache()
	target, err := job.resolveTarget(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}

	dylibPath, kept, err := job.compileExcludingFailures(context.Background(), target.files)
	if err != nil {
		t.Fatal(err)
	}
	if dylibPath == "" {
		t.Error("expected a dylib")
	}
	names := memberNames(kept[0])
	if want := []string{"body", "size"}; !slices.Equal(names, want) {
		t.Errorf("kept members = %v, want %v", names, want)
	}

	job.strict = true
	if _, _, err := job.compileExcludingFailures(context.Background(), target.files); err == nil {
		t.Error("strict mode must report the error instead of excluding members")
	}
}

// The errors of all files have to come at once, because there are more files than rounds.
func TestCompileExcludingFailures_InManyFiles(t *testing.T) {
	t.Parallel()
	const files = maxExclusionRounds + 2
	sources := func(title string) map[string]string {
		var children strings.Builder
		byName := make(map[string]string)
		for i := range files {
			name := fmt.Sprintf("Child%d", i)
			children.WriteString("            " + name + "()\n")
			byName[name+".swift"] = "import SwiftUI\nstruct " + name + ": View {\n    var body: some View {\n        Text(title)\n    }\n" +
				"    var title: String {\n        " + title + "\n    }\n}\n"
		}
		byName["Parent.swift"] = "import SwiftUI\nstruct Parent: View {\n    var body: some View {\n        VStack {\n" + children.String() + "        }\n    }\n}\n"
		return byName
	}
	dir := t.TempDir()
	var paths []string
	for name, source := range sources(`"a"`) {
		paths = append(paths, writeFixtureFile(t, dir, name, source))
	}
	products, cache := buildFixtureModule(t, paths, compileTestModuleName, simulatorSDKPath(t))
	for name, source := range sources("notInTheModule") {
		writeFixtureFile(t, dir, name, source)
	}
	parent := filepath.Join(dir, "Parent.swift")
	writeFixtureFile(t, dir, "Parent.swift", sources("")["Parent.swift"]+fixturePreview)
	job := thunkJob{
		sourceFile: parent, selector: "0", cache: cache,
		bs:        &build.Settings{ModuleName: compileTestModuleName, BuiltProductsDir: products, DeploymentTarget: "17.0"},
		dirs:      previewDirs{ProjectDirs: build.ProjectDirs{Build: filepath.Join(products, "build")}, Thunk: filepath.Join(products, "thunk")},
		toolchain: defaultRunners().toolchain,
	}
	target, err := job.resolveTarget(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(target.files) != files+1 {
		t.Fatalf("%d files, want the parent and %d children", len(target.files), files)
	}

	_, kept, err := job.compileExcludingFailures(t.Context(), target.files)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != files+1 {
		t.Errorf("%d files are left, want all %d", len(kept), files+1)
	}
	for _, f := range kept {
		if names := memberNames(f); !slices.Equal(names, []string{"body"}) {
			t.Errorf("%s: kept members = %v, want body", f.FileName, names)
		}
	}
}

// Some features are part of the type of a symbol. A replacement for a property of another type
// compiles, but swiftc drops it without a word.
func TestThunkUsesLanguageFeaturesOfModule(t *testing.T) {
	t.Parallel()
	// What Xcode passes for the settings, by Swift version.
	moduleFlags := []string{
		"-default-isolation=MainActor",
		"-enable-upcoming-feature", "InferIsolatedConformances",
		"-enable-upcoming-feature", "NonisolatedNonsendingByDefault",
	}
	swift5Flags := []string{
		"-enable-upcoming-feature", "DisableOutwardActorInference",
		"-enable-upcoming-feature", "GlobalActorIsolatedTypesUsability",
		"-enable-upcoming-feature", "InferSendableFromCaptures",
	}
	const settings = "SWIFT_APPROACHABLE_CONCURRENCY = YES\nSWIFT_DEFAULT_ACTOR_ISOLATION = MainActor\n"
	const property = "    var action: () async -> Void { {} }\n"
	const members = property + `    nonisolated var other: (@Sendable () async -> Void)? { nil }
    func load() async {}
    nonisolated func run(_ f: () async -> Void) async -> Int { 1 }
`
	names := []string{"action", "body", "load", "other", "run"}
	tests := []struct {
		name, version, settings, members string
		want                             []string // members that are replaced in effect
	}{
		{"swift 5", "5", settings, members, names},
		{"swift 6", "6", settings, members, names},
		// Shows that the test notices what it is for.
		{"without the features", "5", "", property, []string{"body"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			object := filepath.Join(t.TempDir(), "module.o")
			flags := append([]string{"-swift-version", tt.version, "-c", "-o", object}, moduleFlags...)
			if tt.version == "5" {
				flags = append(flags, swift5Flags...)
			}
			source := "import SwiftUI\nstruct HogeView: View {\n    var body: some View { Text(\"a\") }\n" + tt.members + "}\n"
			job, _ := buildEditableFixture(t, source+fixturePreview, flags...)
			job.bs.SwiftVersion = tt.version
			job.bs.SwiftFlags = fetchedSettings(t, tt.settings).SwiftFlags

			target, err := job.resolveTarget(t.Context(), 0)
			if err != nil {
				t.Fatal(err)
			}
			dylib, err := job.compile(t.Context(), target.files)
			if err != nil {
				t.Fatal(err)
			}

			// A mangled symbol contains names after their length.
			module := replacementKeys(t, object)
			var got []string
			for _, key := range replacementKeys(t, "-u", dylib) {
				for _, name := range names {
					if slices.Contains(module, key) && strings.Contains(key, fmt.Sprintf("%d%s", len(name), name)) {
						got = append(got, name)
					}
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("effective replacements = %q, want %q\nmodule: %q", got, tt.want, module)
			}
		})
	}
}

// memberKindsFixture has every kind of member that a thunk can replace, in the forms in which Swift
// code uses them. The code of each one contains a marker.
const memberKindsFixture = `import SwiftUI

struct HogeView: View {
    var body: some View { Text("MARK") }

    // accessors
    @State private var stored = 1
    var next: Int {
        get { print("MARK"); return stored + 1 }
        nonmutating set(value) { stored = value; print("MARK") }
    }
    static var shared: Int {
        set { print("MARK", newValue) }
        get { print("MARK"); return 1 }
    }
    var remote: Int { get async throws { print("MARK"); return 1 } }
    @ViewBuilder var built: some View { get { if stored > 1 { Text("MARK") } } }

    // generic methods
    func show<Content: View>(@ViewBuilder _ content: () -> Content) -> some View { VStack { content(); Text("MARK") } }
    func show<Content>(_ content: Content, with other: some View) -> Int where Content: View { print("MARK"); return 1 }
    func each<each Item: View>(_ item: repeat each Item) { print("MARK") }
    func attempt<E: Error>(_ run: () throws(E) -> Void) throws(E) { print("MARK"); try run() }

    // static members
    static func make() -> HogeView { print("MARK"); return HogeView() }
    func make() -> Int { print("MARK"); return 1 }
    @ViewBuilder static func row(_ isLong: Bool) -> some View { if isLong { Text("MARK") } }
    @available(iOS 18, *) @MainActor static var title: String { "MARK" }

    // subscripts
    subscript(index: Int) -> String { "MARK" }
    subscript(index: String) -> String { "MARK" }
    subscript(key key: Int) -> Int {
        get { print("MARK"); return 1 }
        nonmutating set { print("MARK", newValue) }
    }
    subscript<K: Hashable>(_ key: K, default value: @autoclosure () -> Int) -> Int { print("MARK"); return value() }
    subscript<K>(` + "`in`" + ` key: K) -> Int where K: Comparable { print("MARK"); return 1 }
    static subscript(index: Int) -> String { "MARK" }
}

class Base {
    class func name() -> String { "MARK" }
    class var size: Int { print("MARK"); return 1 }
    var value: Int {
        get { print("MARK"); return 1 }
        set { print("MARK") }
    }
    subscript(index: Int) -> Int { print("MARK"); return 1 }
    static func == (a: Base, b: Base) -> Bool { true }
}
final class Derived: Base {
    override class func name() -> String { super.name() + "MARK" }
    override static var size: Int { print("MARK"); return super.size }
    override var value: Int {
        get { print("MARK"); return super.value }
        set { print("MARK"); super.value = newValue }
    }
    override subscript(index: Int) -> Int { print("MARK"); return 1 }
}

struct HogeStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View { configuration.label.help("MARK") }
}
extension ButtonStyle where Self == HogeStyle {
    static var hoge: HogeStyle { print("MARK"); return HogeStyle() }
    static func hoge(_ size: Int) -> HogeStyle { print("MARK"); return HogeStyle() }
}

private struct HogeKey: EnvironmentKey { static let defaultValue = 1 }
extension EnvironmentValues {
    var hoge: Int {
        get { print("MARK"); return self[HogeKey.self] }
        set { self[HogeKey.self] = newValue; print("MARK") }
    }
}

protocol Named {}
extension Named {
    static var kind: String { "MARK" }
    static func describe<T>(_ value: T) -> String { "MARK" }
}
enum Kind<T> {
    static var count: Int { print("MARK"); return 1 }
    static func describe(_ value: T) -> String { "MARK" }
}
actor Store {
    static func name() -> String { "MARK" }
    subscript(index: Int) -> Int { print("MARK"); return 1 }
}

// the top level
func label() -> String { "MARK" }
func label(_ value: Int) -> String { "MARK" }
private func label<T>(_ value: T) -> Int { print("MARK"); return 1 }
func load() async throws -> Int { print("MARK"); return 1 }
@MainActor fileprivate func update(_ value: inout Int) { print("MARK") }
@ViewBuilder func row(_ isLong: Bool) -> some View {
    Text("MARK")
    if isLong { Text("a") }
}
@available(iOS 18, *) var titleOfNewSystem: String { "MARK" }
var counter: Int {
    get { print("MARK"); return 1 }
    set { print("MARK") }
}
`

// recentSyntaxFixture has syntax that Swift got in the versions 6.1 to 6.3, where axe copies it into a
// thunk or has to read past it. RecentSyntaxTests.swift tells which version brought what.
const recentSyntaxFixture = `import SwiftUI

@available(iOS 26, *)
struct Grid<let count: Int> {
    var size: Int { print("MARK"); return count }
    func first(_ values: [3 of Int]) -> [2 of Int] { print("MARK"); return [values[0], values[1]] }
}
@available(iOS 26, *)
extension Grid where count == 3 {
    var isSmall: Bool { print("MARK"); return true }
}

struct HogeView: SwiftUI::View {
    @SwiftUI::State private var stored = 1
    var body: some SwiftUI::View { label.SwiftUI::bold() ; Text("MARK") }
    var label: SwiftUI::Text { SwiftUI::Text("MARK") }
    func count(_ value: Swift::Int) -> Swift::Int { print("MARK"); return value }
    @SwiftUI::ViewBuilder static func row(_ isLong: Bool) -> some SwiftUI::View { if isLong { Text("MARK") } }

    var ` + "`title of the screen`" + `: String { "MARK" }
    func ` + "`show it`" + `(for name: String, _ other: Int,) -> String { "MARK" }
    var ` + "`title (long)`" + `: String { "MARK" }
    func ` + "`show (all)`" + `(_ name: String) -> String { "MARK" }

    @concurrent func load() async -> Int { print("MARK"); return 1 }
    nonisolated(nonsending) func near() async -> Int { print("MARK"); return 1 }
    func run(_ action: nonisolated(nonsending) () async -> Int) async -> Int { print("MARK"); return await action() }
    func far(_ action: @concurrent () async -> Int) async -> Int { print("MARK"); return await action() }
    func detach(_ action: sending @escaping @isolated(any) () async -> Int) { print("MARK") }
    var pointee: Int { withUnsafePointer(to: 1) { print("MARK"); return unsafe $0.pointee } }
}
extension SwiftUI::Text {
    var hoge: Int { print("MARK"); return 1 }
}
struct ` + "`Hoge Row`" + ` {
    var size: Int { print("MARK"); return 1 }
}

protocol Loading { func start() }
@MainActor final class Model {
    weak let owner: AnyObject? = nil
    isolated deinit { stop() }
    func stop() { print("MARK") }
}
extension Model: @MainActor Loading {
    func start() { print("MARK") }
}
`

// swift64SyntaxFixture is like recentSyntaxFixture, with what came in Swift 6.4.
const swift64SyntaxFixture = `import SwiftUI

extension Array {
    init(make: () -> Element) { self = [make()] }
}
@available(anyAppleOS 26.0, *)
struct Row {
    let stored = [String] { "a" }
    var size: Int { if #available(anyAppleOS 27.0, *) { print("MARK") }; return 1 }
}
class Model: ~Sendable {
    var items: [String] { [String] { "MARK" } }
    func load() async { defer { await done() }; print("MARK") }
    func done() async { print("MARK") }
    @diagnose(DeprecatedDeclaration, as: ignored) func old() -> Int { print("MARK"); return 1 }
}
struct HogeView: View {
    var body: some View { Text("MARK") }
}
`

// swiftc can drop a replacement without a word, so it is not enough that the thunk compiles.
func TestThunkReplacesEveryKindOfMember(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, source string
		since        string // the first Swift version that compiles source, if axe supports older ones
	}{
		{name: "kinds", source: memberKindsFixture},
		{name: "recent syntax", source: recentSyntaxFixture, since: "6.3"},
		{name: "syntax of swift 6.4", source: swift64SyntaxFixture, since: "6.4"},
	} {
		for _, version := range []string{"5", "6"} {
			t.Run(fixture.name+" in swift "+version, func(t *testing.T) {
				t.Parallel()
				if fixture.since != "" {
					requireSwift(t, fixture.since)
				}
				checkEveryBodyIsReplaced(t, fixture.source, version)
			})
		}
	}
}

// checkEveryBodyIsReplaced edits every MARK in source, which each body of a member has to contain
// once, and checks that a thunk brings all of them into an app with the old code.
func checkEveryBodyIsReplaced(t *testing.T, source, swiftVersion string) {
	t.Helper()
	object := filepath.Join(t.TempDir(), "module.o")
	job, path := buildEditableFixture(t, source+fixturePreview, "-swift-version", swiftVersion, "-c", "-o", object)
	job.bs.SwiftVersion = swiftVersion
	writeFixtureFile(t, filepath.Dir(path), filepath.Base(path), strings.ReplaceAll(source, "MARK", "edited")+fixturePreview)
	analysis.ResetCache()
	target, err := job.resolveTarget(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}

	edited := 0
	for _, typ := range target.files[0].Types {
		for _, m := range typ.Members {
			for _, b := range m.Bodies {
				edited += strings.Count(b.Source, "edited")
			}
		}
	}
	bodies := strings.Count(source, "MARK")
	if edited != bodies {
		t.Errorf("%d bodies are in the thunk, want all %d", edited, bodies)
	}

	dylib, err := job.compile(t.Context(), target.files)
	if err != nil {
		t.Fatal(err)
	}
	module, got := replacementKeys(t, object), replacementKeys(t, "-u", dylib)
	for _, key := range got {
		if !slices.Contains(module, key) {
			t.Errorf("the module does not define %s", key)
		}
	}
	if len(got) != bodies {
		t.Errorf("%d bodies are replaced, want %d:\n%s", len(got), bodies, strings.Join(got, "\n"))
	}
}

var compilerVersion = sync.OnceValues(func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xcrun", "swiftc", "--version").Output()
	if err != nil {
		return "", err
	}
	match := regexp.MustCompile(`Swift version (\d+\.\d+)`).FindSubmatch(out)
	if match == nil {
		return "", fmt.Errorf("no version in %q", out)
	}
	return string(match[1]), nil
})

// requireSwift skips the test if the compiler is older than version, which has the form "6.4".
func requireSwift(t *testing.T, version string) {
	t.Helper()
	got, err := compilerVersion()
	if err != nil {
		t.Fatal(err)
	}
	parse := func(version string) []int {
		var major, minor int
		if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
			t.Fatalf("version %q: %v", version, err)
		}
		return []int{major, minor}
	}
	if slices.Compare(parse(got), parse(version)) < 0 {
		t.Skipf("needs Swift %s, this is %s", version, got)
	}
}

// The compiler rejects some members only in a thunk, and swiftc drops the replacements of others
// without a word. Whatever a file contains, every member must either be replaced or be left out.
func TestThunkLeavesOutWhatItCannotReplace(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, source string
		want         []string // members that are replaced besides HogeView.body, by name and line
		objc         int      // number of their bodies that the Objective-C runtime replaces, without a symbol
	}{
		{name: "overloads that differ in generic constraints", source: `
struct Twins<T> {
    func describe<V: View>(_ value: V) -> Int { 1 }
    func describe<V: StringProtocol>(_ value: V) -> Int { 2 }
    func label(_ value: some View) -> Int { 1 }
    func label(_ value: some StringProtocol) -> Int { 2 }
    func other<V: View>(_ value: V) -> Int { 1 }
    func other<V: StringProtocol>(_ value: V) -> String { "" }
}
extension Twins where T == Int {
    var count: Int { 1 }
    static var size: Int { 1 }
    var other: Int { 1 }
}
extension Twins where T == String {
    var count: Int { 2 }
    static var size: Int { 2 }
    var other: String { "" }
}
extension Sequence where Element: Hashable {
    static func uniqued() -> Int { 1 }
    func uniqued<V>(_ value: V) -> Int { 1 }
}
extension Sequence where Element: Equatable {
    static func uniqued() -> Int { 2 }
    func uniqued<V>(_ value: V) -> Int { 2 }
}
`, want: []string{"Twins.other(_:):9", "Twins.other(_:):10", "Twins.other:15", "Twins.other:20"}},
		{name: "overloads that differ in classes", source: `
enum Styler {
    static func style(_ view: UILabel) {}
    static func style(_ view: UIButton) {}
    static func path(_ path: KeyPath<HogeView, Int>) {}
    static func path(_ path: KeyPath<HogeView, String>) {}
    static func make() -> UILabel { UILabel() }
    static func make() -> UIButton { UIButton() }
    static func size(_ size: Int) {}
    static func size(_ size: String) {}
    subscript(view: UILabel) -> Int { 1 }
    subscript(view: UIButton) -> Int { 1 }
}
func style(_ view: UILabel) {}
func style(_ view: UIButton) {}
`, want: []string{"Styler.size(_:):11", "Styler.size(_:):12", "Styler.subscript(_:):13", "Styler.subscript(_:):14"}},
		{name: "names of the standard library", source: `
func print(_ items: Any..., separator: String = " ", terminator: String = "\n") {}
func max<T: Comparable>(_ a: T, _ b: T) -> T { a }
func hoge() -> Int { 1 }
`, want: []string{"hoge():6"}},
		{name: "names in the enclosing type", source: `
struct TabBar: View {
    enum Tab: String {
        case home
        static var initial: Tab { .home }
        static var other: Self { .home }
        var title: String { rawValue }
        var color: TabBar.Tab { self }
    }
    struct Row: View {
        var body: some View { Text(Tab.home.title) }
        static var spacing: Int { defaultSpacing }
        var size: Size { 1 }
    }
    typealias Size = Int
    static let defaultSpacing = 1
    var body: some View { Text(Tab.initial.title) }
}
`, want: []string{"TabBar.Tab.other:8", "TabBar.Tab.title:9", "TabBar.Tab.color:10", "TabBar.body:19"}},
		{name: "opaque types in other types", source: `
struct Mark: ViewModifier { func body(content: Content) -> some View { content } }
struct Opaque {
    static var group: Group<some View> { Group { Text("a") } }
    var group: Group<some View> { Group { Text("a") } }
    var modified: ModifiedContent<Text, some ViewModifier> { Text("a").modifier(Mark()) }
    var list: [some View] { [Text("a")] }
    var item: ToolbarItem<Void, some View> { ToolbarItem { Text("a") } }
    static func makeItem() -> ToolbarItem<Void, some View> { ToolbarItem { Text("a") } }
    func makeList() -> [some View] { [Text("a")] }
    subscript(index: Int) -> [some View] { [Text("a")] }
    subscript<T: View>(view: T) -> some View { view }
    subscript(text: String) -> some View { Text("a") }
    var pair: (some View, Int) { (Text("a"), 1) }
    var optional: (some View)? { Optional(Text("a")) }
    var shape: some Shape { Circle() }
    static var shape: some Shape { Circle() }
    static func makeShape() -> some Shape { Circle() }
    func shape<T>(_ value: T) -> some Shape { Circle() }
    static func makeView() -> some View { Text("a") }
}
var group: Group<some View> { Group { Text("a") } }
func makeShape() -> some Shape { Circle() }
`, want: []string{"Mark.body(content:):4", "Opaque.subscript(_:):15", "Opaque.pair:16", "Opaque.optional:17", "Opaque.shape:18", "Opaque.makeView():22"}},
		{name: "requirements of a protocol", source: `
protocol Titled {
    var title: String { get }
    static var kind: String { get }
    func describe<Item>(_ item: Item) -> Int
}
extension Titled where Self: RawRepresentable, RawValue == String {
    var title: String { rawValue }
    static var kind: String { "a" }
}
extension Titled {
    func describe<T>(_ value: T) -> Int { 1 }
}
`, want: []string{"Titled.title:10", "Titled.kind:11", "Titled.describe(_:):14"}},
		{name: "overrides in the same file", source: `
class Cell: UITableViewCell {
    override var isHighlighted: Bool { get { super.isHighlighted } set { super.isHighlighted = newValue } }
}
class SubCell: Cell {
    override var isHighlighted: Bool { get { super.isHighlighted } set { super.isHighlighted = newValue } }
    func innocent() -> Int { 1 }
}
class Model: NSManagedObject {
    @nonobjc class func fetchRequest() -> NSFetchRequest<Model> { NSFetchRequest(entityName: "Model") }
}
`, want: []string{"Cell.isHighlighted:5", "SubCell.innocent():9"}, objc: 2},
	}
	for _, tt := range tests {
		for _, version := range []string{"5", "6"} {
			t.Run(tt.name+" in swift "+version, func(t *testing.T) {
				t.Parallel()
				object := filepath.Join(t.TempDir(), "module.o")
				source := "import SwiftUI\nimport CoreData\nstruct HogeView: View { var body: some View { Text(\"a\") } }" + tt.source
				job, _ := buildEditableFixture(t, source+fixturePreview, "-swift-version", version, "-c", "-o", object)
				job.bs.SwiftVersion = version
				target, err := job.resolveTarget(t.Context(), 0)
				if err != nil {
					t.Fatal(err)
				}

				dylib, kept, err := job.compileExcludingFailures(t.Context(), target.files)
				if err != nil {
					t.Fatal(err)
				}

				var got []string
				bodies := 0
				for _, typ := range kept[0].Types {
					for _, m := range typ.Members {
						got = append(got, fmt.Sprintf("%s:%d", typ.FullName(m), m.Line))
						bodies += len(m.Bodies)
					}
				}
				if want := append([]string{"HogeView.body:3"}, tt.want...); !slices.Equal(got, want) {
					t.Errorf("replaced members = %q, want %q", got, want)
				}
				module, replaced := replacementKeys(t, object), replacementKeys(t, "-u", dylib)
				replaced = slices.DeleteFunc(replaced, func(key string) bool { return !slices.Contains(module, key) })
				if len(replaced)+tt.objc != bodies {
					t.Errorf("%d of %d replacements are effective: %q", len(replaced), bodies, replaced)
				}
			})
		}
	}
}

// fetchedSettings returns what axe makes of xcodebuild's build settings.
func fetchedSettings(t *testing.T, settings string) *build.Settings {
	t.Helper()
	const required = "TARGET_NAME = Hoge\nPRODUCT_MODULE_NAME = Hoge\nFULL_PRODUCT_NAME = Hoge.app\nPRODUCT_BUNDLE_IDENTIFIER = com.example.Hoge\nIPHONEOS_DEPLOYMENT_TARGET = 17.0\n"
	runner := &fakeBuildRunner{fetchOutput: []byte(required + settings)}
	bs, err := build.FetchSettings(t.Context(), ProjectConfig{Project: "/tmp/Hoge.xcodeproj", Scheme: "Hoge"}, build.ProjectDirs{Build: t.TempDir()}, runner)
	if err != nil {
		t.Fatal(err)
	}
	return bs
}

// replacementKeys returns the symbols that dynamic replacements refer to and that modules define
// for everything that can be replaced.
func replacementKeys(t *testing.T, nmArgs ...string) []string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "xcrun", append([]string{"nm", "-j"}, nmArgs...)...).Output()
	if err != nil {
		t.Fatalf("nm: %v", err)
	}
	return slices.DeleteFunc(strings.Fields(string(out)), func(symbol string) bool { return !strings.HasSuffix(symbol, "Tx") })
}
