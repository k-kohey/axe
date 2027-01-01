package preview

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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
		for _, p := range typ.Properties {
			names = append(names, p.Name)
		}
		for _, m := range typ.Methods {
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
