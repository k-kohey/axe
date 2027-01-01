package report

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/codegen"
)

var (
	red, green, blue = color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255}, color.RGBA{0, 0, 255, 255}
	white            = color.RGBA{255, 255, 255, 255}
)

// screen returns a PNG file of one color.
func screen(t *testing.T, width, height int, c color.Color, level png.CompressionLevel) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range width * height {
		img.Set(i%width, i/width, c)
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: level}).Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// writeManifest makes a JSON report with the given pictures.
func writeManifest(t *testing.T, dir, baseline string, blocks []fileBlocks, pictures map[string][]byte) (*fakeSimulators, error) {
	t.Helper()
	sims := &fakeSimulators{t: t}
	sims.picture = func(preview string) ([]byte, error) { return pictures[preview], nil }
	sims.show = func(_ context.Context, _ int, preview string) error {
		if pictures[preview] == nil {
			return &codegen.PreviewError{Message: "not available"}
		}
		return nil
	}
	return sims, sims.write(t.Context(), ReportOptions{Format: "json", Output: dir, Baseline: baseline, Concurrency: 1}, blocks)
}

func TestBaseline(t *testing.T) {
	t.Parallel()
	before := t.TempDir()
	baseline := map[string][]byte{
		"A.swift#0": screen(t, 2, 1, red, png.NoCompression),
		"A.swift#1": screen(t, 2, 1, green, png.NoCompression),
		"A.swift#2": screen(t, 2, 1, blue, png.NoCompression),
		"B.swift#0": screen(t, 2, 1, white, png.NoCompression),
	}
	if _, err := writeManifest(t, before, "", []fileBlocks{swiftFile("A.swift", "", "", "Dark"), swiftFile("B.swift", "")}, baseline); err != nil {
		t.Fatal(err)
	}

	after := t.TempDir()
	pictures := map[string][]byte{
		"A.swift#0": screen(t, 2, 1, red, png.BestCompression), // the same pixels in another file
		"A.swift#1": screen(t, 2, 1, white, png.BestCompression),
		"A.swift#2": screen(t, 1, 2, blue, png.BestCompression), // the same pixels in another shape
		"A.swift#3": screen(t, 2, 1, red, png.BestCompression),
		"B.swift#0": screen(t, 2, 1, white, png.BestCompression),
	}
	if _, err := writeManifest(t, after, before, []fileBlocks{swiftFile("A.swift", "", "", "Dark", "New"), swiftFile("B.swift", "")}, pictures); err != nil {
		t.Fatal(err)
	}

	want := []struct {
		line          int
		title         string
		image, before string
	}{
		{line: 20, title: "", image: "A.swift#1", before: "A.swift#1"},
		{line: 30, title: "Dark", image: "A.swift#2", before: "A.swift#2"},
		{line: 40, title: "New", image: "A.swift#3"},
	}
	entries := readManifest(t, after)
	if len(entries) != len(want) {
		t.Fatalf("the report lists %+v, want the changed and the new previews", entries)
	}
	for i, entry := range entries {
		if entry.Source != "A.swift" || entry.Line != want[i].line || entry.Title != want[i].title {
			t.Errorf("entry %d is %+v, want %+v", i, entry, want[i])
		}
		if readFile(t, filepath.Join(after, entry.Image)) != string(pictures[want[i].image]) {
			t.Errorf("entry %d has the wrong picture", i)
		}
		if want[i].before == "" {
			if entry.Before != "" {
				t.Errorf("entry %d is new, but has the picture %s in the baseline", i, entry.Before)
			}
			continue
		}
		if entry.Before == "" || readFile(t, filepath.Join(before, entry.Before)) != string(baseline[want[i].before]) {
			t.Errorf("entry %d is compared with the wrong picture, %q", i, entry.Before)
		}
	}
}

func TestBaseline_Invalid(t *testing.T) {
	t.Parallel()
	blocks := []fileBlocks{swiftFile("A.swift", "")}
	pictures := map[string][]byte{"A.swift#0": screen(t, 2, 1, red, png.NoCompression)}
	entry := func(image string) string {
		return fmt.Sprintf(`[{"source": "A.swift", "title": "", "image": %q}]`, image)
	}
	for name, breakIt := range map[string]func(dir, image string) error{
		"no manifest": func(dir, _ string) error { return os.Remove(filepath.Join(dir, manifestFile)) },
		"broken manifest": func(dir, _ string) error {
			return os.WriteFile(filepath.Join(dir, manifestFile), []byte("[{"), 0o600)
		},
		"picture elsewhere": func(dir, image string) error {
			if err := os.Rename(filepath.Join(dir, image), filepath.Join(dir, "secret.png")); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, manifestFile), []byte(entry("secret.png")), 0o600)
		},
		"picture of another type": func(dir, image string) error {
			name := reportAssetsDirName + "/picture.txt"
			if err := os.Rename(filepath.Join(dir, image), filepath.Join(dir, name)); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, manifestFile), []byte(entry(name)), 0o600)
		},
		"no picture":     func(dir, image string) error { return os.Remove(filepath.Join(dir, image)) },
		"broken picture": func(dir, image string) error { return os.WriteFile(filepath.Join(dir, image), []byte("x"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := t.TempDir()
			if _, err := writeManifest(t, before, "", blocks, pictures); err != nil {
				t.Fatal(err)
			}
			if err := breakIt(before, readManifest(t, before)[0].Image); err != nil {
				t.Fatal(err)
			}
			sims, err := writeManifest(t, t.TempDir(), before, blocks, pictures)
			if err == nil {
				t.Error("the report accepts the baseline")
			}
			if strings.Contains(name, "manifest") && sims.started > 0 {
				t.Error("the report captures everything before it reads the manifest")
			}
		})
	}
}

func TestManifest_Sources(t *testing.T) {
	root := newRepo(t, nil)
	source := filepath.Join(root, "App", "A.swift")
	writeFile(t, source, "")
	t.Chdir(filepath.Dir(source))
	causes := []string{"App/Card.swift", "Kit/Button.swift"}
	for name, tt := range map[string]struct {
		causes map[string][]string
		want   string
	}{
		"files of the user": {want: "A.swift"},
		// The GitHub Action looks the sources up in the list of files of the pull request.
		"affected files": {causes: map[string][]string{source: causes}, want: "App/A.swift"},
	} {
		sims := &fakeSimulators{t: t}
		r := report{
			opts:   ReportOptions{Format: "json", Output: t.TempDir()},
			blocks: []fileBlocks{{file: source, previews: swiftFile("", "").previews}},
			causes: tt.causes,
			out:    sims.outside(),
		}
		if err := r.write(t.Context()); err != nil {
			t.Fatal(err)
		}
		entries := readManifest(t, r.opts.Output)
		if len(entries) != 1 || entries[0].Source != tt.want {
			t.Fatalf("%s: manifest = %+v, want %s", name, entries, tt.want)
		}
		checkList(t, name+": causes", entries[0].Causes, tt.causes[source])
	}
}

// newRepo returns the path of a Git repository with the files in one commit, if there are any.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	isolateGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q")
	if len(files) == 0 {
		return root
	}
	for name, content := range files {
		writeFile(t, filepath.Join(root, name), content)
	}
	git(t, root, "add", ".")
	git(t, root, "commit", "-qm", "first")
	return root
}

// isolateGit makes Git look at the working directory only. Git hooks and "git rebase --exec" set
// GIT_DIR, and then even "git -C <dir> init" changes the repository that the tests run in.
func isolateGit(t *testing.T) {
	t.Helper()
	vars, err := exec.Command("git", "rev-parse", "--local-env-vars").Output()
	if err != nil {
		t.Fatal(err)
	}
	for name := range bytes.FieldsSeq(vars) {
		t.Setenv(string(name), "") // restores it after the test
		if err := os.Unsetenv(string(name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=axe", "-c", "user.email=axe@example.com"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBaseline_FailureDoesNotShiftTheOthers(t *testing.T) {
	t.Parallel()
	before := t.TempDir()
	baseline := map[string][]byte{"A.swift#0": screen(t, 2, 1, red, png.NoCompression), "A.swift#1": screen(t, 2, 1, green, png.NoCompression)}
	blocks := []fileBlocks{swiftFile("A.swift", "", "")}
	if _, err := writeManifest(t, before, "", blocks, baseline); err != nil {
		t.Fatal(err)
	}

	after := t.TempDir()
	if _, err := writeManifest(t, after, before, blocks, map[string][]byte{"A.swift#1": screen(t, 2, 1, blue, png.NoCompression)}); err == nil {
		t.Error("the report hides the failure from its caller")
	}
	entries := readManifest(t, after)
	if len(entries) != 1 || readFile(t, filepath.Join(before, entries[0].Before)) != string(baseline["A.swift#1"]) {
		t.Errorf("the second preview is not compared with its own picture: %+v", entries)
	}
}
