package report

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

var updateGolden = flag.Bool("update", false, "update golden files")

const goldenVersion = "abc1234"

// assertGolden compares got against the golden file at path.
// If -update is set, it writes got to the golden file instead.
func assertGolden(t *testing.T, goldenPath string, got string) {
	t.Helper()
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("creating golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, []byte(got), 0o644); err != nil {
			t.Fatalf("updating golden file: %v", err)
		}
		return
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("reading golden file %s: %v (run with -update to create)", goldenPath, err)
	}
	if string(want) != got {
		// Find first difference for a useful error message.
		wantLines := strings.Split(string(want), "\n")
		gotLines := strings.Split(got, "\n")
		for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
			var wl, gl string
			if i < len(wantLines) {
				wl = wantLines[i]
			}
			if i < len(gotLines) {
				gl = gotLines[i]
			}
			if wl != gl {
				t.Fatalf("golden mismatch in %s at line %d:\n  want: %q\n  got:  %q",
					filepath.Base(goldenPath), i+1, wl, gl)
			}
		}
		t.Fatalf("golden mismatch in %s (different lengths: want %d lines, got %d lines)",
			filepath.Base(goldenPath), len(wantLines), len(gotLines))
	}
}

const onePreview = "import SwiftUI\n#Preview { Text(\"1\") }\n"

// Without the line, the error is that the file lacks the previews that the user can see in it.
func TestRun_NamesTheLineThatHidesPreviews(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "A.swift")
	writeFile(t, source, "import SwiftUI\nlet text = \"\"\"\n#Preview { Text(1) }")
	err := run(ReportOptions{Output: t.TempDir(), Files: []string{source}}, (&fakeSimulators{t: t}).outside())
	if err == nil || !strings.Contains(err.Error(), "no #Preview") || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("err = %v, want one that names line 3", err)
	}
}

func TestRun_Format(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "A.swift")
	writeFile(t, source, onePreview)
	for format, want := range map[string]string{
		"":       "A--preview-0.png",
		"PNG":    "A--preview-0.png",
		"md":     "axe_swiftui_preview_report.md",
		" HTML ": "axe_swiftui_preview_report.html",
		"json":   "previews.json",
	} {
		dir := t.TempDir()
		sims := &fakeSimulators{t: t}
		if err := run(ReportOptions{Format: format, Output: dir, Files: []string{source}}, sims.outside()); err != nil {
			t.Errorf("format %q: %v", format, err)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
			t.Errorf("format %q: %v", format, err)
		}
		sims.checkStopped()
	}
}

// What cannot work is rejected before the app is built.
func TestRun_Rejects(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	for name, content := range map[string]string{
		"A.swift": onePreview, "other/A.swift": onePreview, "Two.swift": onePreview + onePreview,
		"None.swift": "import SwiftUI\n", "A.txt": onePreview, "base/previews.json": "[]", "out/previews.json": "[]",
	} {
		writeFile(t, path(name), content)
	}

	valid := ReportOptions{Format: "json", Output: path("out"), Files: []string{path("A.swift")}, Baseline: path("base")}
	if err := run(valid, (&fakeSimulators{t: t}).outside()); err != nil {
		t.Fatalf("the options are not valid to begin with: %v", err)
	}
	for name, change := range map[string]func(*ReportOptions){
		"unknown format":                func(o *ReportOptions) { o.Format, o.Baseline = "gif", "" },
		"baseline for md":               func(o *ReportOptions) { o.Format = "md" },
		"no baseline at the path":       func(o *ReportOptions) { o.Baseline = path("nowhere") },
		"baseline would be overwritten": func(o *ReportOptions) { o.Output = dir + "/other/../base" },
		"no Swift file":                 func(o *ReportOptions) { o.Files = []string{path("A.txt")} },
		"no such file":                  func(o *ReportOptions) { o.Files = []string{path("A.swift"), path("B.swift")} },
		"file without previews":         func(o *ReportOptions) { o.Files = []string{path("A.swift"), path("None.swift")} },
		"document without output":       func(o *ReportOptions) { o.Output = " " },
		"document in a file":            func(o *ReportOptions) { o.Output = path("A.txt") },
		"document below a file":         func(o *ReportOptions) { o.Output = path("A.txt/out") },
		"two pictures in one file": func(o *ReportOptions) {
			o.Format, o.Baseline, o.Output, o.Files = "png", "", path("a.png"), []string{path("Two.swift")}
		},
		"two files in one file": func(o *ReportOptions) {
			o.Format, o.Baseline, o.Output, o.Files = "png", "", path("a.png"), []string{path("A.swift"), path("other/A.swift")}
		},
		"pictures overwrite each other": func(o *ReportOptions) {
			o.Format, o.Baseline, o.Files = "png", "", []string{path("A.swift"), path("other/A.swift")}
		},
		"pictures in a folder below a file": func(o *ReportOptions) { o.Format, o.Baseline, o.Output = "png", "", path("A.txt/out") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := valid
			change(&opts)
			sims := &fakeSimulators{t: t}
			if err := run(opts, sims.outside()); err == nil {
				t.Error("the report accepts the options")
			}
			if sims.planned != 0 {
				t.Error("the report prepares simulators first")
			}
		})
	}
}

func TestReport_PNGPaths(t *testing.T) {
	t.Parallel()
	one, two := []fileBlocks{swiftFile("A.swift", "")}, []fileBlocks{swiftFile("A.swift", "", ""), swiftFile("B.swift", "")}
	for name, tt := range map[string]struct {
		output string
		blocks []fileBlocks
		want   map[string]string
	}{
		"file in a new folder":       {"new/shot.png", one, map[string]string{"new/shot.png": "A.swift#0"}},
		"existing file":              {"old.png", one, map[string]string{"old.png": "A.swift#0"}},
		"new folder":                 {"new", one, map[string]string{"new/A--preview-0.png": "A.swift#0"}},
		"existing folder with a dot": {"v1.0", two, map[string]string{"v1.0/A--preview-0.png": "A.swift#0", "v1.0/A--preview-1.png": "A.swift#1", "v1.0/B--preview-0.png": "B.swift#0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "old.png"), "old")
			if err := os.Mkdir(filepath.Join(dir, "v1.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			sims := &fakeSimulators{t: t}
			if err := sims.write(t.Context(), ReportOptions{Format: "png", Output: filepath.Join(dir, tt.output)}, tt.blocks); err != nil {
				t.Fatal(err)
			}
			for path, want := range tt.want {
				if got := readFile(t, filepath.Join(dir, path)); got != want {
					t.Errorf("%s shows %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestReport_SameFileName(t *testing.T) {
	t.Parallel()
	a, b := swiftFile("a/V.swift", ""), swiftFile("b/V.swift", "")
	dir, pictures := t.TempDir(), 0
	sims := &fakeSimulators{t: t}
	sims.picture = func(string) ([]byte, error) { pictures++; return []byte(strconv.Itoa(pictures)), nil }
	if err := sims.write(t.Context(), ReportOptions{Format: "md", Output: dir, Concurrency: 1}, []fileBlocks{a, a, b}); err != nil {
		t.Fatal(err)
	}
	checkList(t, "pictures", readDocument(t, dir).captured, []string{"1", "2", "3"})
}

func TestReport_CannotWrite(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ format, path string }{
		"picture":               {"png", "A--preview-0.png"},
		"picture of a document": {"md", filepath.Join(reportAssetsDirName, reportAssetName("/src/A.swift", 0))},
		"document":              {"md", markdownReportFileName},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, tt.path), 0o755); err != nil { // in the way
				t.Fatal(err)
			}
			sims := &fakeSimulators{t: t, opened: func(string) { t.Error("the report opens without being written") }}
			if err := sims.write(t.Context(), ReportOptions{Format: tt.format, Output: dir}, []fileBlocks{swiftFile("A.swift", "")}); err == nil {
				t.Error("the report hides that it could not be written")
			}
			sims.checkStopped()
		})
	}
}

func TestReport_Version(t *testing.T) {
	version := func(t *testing.T) string {
		var md string
		synctest.Test(t, func(t *testing.T) {
			dir := t.TempDir()
			if err := (&fakeSimulators{t: t}).write(t.Context(), ReportOptions{Format: "md", Output: dir}, []fileBlocks{swiftFile("A.swift", "")}); err != nil {
				t.Fatal(err)
			}
			md = readFile(t, filepath.Join(dir, markdownReportFileName))
		})
		return md
	}
	t.Run("in a repository", func(t *testing.T) {
		repo := newRepo(t, map[string]string{"A.swift": ""})
		t.Chdir(repo)
		head := readFile(t, filepath.Join(repo, ".git", strings.TrimSpace(strings.TrimPrefix(readFile(t, filepath.Join(repo, ".git", "HEAD")), "ref: "))))
		if md := version(t); !strings.Contains(md, "_"+head[:7]) {
			t.Errorf("the report does not name the commit %s:\n%s", head, md)
		}
	})
	t.Run("elsewhere", func(t *testing.T) {
		isolateGit(t)
		t.Chdir(t.TempDir())
		if md, now := version(t), time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Local().Format(time.RFC3339); !strings.Contains(md, "_"+now+"_") {
			t.Errorf("the report does not name the time %s:\n%s", now, md)
		}
	})
}

func TestResolveSourceDisplay(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ file, cwd, want string }{
		{"/project/Sources/A.swift", "/project", "Sources/A.swift"},
		{"/project2/Sources/A.swift", "/project", "A.swift"}, // no path that means nothing to others
		{"/project/Sources/A.swift", "", "A.swift"},
	} {
		if got := resolveSourceDisplay(tt.file, tt.cwd); got != tt.want {
			t.Errorf("resolveSourceDisplay(%q, %q) = %q, want %q", tt.file, tt.cwd, got, tt.want)
		}
	}
}

func TestRender_Escapes(t *testing.T) {
	t.Parallel()
	captures := []reportCapture{{file: "/src/<b>A<b>.swift", title: "<img onerror=alert(1)>", imageRef: "a.png"}}
	failures := []captureFailure{{file: "/src/A.swift", title: "A|B\nC", err: errors.New("x|y\nBinding<String>")}}

	md, err := renderMarkdownReport(captures, failures, "", goldenVersion)
	if err != nil {
		t.Fatal(err)
	}
	// Without the escape, a Markdown viewer takes <String> for a tag and does not show it.
	if row := "| `A.swift` | 0 — A\\|B C | x\\|y Binding&lt;String> |\n"; !strings.Contains(md, row) {
		t.Errorf("the table does not show the failure:\n%s", md)
	}
	if strings.Contains(md, "<img onerror") || strings.Contains(md, `alt="<b>`) {
		t.Errorf("HTML of the app gets into the Markdown report:\n%s", md)
	}

	html, err := renderHTMLReport(captures, failures, "", goldenVersion)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"<b>A", "<img onerror", "Binding<String>"} {
		if strings.Contains(html, tag) {
			t.Errorf("%q of the app gets into the HTML report", tag)
		}
	}
	if !strings.Contains(html, "&lt;img onerror=alert(1)&gt;") {
		t.Error("the HTML report lacks the title")
	}
}

// --- Golden file tests ---
// Run with -update to regenerate: go test ./internal/preview/report/ -run Golden -update

func goldenSingleCaptures() []reportCapture {
	return []reportCapture{
		{
			file:      "/project/Sources/HogeView.swift",
			index:     0,
			title:     "Dark Mode",
			startLine: 12,
			imageRef:  reportAssetsDirName + "/HogeView--aabbccdd--preview-0.png",
		},
	}
}

func goldenMultipleCaptures() []reportCapture {
	return []reportCapture{
		{
			file:      "/project/Sources/HogeView.swift",
			index:     0,
			title:     "",
			startLine: 8,
			imageRef:  reportAssetsDirName + "/HogeView--aabbccdd--preview-0.png",
		},
		{
			file:      "/project/Sources/HogeView.swift",
			index:     1,
			title:     "Dark Mode",
			startLine: 20,
			imageRef:  reportAssetsDirName + "/HogeView--aabbccdd--preview-1.png",
		},
		{
			file:      "/project/Sources/FugaView.swift",
			index:     0,
			title:     "Fuga",
			startLine: 11,
			imageRef:  reportAssetsDirName + "/FugaView--11223344--preview-0.png",
		},
	}
}

func goldenFailures() []captureFailure {
	return []captureFailure{
		{file: "/project/Sources/HogeView.swift", index: 2, title: "Broken", startLine: 30, err: fmt.Errorf("simulator timeout")},
	}
}

func TestGolden(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		captures []reportCapture
		failures []captureFailure
	}{
		"single":        {captures: goldenSingleCaptures()},
		"multiple":      {captures: goldenMultipleCaptures()},
		"with_failures": {captures: goldenMultipleCaptures(), failures: goldenFailures()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			md, err := renderMarkdownReport(tt.captures, tt.failures, "/project", goldenVersion)
			if err != nil {
				t.Fatal(err)
			}
			assertGolden(t, filepath.Join("testdata", "golden_md_"+name+".md"), md)
			html, err := renderHTMLReport(tt.captures, tt.failures, "/project", goldenVersion)
			if err != nil {
				t.Fatal(err)
			}
			assertGolden(t, filepath.Join("testdata", "golden_html_"+name+".html"), html)
		})
	}
}
