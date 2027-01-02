package analysis

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

func TestXcodeToolchainLibPath(t *testing.T) {
	t.Parallel()
	libPath := xcodeToolchainLibPath()
	if libPath == "" {
		t.Skip("xcode-select not available; skipping")
	}

	if _, err := os.Stat(libPath); os.IsNotExist(err) {
		t.Errorf("xcodeToolchainLibPath() = %q, but directory does not exist", libPath)
	}
}

func TestIndexReaderCommandRunsInSourceRoot(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := indexReaderCommand(context.Background(), "/bin/reader", "/idx", IndexStoreScope{SourceRoot: root, AppModule: "Hoge"})
	if cmd.Dir != root {
		t.Errorf("Dir = %q, want %q", cmd.Dir, root)
	}
	if want := []string{"/bin/reader", "/idx", "--source-root", root, "--app-module", "Hoge"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("Args = %v, want %v", cmd.Args, want)
	}

	cmd = indexReaderCommand(context.Background(), "/bin/reader", "/idx", IndexStoreScope{SourceRoot: root, WorkingDir: "/build"})
	if cmd.Dir != "/build" {
		t.Errorf("Dir with WorkingDir = %q, want /build", cmd.Dir)
	}

	cmd = indexReaderCommand(context.Background(), "/bin/reader", "/idx", IndexStoreScope{})
	if cmd.Dir != "" {
		t.Errorf("Dir without sourceRoot = %q, want empty", cmd.Dir)
	}
	if want := []string{"/bin/reader", "/idx"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("Args without sourceRoot = %v, want %v", cmd.Args, want)
	}
}

// indexSource compiles source like an app that is built for previews. It returns the path of the
// file, below a directory without symlinks, and the Index Store.
func indexSource(t *testing.T, source string) (path, store string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path = writeTemp(t, root, "Hoge.swift", source)
	store = filepath.Join(root, "index")
	indexFile(t, store, path)
	return path, store
}

// indexFile compiles a file as module Hoge and adds it to the Index Store.
func indexFile(t *testing.T, store, path string, flags ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	args := []string{"swiftc", "-emit-module", "-emit-module-path", filepath.Join(filepath.Dir(path), "Hoge.swiftmodule"),
		"-module-name", "Hoge", "-parse-as-library", "-Xfrontend", "-enable-implicit-dynamic", "-index-store-path", store, path}
	cmd := exec.CommandContext(ctx, "xcrun", append(args, flags...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fixture: %v\n%s", err, out)
	}
}

// Members can only be told apart when the index has the full names of their types, and when it
// does not take stored properties for computed ones.
func TestLoadIndexStore_DescribesMembers(t *testing.T) {
	t.Parallel()
	path, store := indexSource(t, `
@propertyWrapper struct Wrapper { var wrappedValue: Int }
enum X {
    struct Card { var name: Int { 1 } }
}
extension X {
    enum Y { struct Card { var name: Int { get { 1 } set {} } } }
}
extension X.Y.Card { func rename() {} }
protocol P { var name: Int { get } }
struct Stored {
    var plain = 1
    let constant: Int
    var observed = 1 { didSet {} }
    lazy var late = 1
    @Wrapper var wrapped = 1
    @Wrapper
    var wrappedBelow = 1
    static var shared = 1 { didSet {} }
}
class Kinds {
    static var size: Int { 1 }
    class func make() {}
    subscript(i: Int) -> Int { 1 }
    static subscript(key key: Int) -> Int { get { 1 } set {} }
}
var computed: Int { get { 1 } set {} }
var stored = 1 { didSet {} }
let constant = 1
func function(_ a: Int) { func local() {} }
`)
	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: filepath.Dir(path)})
	if err != nil {
		t.Fatal(err)
	}
	describe := func(members []*pb.IndexMemberInfo, prefix string) []string {
		var got []string
		for _, m := range members {
			if strings.Contains(m.GetName(), "etter:") || strings.HasPrefix(m.GetName(), "didSet:") {
				continue // the reader lists accessors as methods of their property
			}
			kind := strings.ToLower(strings.TrimPrefix(m.GetKind().String(), "MEMBER_KIND_"))
			if m.GetIsComputed() || strings.HasSuffix(kind, "method") || kind == "function" {
				got = append(got, kind+" "+prefix+m.GetName())
			}
		}
		return got
	}
	file := cache.FileData(path)
	var got []string
	for _, typ := range file.GetTypes() {
		got = append(got, describe(typ.GetMembers(), typ.GetName()+".")...)
	}
	slices.Sort(got)
	want := []string{
		"instance_method X.Y.Card.rename()", "instance_property Kinds.subscript(_:)",
		"instance_property Kinds.subscript(key:)", // although it is static
		"instance_property P.name", "instance_property X.Card.name", "instance_property X.Y.Card.name",
		"static_method Kinds.make()", "static_property Kinds.size",
	}
	if !slices.Equal(got, want) {
		t.Errorf("computed properties and methods = %q, want %q", got, want)
	}
	var globals []string
	for _, m := range file.GetGlobals() {
		globals = append(globals, m.GetName())
	}
	slices.Sort(globals)
	if want := []string{"computed", "constant", "function(_:)", "stored"}; !slices.Equal(globals, want) {
		t.Errorf("globals = %q, want %q", globals, want)
	}
	if got, want := describe(file.GetGlobals(), ""), []string{"variable computed", "function function(_:)"}; !slices.Equal(got, want) {
		t.Errorf("computed variables and functions = %q, want %q", got, want)
	}
}

// The files that a preview watches follow from the types that they use.
func TestLoadIndexStore_DescribesTypes(t *testing.T) {
	t.Parallel()
	fuga, store := indexSource(t, "class Fuga {}\nenum Unused {}\n")
	dir := filepath.Dir(fuga)
	hoge := writeTemp(t, dir, "HogeView.swift", `
protocol View {}
protocol Other {}
struct Hoge: View, Other {
    struct Row {}
    let fuga: Fuga
}
`)
	indexFile(t, store, fuga, hoge)
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: dir})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := index.DefinedTypes(hoge), []string{"Hoge", "Row"}; !slices.Equal(got, want) {
		t.Errorf("defined types = %q, want %q", got, want)
	}
	if got := index.ReferencedTypes(hoge); !slices.Contains(got, "Fuga") || slices.Contains(got, "Unused") {
		t.Errorf("referenced types = %q, want Fuga and not Unused", got)
	}
	graph, _, err := ResolveTransitiveDependencies(t.Context(), hoge, index)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := graph.DepsUpTo(-1), []string{fuga}; !slices.Equal(got, want) {
		t.Errorf("dependencies = %q, want %q", got, want)
	}

	type description struct {
		kind      pb.TypeKind
		inherited string
	}
	got := make(map[string]description)
	for _, path := range []string{fuga, hoge} {
		for _, typ := range index.FileData(path).GetTypes() {
			got[typ.GetName()] = description{typ.GetKind(), strings.Join(typ.GetInheritedTypes(), " ")}
		}
	}
	for name, want := range map[string]description{
		"Hoge":     {pb.TypeKind_TYPE_KIND_STRUCT, "Other View"},
		"Hoge.Row": {pb.TypeKind_TYPE_KIND_STRUCT, ""},
		"Fuga":     {pb.TypeKind_TYPE_KIND_CLASS, ""},
		"Unused":   {pb.TypeKind_TYPE_KIND_ENUM, ""},
	} {
		if got[name] != want {
			t.Errorf("%s = %+v, want %+v", name, got[name], want)
		}
	}
}

// The Index Store relates a conformance to the declaration that lists it, which can be an extension
// in any file. But the type conforms everywhere. Otherwise the error for a file without a #Preview
// would say that it has no View, although it has one.
func TestLoadIndexStore_AssignsConformancesToTypes(t *testing.T) {
	t.Parallel()
	hoge, store := indexSource(t, `
protocol View {}
protocol Other {}
struct Hoge {}
extension Hoge: View {
    var body: Int { 1 }
}
struct Fuga: View {}
struct Piyo {
    struct Row { var body: Int { 1 } }
}
struct Box<Content> { var body: Int { 1 } }
typealias IntBox = Box<Int>
struct Unrelated { var body: Int { 1 } }
extension Unrelated: Other {}
`)
	dir := filepath.Dir(hoge)
	extensions := writeTemp(t, dir, "Extensions.swift", `
extension Fuga {
    var body: Int { 1 }
}
extension Piyo.Row: View, Other {}
extension Box: View where Content: Other {}
extension IntBox { var number: Int { 1 } }
extension Int: Other { var body: Int { 1 } }
`)
	indexFile(t, store, hoge, extensions)
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: dir})
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[string][]string) // by file and type
	for _, path := range []string{hoge, extensions} {
		for _, typ := range index.FileData(path).GetTypes() {
			name := strings.TrimSuffix(filepath.Base(path), ".swift") + "/" + typ.GetName()
			if previous, ok := got[name]; ok && !slices.Equal(previous, typ.GetInheritedTypes()) {
				t.Errorf("%s inherits %q and %q", name, previous, typ.GetInheritedTypes())
			}
			got[name] = typ.GetInheritedTypes()
		}
	}
	for name, want := range map[string]string{
		"Hoge/Hoge": "View", "Hoge/Fuga": "View", "Hoge/Piyo": "", "Hoge/Piyo.Row": "Other View", "Hoge/Box": "View", "Hoge/Unrelated": "Other",
		"Extensions/Fuga": "View", "Extensions/Box": "View", "Extensions/Int": "Other",
	} {
		if types, ok := got[name]; !ok || strings.Join(types, " ") != want {
			t.Errorf("%s inherits %q (found: %v), want %q", name, types, ok, want)
		}
	}
	for _, path := range []string{hoge, extensions} {
		if _, err := SourceFile(path, index, ""); err != nil {
			t.Errorf("SourceFile(%s) = %v, although it has a View", filepath.Base(path), err)
		}
	}
}

// A type can be spread over several files. Edits of any of them change its previews.
func TestLoadIndexStore_FindsExtensions(t *testing.T) {
	t.Parallel()
	hoge, store := indexSource(t, `
protocol Titled {}
struct Hoge: Titled {
    struct Row {}
    let number: Int
    let text: String
}
`)
	dir := filepath.Dir(hoge)
	files := []string{hoge}
	for name, source := range map[string]string{
		"Hoge+Header.swift": "extension Hoge { var header: Header { Header() } }\n",
		"Hoge+Titled.swift": "protocol Other {}\nextension Hoge: Other {}\n",
		"Row.swift":         "extension Hoge.Row { func select() {} }\n",
		"Titled.swift":      "extension Titled { var title: String { \"\" } }\n",
		"Header.swift":      "struct Header {}\n", // only an extension uses it
		// Nearly every file uses these types, but hardly any the extension.
		"External.swift":        "extension Int { var half: Int { self / 2 } }\nextension String: Titled {}\nextension Collection { var second: Element? { dropFirst().first } }\n",
		"Unrelated.swift":       "struct Unrelated {}\n",
		"Unrelated+Hoge.swift":  "extension Unrelated { var hoge: Hoge? { nil } }\n",
		"Unrelated+Other.swift": "extension Unrelated: Other {}\n",
	} {
		files = append(files, writeTemp(t, dir, name, source))
	}
	indexFile(t, store, files[0], files[1:]...)
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: dir})
	if err != nil {
		t.Fatal(err)
	}

	checkDependencies(t, index, hoge, 1, "Hoge+Header.swift", "Hoge+Titled.swift", "Row.swift", "Titled.swift")
	checkDependencies(t, index, hoge, -1, "Header.swift", "Hoge+Header.swift", "Hoge+Titled.swift", "Row.swift", "Titled.swift")
	checkDependencies(t, index, filepath.Join(dir, "Row.swift"), 1, "Hoge.swift")
	checkDependencies(t, index, filepath.Join(dir, "Header.swift"), -1)
	checkDependencies(t, index, filepath.Join(dir, "External.swift"), -1)
}

// No type leads to these declarations. Nearly every file uses types like String, so a file with an
// extension of them only matters where its members are used.
func TestLoadIndexStore_FindsUsedDeclarations(t *testing.T) {
	t.Parallel()
	titled, store := indexSource(t, "protocol Titled { var title: String { get } }\n")
	dir := filepath.Dir(titled)
	files := []string{titled}
	declarations := []struct{ name, source, use string }{
		{"Property", "extension String { var hogeProperty: Int { count } }", `let property = "".hogeProperty`},
		{"Method", "extension String { func hogeMethod() {} }", `func method() { "".hogeMethod() }`},
		{"Static", "extension Int { static var hogeStatic: Int { 1 } }", "let number: Int = .hogeStatic"},
		{"StaticMethod", "extension Int { static func hogeStaticMethod() -> Int { 1 } }", "let another = Int.hogeStaticMethod()"},
		{"Initializer", "extension Int { init(hoge: Bool) { self = 1 } }", "let initialized = Int(hoge: true)"},
		{"Subscript", "extension Array { subscript(hoge index: Int) -> Element { self[index] } }", "let element = [1][hoge: 0]"},
		{"Operator", "extension String { static func / (a: String, b: String) -> String { a + b } }", `let path = "a" / "b"`},
		{"Setter", "extension Array { var hogeSetter: Int { get { 1 } set {} } }", "func set(_ array: inout [Int]) { array.hogeSetter = 1 }"},
		{"KeyPath", "extension String { var hogeKeyPath: Int { count } }", `let keyPath = \String.hogeKeyPath`},
		{"Constrained", "extension Array where Element == Int { var hogeSum: Int { 1 } }", "let sum = [1].hogeSum"},
		{"OutsideProtocol", "extension Collection { func hogeCollection() {} }", "func collection() { [1].hogeCollection() }"},
		{"OwnProtocol", "extension Titled { func hogeTitled() {} }", "func show(_ titled: some Titled) { titled.hogeTitled() }"},
		{"Default", "extension Titled { var title: String { \"\" } }", "struct Hoge: Titled {}"},
		{"OutsideDefault", "extension CustomStringConvertible { var description: String { \"\" } }", "struct Fuga: CustomStringConvertible {}"},
		{"NestedTypeAlias", "extension Int { typealias HogeNested = Int }", "let nested: Int.HogeNested = 1"},
		{"TypeAlias", "typealias HogeAlias = Int", "let aliased: HogeAlias = 1"},
		{"Function", "func hogeFunction() -> Int { 1 }", "let returned = hogeFunction()"},
		{"OperatorFunction", "func * (a: String, b: Int) -> String { a }", `let repeated = "a" * 2`},
		{"Constant", "let hogeConstant = 1", "let constant = hogeConstant"},
		{"Variable", "var hogeVariable: Int { get { 1 } set {} }", "func setVariable() { hogeVariable = 1 }"},
	}
	for _, d := range declarations {
		files = append(files,
			writeTemp(t, dir, d.name+".swift", d.source+"\n"),
			writeTemp(t, dir, "Uses"+d.name+".swift", d.use+"\n"))
	}
	unrelated := writeTemp(t, dir, "Unrelated.swift", "extension Int { var unused: Int { 1 } }\nlet text = String(1).uppercased()\nlet array = [1, 2].count\n")
	// The call names the requirement, which only leads to the implementations through the types.
	generic := writeTemp(t, dir, "Generic.swift", "func title(of titled: some Titled) -> String { titled.title }\nlet hoge = title(of: Hoge())\n")
	indexFile(t, store, files[0], append(files[1:], unrelated, generic)...)
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: dir})
	if err != nil {
		t.Fatal(err)
	}

	for _, d := range declarations {
		checkDependencies(t, index, filepath.Join(dir, "Uses"+d.name+".swift"), 1, d.name+".swift")
	}
	checkDependencies(t, index, unrelated, -1)
	checkDependencies(t, index, generic, 1, "UsesDefault.swift")
	checkDependencies(t, index, generic, 2, "Default.swift", "UsesDefault.swift")
}

// Modules can extend the same type with members that have the same name.
func TestLoadIndexStore_KeepsMembersOfModulesApart(t *testing.T) {
	t.Parallel()
	kit, store := indexSource(t, "extension Int { public var half: Int { self / 2 } }\n")
	root := filepath.Dir(kit)
	other := writeTemp(t, root, "Other.swift", "extension Int { public var half: Int { self / 2 } }\n")
	indexFile(t, store, other, "-module-name", "Other", "-emit-module-path", filepath.Join(root, "Other.swiftmodule"))
	compile := func(module, source string, files ...string) (path string) {
		path = writeTemp(t, root, module+".swift", source)
		flags := []string{"-I", root, "-module-name", module, "-emit-module-path", filepath.Join(root, module+".swiftmodule")}
		indexFile(t, store, path, append(flags, files...)...)
		return path
	}
	// The app and its widget share a file that uses something which both of them have.
	shared := writeTemp(t, root, "Shared.swift", "let shared = 1.third\n")
	app := compile("App", "import Hoge\nextension Int { var third: Int { half } }\n", shared)
	widget := compile("Widget", "import Other\nextension Int { var third: Int { half } }\n", shared)
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: root, AppModule: "App"})
	if err != nil {
		t.Fatal(err)
	}

	checkDependencies(t, index, app, -1, "Hoge.swift")
	checkDependencies(t, index, widget, -1, "Other.swift")
	checkDependencies(t, index, shared, -1, "App.swift", "Hoge.swift") // one extension uses the other
}

// Modules can have types with the same name, and a target can extend what it shares with the app.
func TestLoadIndexStore_KeepsExtensionsOfModulesApart(t *testing.T) {
	t.Parallel()
	shared, store := indexSource(t, "struct Shared {}\n")
	root := filepath.Dir(shared)
	compile := func(module string) (card string) {
		dir := filepath.Join(root, module)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		card = writeTemp(t, dir, "Card.swift", "struct Card {}\n")
		extensions := writeTemp(t, dir, "Card+"+module+".swift", "extension Card { var number: Int { 1 } }\n")
		sharedExtensions := writeTemp(t, dir, "Shared+"+module+".swift", "extension Shared { var number: Int { 1 } }\n")
		indexFile(t, store, card, extensions, shared, sharedExtensions, "-module-name", module)
		return card
	}
	app, widget := compile("App"), compile("Widget")
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: root, AppModule: "App"})
	if err != nil {
		t.Fatal(err)
	}

	checkDependencies(t, index, app, -1, "Card+App.swift")
	checkDependencies(t, index, widget, -1, "Card+Widget.swift")
	checkDependencies(t, index, shared, -1, "Shared+App.swift")
}

// Every target that uses a package can extend its types, and tests can extend those of the app. The
// preview runs in the app, where the code of widgets and tests does not exist.
func TestLoadIndexStore_IgnoresExtensionsOutsideOfTheApp(t *testing.T) {
	t.Parallel()
	kit, store := indexSource(t, "public struct Fuga { public init() {} }\n")
	root := filepath.Dir(kit)
	compile := func(module, source string, files ...string) (path string) {
		path = writeTemp(t, root, module+".swift", source)
		flags := []string{"-I", root, "-module-name", module, "-emit-module-path", filepath.Join(root, module+".swiftmodule")}
		indexFile(t, store, path, append(flags, files...)...)
		return path
	}
	compile("Styles", "import Hoge\nextension Fuga { public var style: Int { 1 } }\n")
	compile("Screens", "import Hoge\nimport Styles\npublic let style = Fuga().style\n")
	extension := writeTemp(t, root, "Fuga+App.swift", "import Hoge\nextension Fuga { var app: Int { 1 } }\n")
	app := compile("App", "import Hoge\nimport Screens\npublic struct HogeView { let fuga: Fuga }\n", extension)
	compile("Widget", "import Hoge\nextension Fuga { var widget: Int { 1 } }\n")
	compile("AppTests", "import App\nextension HogeView { var mock: Int { 1 } }\n")
	index, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: root, AppModule: "App"})
	if err != nil {
		t.Fatal(err)
	}

	checkDependencies(t, index, app, -1, "Fuga+App.swift", "Hoge.swift", "Styles.swift")
}

// checkDependencies compares the names of the files that are at most depth steps away from path.
func checkDependencies(t *testing.T, index *IndexStoreCache, path string, depth int, want ...string) {
	t.Helper()
	graph, _, err := ResolveTransitiveDependencies(t.Context(), path, index)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, dependency := range graph.DepsUpTo(depth) {
		got = append(got, filepath.Base(dependency))
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("dependencies of %s up to %d steps = %q, want %q", filepath.Base(path), depth, got, want)
	}
}

func TestLoadIndexStore_NoStore(t *testing.T) {
	t.Parallel()
	if index, err := LoadIndexStore(t.Context(), filepath.Join(t.TempDir(), "gone"), IndexStoreScope{}); err == nil {
		t.Errorf("index = %v, want an error for a missing store", index)
	}
}

func TestLoadIndexStore_ProjectBehindSymlink(t *testing.T) {
	t.Parallel()
	path, store := indexSource(t, "struct Hoge {}\n")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(path), link); err != nil {
		t.Fatal(err)
	}
	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: link})
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{path, filepath.Join(link, "Hoge.swift")} {
		if got := cache.FileModuleName(spelling); got != "Hoge" {
			t.Errorf("FileModuleName(%q) = %q, want Hoge", spelling, got)
		}
	}
}

// Only the module of the app exists in the process that shows the preview.
func TestLoadIndexStore_PrefersTheAppForSharedFiles(t *testing.T) {
	t.Parallel()
	path, store := indexSource(t, "struct Hoge {}\n")
	for _, module := range []string{"AWidget", "ZWidget"} {
		indexFile(t, store, path, "-module-name", module)
	}
	for _, app := range []string{"Hoge", "ZWidget"} {
		cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: filepath.Dir(path), AppModule: app})
		if err != nil {
			t.Fatal(err)
		}
		if got := cache.FileModuleName(path); got != app {
			t.Errorf("module = %q, want that of the app %q", got, app)
		}
	}
}

// A project can lie in a subdirectory of the repository and use files next to it. Its build may
// record paths relative to that subdirectory.
func TestLoadIndexStore_ProjectBelowSourceRoot(t *testing.T) {
	t.Parallel()
	shared, store := indexSource(t, "struct Hoge {}\n")
	root := filepath.Dir(shared)
	project := filepath.Join(root, "App")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	app := writeTemp(t, project, "Fuga.swift", "struct Fuga {}\n")
	extension := writeTemp(t, project, "Fuga+Number.swift", "extension Fuga { var number: Int { 1 } }\n")
	indexFile(t, store, app, extension, "-file-prefix-map", project+"=.")

	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: root, WorkingDir: project})
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"Hoge": shared, "Fuga": app} {
		if got := cache.TypeFileMultiMap()[name]; !slices.Equal(got, []string{path}) {
			t.Errorf("%s is in %v, want %s", name, got, path)
		}
	}
	if got := cache.RelatedFiles(app); !slices.Equal(got, []string{extension}) {
		t.Errorf("files with other parts of Fuga = %q, want %s", got, extension)
	}
}

// A build only updates the units of the files and the architecture that it compiles.
func TestLoadIndexStore_IgnoresStaleUnits(t *testing.T) {
	t.Parallel()
	path, store := indexSource(t, "struct Hoge {\n    var title: String { \"\" }\n}\nstruct Removed {}\n")
	deleted := writeTemp(t, filepath.Dir(path), "Deleted.swift", "struct Deleted {}\n")
	indexFile(t, store, deleted)
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	writeTemp(t, filepath.Dir(path), "Hoge.swift", "struct Hoge {\n\n    var title: Substring { \"\" }\n}\n")
	indexFile(t, store, path)

	// Without a source root, which would hide the deleted file: Foundation resolves the path of the
	// temporary directory differently for files that do not exist.
	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{})
	if err != nil {
		t.Fatal(err)
	}
	if types := cache.TypeFileMultiMap(); len(types) != 1 || !slices.Equal(types["Hoge"], []string{path}) {
		t.Errorf("types = %v, want only Hoge", types)
	}
	if cache.FileData(deleted) != nil {
		t.Error("the index still describes the deleted file")
	}
	var lines []int32
	for _, typ := range cache.FileData(path).GetTypes() {
		for _, m := range typ.GetMembers() {
			if m.GetName() == "title" {
				lines = append(lines, m.GetLine())
			}
		}
	}
	if !slices.Equal(lines, []int32{3}) {
		t.Errorf("title is at lines %v, want only 3", lines)
	}
}

// An app and its watch app can share a package, so that one build compiles a file for both. But
// what is left of an architecture that is no longer built does not count.
func TestLoadIndexStore_KeepsEveryPlatform(t *testing.T) {
	t.Parallel()
	const source = `
struct Hoge {
    #if os(iOS)
    var phone: Hoge.Type
    #else
    var other: Hoge.Type
    #endif
}
`
	path, store := indexSource(t, source)
	sdk, err := exec.CommandContext(t.Context(), "xcrun", "--sdk", "iphonesimulator", "--show-sdk-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Without the standard library, whose module swiftc may have to build for each platform first.
	flags := []string{"-parse-stdlib", "-sdk", strings.TrimSpace(string(sdk)), "-target"}
	writeTemp(t, filepath.Dir(path), "Hoge.swift", strings.Replace(source, "phone", "stale", 1))
	indexFile(t, store, path, append(flags, "x86_64-apple-ios17.0-simulator")...)
	writeTemp(t, filepath.Dir(path), "Hoge.swift", source)
	indexFile(t, store, path, append(flags, "arm64-apple-ios18.0-simulator")...)

	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: filepath.Dir(path)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, typ := range cache.FileData(path).GetTypes() {
		for _, m := range typ.GetMembers() {
			if m.GetKind() == pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY {
				got = append(got, m.GetName())
			}
		}
	}
	slices.Sort(got)
	if want := []string{"other", "phone"}; !slices.Equal(got, want) {
		t.Errorf("properties = %q, want %q", got, want)
	}
}
