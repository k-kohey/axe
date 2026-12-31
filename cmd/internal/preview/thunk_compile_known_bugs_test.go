package preview

// Known bugs in thunk generation.
//
// Each test documents a specific bug that currently exists.
// Assertions verify the bug IS present (tests PASS in current broken state).
// When a bug is fixed, the corresponding test will FAIL — update the assertion
// to verify correct behavior and remove the TODO.
//
// See docs/thunk-generation-limits.md for architectural analysis.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// typecheckThunks runs swiftc -typecheck and returns the error (nil if success).
// Unlike typecheckGeneratedThunks, this does NOT call t.Error on failure.
func typecheckThunks(t *testing.T, thunkPaths []string, moduleDir, moduleName, sdk string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	args := []string{
		"xcrun", "swiftc",
		"-typecheck",
		"-sdk", sdk,
		"-target", compileTestTarget,
		"-enable-testing",
		"-I", moduleDir,
		"-module-name", moduleName + "_PreviewReplacement_Test_0",
		"-parse-as-library",
		"-Xfrontend", "-disable-previous-implementation-calls-in-dynamic-replacements",
		"-Xfrontend", "-enable-private-imports",
	}
	args = append(args, thunkPaths...)

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return &thunkTypecheckError{output: string(out), err: err}
	}
	return nil
}

type thunkTypecheckError struct {
	output string
	err    error
}

func (e *thunkTypecheckError) Error() string {
	return e.output
}

// generateThunksForTest generates thunks without typechecking.
// Returns thunkPaths, moduleDir, or calls t.Fatal on setup failure.
func generateThunksForTest(t *testing.T, sdk string, sources map[string]string, target string) (thunkPaths []string, moduleDir string) {
	t.Helper()

	parseDir := t.TempDir()
	moduleSrcDir := t.TempDir()

	for name, src := range sources {
		writeFixtureFile(t, parseDir, name, src)
	}

	var moduleSrcPaths []string
	for name, src := range sources {
		stripped := stripPreviewBlocks(src)
		moduleSrcPaths = append(moduleSrcPaths, writeFixtureFile(t, moduleSrcDir, name, stripped))
	}
	var cache *analysis.IndexStoreCache
	moduleDir, cache = buildFixtureModule(t, moduleSrcPaths, compileTestModuleName, sdk)

	targetPath := filepath.Join(parseDir, target)
	thunkDir := filepath.Join(t.TempDir(), "thunk")

	remappedFiles := make(map[string]*pb.IndexFileData)
	for name := range sources {
		parsePath := filepath.Join(parseDir, name)
		modulePath := filepath.Join(moduleSrcDir, name)
		if data := cache.FileData(modulePath); data != nil {
			remappedFiles[parsePath] = data
		}
	}
	remappedCache := analysis.NewIndexStoreCache(remappedFiles, map[string][]string{})

	var files []analysis.FileThunkData
	for name := range sources {
		path := filepath.Join(parseDir, name)
		parse := analysis.DependencyFile
		if name == target {
			parse = analysis.SourceFile
		}
		file, err := parse(path, remappedCache, "")
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}

	thunkPaths = generateTestThunks(t, files, thunkDir, targetPath)
	return thunkPaths, moduleDir
}

// thunkContains checks if any per-file thunk contains the given substring.
func thunkContains(t *testing.T, thunkPaths []string, substr string) bool {
	t.Helper()
	for _, p := range thunkPaths {
		if !isPerFileThunk(p) {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), substr) {
			return true
		}
	}
	return false
}

// thunkContainsCount counts occurrences of substr across all per-file thunks.
func thunkContainsCount(t *testing.T, thunkPaths []string, substr string) int {
	t.Helper()
	count := 0
	for _, p := range thunkPaths {
		if !isPerFileThunk(p) {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		count += strings.Count(string(data), substr)
	}
	return count
}

// ============================================================
// Category D: thunk のスコープ再現の不完全性
//
// @_private(sourceFile:) の basename 制約、import のユニオン化未対応、
// extension-only ファイルの SourceFile 要件不適合。
//
// TODO(D-1): VFS overlay で仮想 basename を一意化する（要検証）。
//            暫定策として basename 衝突の検出と早期警告を実装。
// TODO(D-2): SourceFile の要件を緩和し、#Preview があれば受け入れる。
// TODO(D-3): import をターゲット+依存ファイルのユニオンにする。
// ============================================================

func TestKnownBug_SameBasenameDifferentDirs(t *testing.T) {
	sdk := simulatorSDKPath(t)

	fixtureA := `import SwiftUI

private struct LocalStyle {
    var color: Color { .blue }
}

struct ItemViewA: View {
    var styled: Color { LocalStyle().color }
    var body: some View {
        Text("A").foregroundColor(styled)
    }
}
`
	fixtureB := `import SwiftUI

private struct LocalStyle {
    var color: Color { .red }
}

struct ItemViewB: View {
    var styled: Color { LocalStyle().color }
    var body: some View {
        Text("B").foregroundColor(styled)
    }
}
`
	fixtureTarget := `import SwiftUI

struct SameBaseHost: View {
    var body: some View {
        VStack {
            ItemViewA()
            ItemViewB()
        }
    }
}

#Preview {
    SameBaseHost()
}
`

	// Set up two "ItemView.swift" files in different directories.
	parseDir := t.TempDir()
	dirA := filepath.Join(parseDir, "featureA")
	dirB := filepath.Join(parseDir, "featureB")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	srcA := filepath.Join(dirA, "ItemView.swift")
	srcB := filepath.Join(dirB, "ItemView.swift")
	srcTarget := filepath.Join(parseDir, "SameBaseHost.swift")
	if err := os.WriteFile(srcA, []byte(fixtureA), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcB, []byte(fixtureB), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcTarget, []byte(fixtureTarget), 0o644); err != nil {
		t.Fatal(err)
	}

	moduleSrcDir := t.TempDir()
	modA := writeFixtureFile(t, moduleSrcDir, "ItemViewA.swift", stripPreviewBlocks(fixtureA))
	modB := writeFixtureFile(t, moduleSrcDir, "ItemViewB.swift", stripPreviewBlocks(fixtureB))
	modTarget := writeFixtureFile(t, moduleSrcDir, "SameBaseHost.swift", stripPreviewBlocks(fixtureTarget))
	moduleDir, cache := buildFixtureModule(t, []string{modA, modB, modTarget}, compileTestModuleName, sdk)

	remappedFiles := make(map[string]*pb.IndexFileData)
	if d := cache.FileData(modA); d != nil {
		remappedFiles[srcA] = d
	}
	if d := cache.FileData(modB); d != nil {
		remappedFiles[srcB] = d
	}
	if d := cache.FileData(modTarget); d != nil {
		remappedFiles[srcTarget] = d
	}
	remappedCache := analysis.NewIndexStoreCache(remappedFiles, map[string][]string{})

	fileA, err := analysis.DependencyFile(srcA, remappedCache, "")
	if err != nil {
		t.Fatal(err)
	}
	fileB, err := analysis.DependencyFile(srcB, remappedCache, "")
	if err != nil {
		t.Fatal(err)
	}
	fileTarget, err := analysis.SourceFile(srcTarget, remappedCache, "")
	if err != nil {
		t.Fatal(err)
	}

	files := []analysis.FileThunkData{fileA, fileB, fileTarget}

	thunkDir := filepath.Join(t.TempDir(), "thunk")
	thunkPaths := generateTestThunks(t, files, thunkDir, srcTarget)

	// BUG: 両方の thunk が @_private(sourceFile: "ItemView.swift") を使用
	// → 同名 private 型 LocalStyle が衝突してコンパイルエラー
	tcErr := typecheckThunks(t, thunkPaths, moduleDir, compileTestModuleName, sdk)
	if tcErr == nil {
		t.Fatal("Bug fixed: same-basename files no longer cause compile error. Update this test.")
	}
	t.Logf("Expected compile error: %v", tcErr)
}
