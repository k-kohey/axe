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
	libPath := xcodeToolchainLibPath()
	if libPath == "" {
		t.Skip("xcode-select not available; skipping")
	}

	if _, err := os.Stat(libPath); os.IsNotExist(err) {
		t.Errorf("xcodeToolchainLibPath() = %q, but directory does not exist", libPath)
	}
}

func TestIndexReaderCommandRunsInSourceRoot(t *testing.T) {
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
}
`)
	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: filepath.Dir(path)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, typ := range cache.FileData(path).GetTypes() {
		for _, m := range typ.GetMembers() {
			if strings.Contains(m.GetName(), "etter:") || strings.HasPrefix(m.GetName(), "didSet:") {
				continue // the reader lists accessors as methods of their property
			}
			if m.GetIsComputed() || m.GetKind() == pb.MemberKind_MEMBER_KIND_INSTANCE_METHOD {
				got = append(got, typ.GetName()+"."+m.GetName())
			}
		}
	}
	slices.Sort(got)
	if want := []string{"P.name", "X.Card.name", "X.Y.Card.name", "X.Y.Card.rename()"}; !slices.Equal(got, want) {
		t.Errorf("computed properties and methods = %q, want %q", got, want)
	}
}

func TestLoadIndexStore_ProjectBehindSymlink(t *testing.T) {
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
	shared, store := indexSource(t, "struct Hoge {}\n")
	root := filepath.Dir(shared)
	project := filepath.Join(root, "App")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	app := writeTemp(t, project, "Fuga.swift", "struct Fuga {}\n")
	indexFile(t, store, app, "-file-prefix-map", project+"=.")

	cache, err := LoadIndexStore(t.Context(), store, IndexStoreScope{SourceRoot: root, WorkingDir: project})
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"Hoge": shared, "Fuga": app} {
		if got := cache.TypeFileMultiMap()[name]; !slices.Equal(got, []string{path}) {
			t.Errorf("%s is in %v, want %s", name, got, path)
		}
	}
}

// A build only updates the units of the files and the architecture that it compiles.
func TestLoadIndexStore_IgnoresStaleUnits(t *testing.T) {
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
	const source = `
struct Hoge {
    #if os(iOS)
    var phone = 1
    #else
    var other = 1
    #endif
}
`
	path, store := indexSource(t, source)
	sdk, err := exec.CommandContext(t.Context(), "xcrun", "--sdk", "iphonesimulator", "--show-sdk-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"-sdk", strings.TrimSpace(string(sdk)), "-target"}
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
