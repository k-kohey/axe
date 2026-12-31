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
	cmd := indexReaderCommand(context.Background(), "/bin/reader", "/idx", root)
	if cmd.Dir != root {
		t.Errorf("Dir = %q, want %q", cmd.Dir, root)
	}
	if want := []string{"/bin/reader", "/idx", "--source-root", root}; !slices.Equal(cmd.Args, want) {
		t.Errorf("Args = %v, want %v", cmd.Args, want)
	}

	cmd = indexReaderCommand(context.Background(), "/bin/reader", "/idx", "")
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
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "xcrun", "swiftc", "-emit-module", "-emit-module-path", filepath.Join(root, "Hoge.swiftmodule"),
		"-module-name", "Hoge", "-parse-as-library", "-Xfrontend", "-enable-implicit-dynamic", "-index-store-path", store, path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fixture: %v\n%s", err, out)
	}
	return path, store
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
	cache, err := LoadIndexStore(t.Context(), store, filepath.Dir(path))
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
	cache, err := LoadIndexStore(t.Context(), store, link)
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{path, filepath.Join(link, "Hoge.swift")} {
		if got := cache.FileModuleName(spelling); got != "Hoge" {
			t.Errorf("FileModuleName(%q) = %q, want Hoge", spelling, got)
		}
	}
}
