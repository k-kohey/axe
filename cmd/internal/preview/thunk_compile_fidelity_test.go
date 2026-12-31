package preview

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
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
	cache, err := analysis.LoadIndexStore(t.Context(), index, dir)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, dir, "FixtureView.swift", source)
	analysis.ResetCache()

	_, toolchain, _, _, _ := defaultRunners()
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
		toolchain: toolchain,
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
}
`

func TestThunkRepeatsDeclarations(t *testing.T) {
	want := []string{
		"row", "region", "zoom", "load", "`default`", "`repeat`", "zoomInExtension", "newTitle",
		"increment", "boldContent", "plainContent", "total", "same", "title", "deviceName",
	}
	for _, version := range []string{"5", "6"} {
		t.Run("swift "+version, func(t *testing.T) {
			t.Parallel()
			job, _ := buildEditableFixture(t, fidelityFixture+fixturePreview, "-swift-version", version)
			job.bs.SwiftVersion = version
			target, err := resolveTarget(context.Background(), job.sourceFile, 0, job.cache)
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
	files := parseTrackedFiles(job.sourceFile, []string{job.sourceFile}, job.cache)

	if _, err := job.compile(context.Background(), files); err != nil {
		t.Error(err)
	}
}

// A file whose only previewable content is #Preview has nothing to replace, but is previewable.
func TestThunkForFileWithOnlyPreview(t *testing.T) {
	job, _ := buildEditableFixture(t, "import SwiftUI\nstruct Unrelated { let a = 1 }\n"+fixturePreview)
	target, err := resolveTarget(context.Background(), job.sourceFile, 0, job.cache)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := job.compile(context.Background(), target.files); err != nil {
		t.Error(err)
	}
}

// Runs the real compiler, because the exclusion depends on how it reports errors.
func TestCompileExcludingFailures(t *testing.T) {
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
	files := parseTrackedFiles(path, []string{path}, job.cache)

	dylibPath, kept, err := job.compileExcludingFailures(context.Background(), files)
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
	if _, _, err := job.compileExcludingFailures(context.Background(), files); err == nil {
		t.Error("strict mode must report the error instead of excluding members")
	}
}
