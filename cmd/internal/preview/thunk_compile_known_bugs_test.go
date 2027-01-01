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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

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
	t.Parallel()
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
	out, err := typecheckThunks(t, thunkPaths, moduleDir)
	if err == nil {
		t.Fatal("Bug fixed: same-basename files no longer cause compile error. Update this test.")
	}
	if !strings.Contains(string(out), "LocalStyle") {
		t.Errorf("expected an error about the private type, got:\n%s", out)
	}
}
