package report

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/analysis"
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/preview/build"
)

func TestSwiftChanges(t *testing.T) {
	root := newRepo(t, map[string]string{
		"App/A.swift": "a", "App/ビュー 1.swift": "b", "Kit/Committed.swift": "c", "Kit/Gone.swift": "d",
		"Kit/Old.swift": "e", "Kit/Same.swift": "f", "notes.txt": "g",
	})
	git(t, root, "tag", "base")
	writeFile(t, filepath.Join(root, "Kit/Committed.swift"), "new")
	git(t, root, "commit", "-qam", "second")
	writeFile(t, filepath.Join(root, "App/A.swift"), "new")
	writeFile(t, filepath.Join(root, "App/ビュー 1.swift"), "new")
	writeFile(t, filepath.Join(root, "notes.txt"), "new")
	writeFile(t, filepath.Join(root, "Staged.swift"), "new")
	git(t, root, "add", "Staged.swift")
	git(t, root, "mv", "Kit/Old.swift", "Kit/New.swift")
	writeFile(t, filepath.Join(root, "Untracked.swift"), "new")
	if err := os.Remove(filepath.Join(root, "Kit/Gone.swift")); err != nil {
		t.Fatal(err)
	}

	t.Chdir(filepath.Join(root, "App"))
	gotRoot, tracked, changed, err := swiftChanges(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot != root {
		t.Errorf("root = %s, want %s", gotRoot, root)
	}
	slices.Sort(tracked)
	slices.Sort(changed)
	checkList(t, "tracked", tracked, []string{"App/A.swift", "App/ビュー 1.swift", "Kit/Committed.swift", "Kit/Gone.swift", "Kit/New.swift", "Kit/Same.swift", "Staged.swift"})
	checkList(t, "changed", changed, []string{"App/A.swift", "App/ビュー 1.swift", "Kit/Committed.swift", "Kit/Gone.swift", "Kit/New.swift", "Kit/Old.swift", "Staged.swift"})
}

func TestReport_NothingAffected(t *testing.T) {
	t.Chdir(newRepo(t, map[string]string{"A.swift": "#Preview { Text(\"1\") }"}))
	for _, format := range []string{"json", "png"} {
		sims := &fakeSimulators{t: t}
		dir := filepath.Join(t.TempDir(), "report")
		if err := run(ReportOptions{Format: format, Output: dir, AffectedBy: "HEAD"}, sims.outside()); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if format == "json" {
			if got := readFile(t, filepath.Join(dir, "previews.json")); got != "[]\n" {
				t.Errorf("the manifest is %q, want an empty list", got)
			}
		} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s: the report writes something: %v", format, err)
		}
		if sims.planned != 0 {
			t.Errorf("%s: the report prepares %d simulators", format, sims.planned)
		}
	}
}

func TestReport_CannotCompareWithRevision(t *testing.T) {
	repo := newRepo(t, nil)
	t.Setenv("LC_ALL", "C")
	for name, dir := range map[string]string{"no such revision": repo, "no repository": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(dir)
			sims := &fakeSimulators{t: t}
			err := run(ReportOptions{Format: "json", Output: t.TempDir(), AffectedBy: "nowhere"}, sims.outside())
			if err == nil {
				t.Fatal("the report passes for one without affected previews")
			}
			if name == "no repository" && !strings.Contains(err.Error(), "not a git repository") {
				t.Errorf("error = %v, which does not say what Git says", err)
			}
		})
	}
}

// brokenXcode cannot build.
type brokenXcode struct{ err error }

func (x brokenXcode) FetchBuildSettings(context.Context, []string) ([]byte, error) { return nil, x.err }
func (x brokenXcode) Build(context.Context, []string) ([]byte, error)              { return nil, x.err }

func TestAffectedFiles_BuildFails(t *testing.T) {
	root := newRepo(t, map[string]string{"A.swift": ""})
	t.Chdir(root)
	writeFile(t, filepath.Join(root, "A.swift"), "new")
	cache := t.TempDir()
	dirs := build.ProjectDirs{Root: cache, Build: filepath.Join(cache, "build")}
	xcode := brokenXcode{errors.New("no such scheme")}
	_, _, err := affectedFiles(t.Context(), "HEAD", build.ProjectConfig{}, dirs, build.NewPreparer(build.ProjectConfig{}, dirs, false, xcode))
	if !errors.Is(err, xcode.err) {
		t.Errorf("error = %v, want that of the build", err)
	}
}

// source is a Swift file as the Index Store describes it.
type source struct {
	module  string // App if empty
	types   []string
	extends map[string][]string // types that it extends, with all that they conform to
	uses    []string            // types
	related []string            // files with other parts of its types or with members that it uses
	content string              // a preview if empty
}

func TestSelectAffected(t *testing.T) {
	t.Parallel()
	app := map[string]source{
		"Parent.swift":  {types: []string{"Parent"}, uses: []string{"Card"}},
		"Card.swift":    {types: []string{"Card"}, uses: []string{"Child"}, related: []string{"Style.swift"}},
		"Child.swift":   {types: []string{"Parent.Child"}, module: "Library"}, // nested in an extension of Parent
		"Style.swift":   {extends: map[string][]string{"Card": nil}, content: "extension Card {}"},
		"Comment.swift": {uses: []string{"Card"}, content: "// like #Preview { Card() }"},
		"Other.swift":   {types: []string{"Other", "Child"}},
		"Screen.swift":  {types: []string{"Screen"}, uses: []string{"New"}},
		"New.swift":     {types: []string{"New"}, uses: []string{"Label"}},
		"Label.swift":   {types: []string{"Label"}, content: "struct Label {}"},
		"Deleted.swift": {types: []string{"Deleted"}},
		"List.swift":    {uses: []string{"String", "Color"}},
		"Brand.swift":   {uses: []string{"Color"}, related: []string{"Colors.swift"}},
		"Colors.swift":  {extends: map[string][]string{"Color": nil}, related: []string{"Palette.swift"}, content: "extension Color {}"},
		"Palette.swift": {extends: map[string][]string{"Color": nil}, content: "extension Color {}"},
		"ID.swift":      {extends: map[string][]string{"String": {"Identifiable"}}, content: "extension String: Identifiable {}"},
	}
	for name, tt := range map[string]struct {
		changed  []string
		settings build.Settings
		want     map[string][]string // causes by file
	}{
		"the file of the preview": {
			changed: []string{"Parent.swift"},
			want:    map[string][]string{"Parent.swift": {"Parent.swift"}},
		},
		"through another view, in a package": {
			changed: []string{"Child.swift"},
			want:    map[string][]string{"Parent.swift": {"Child.swift"}, "Card.swift": {"Child.swift"}},
		},
		"an extension": {
			changed: []string{"Style.swift", "Unknown.swift"},
			want:    map[string][]string{"Parent.swift": {"Style.swift"}, "Card.swift": {"Style.swift"}},
		},
		"an extension of a type that many files use": {
			changed: []string{"Colors.swift"},
			want:    map[string][]string{"Brand.swift": {"Colors.swift"}},
		},
		"an extension that only another extension uses": {
			changed: []string{"Palette.swift"},
			want:    map[string][]string{"Brand.swift": {"Palette.swift"}},
		},
		"a conformance, whose use has no name": {
			changed: []string{"ID.swift"},
			want:    map[string][]string{"List.swift": {"ID.swift"}},
		},
		"a type of the same name": {
			changed: []string{"Other.swift"},
			want:    map[string][]string{"Parent.swift": {"Other.swift"}, "Card.swift": {"Other.swift"}, "Other.swift": {"Other.swift"}},
		},
		"through a file that is not in Git yet": {
			changed: []string{"Label.swift"},
			want:    map[string][]string{"Screen.swift": {"Label.swift"}},
		},
		"a deleted file": {
			changed: []string{"Deleted.swift"},
			want:    map[string][]string{},
		},
		"nothing": {
			changed: []string{"Comment.swift"},
			want:    map[string][]string{},
		},
		// Build info names the files of the app, whose modules do not have to be called like it.
		"with build info": {
			changed:  []string{"Child.swift"},
			settings: build.Settings{ModuleName: "HogeApp", SourceModules: map[string]string{"Parent.swift": "App", "Child.swift": "Library"}},
			want:     map[string][]string{"Parent.swift": {"Child.swift"}, "Child.swift": {"Child.swift"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, tracked, cache := writeSources(t, app)
			tracked = slices.DeleteFunc(tracked, func(name string) bool { return name == "New.swift" })
			// Git lists it until the deletion is staged, and the index may still know it.
			if err := os.Remove(filepath.Join(root, "Deleted.swift")); err != nil {
				t.Fatal(err)
			}
			settings := tt.settings
			if settings.ModuleName == "" {
				settings.ModuleName = "App"
			}
			modules := map[string]string{}
			for name, module := range settings.SourceModules {
				modules[filepath.Join(root, name)] = module
			}
			settings.SourceModules = modules

			blocks, causes, err := selectAffected(t.Context(), root, tracked, tt.changed, cache, &settings)
			if err != nil {
				t.Fatal(err)
			}
			if len(blocks) != len(tt.want) || len(causes) != len(tt.want) {
				t.Errorf("selected %v because of %v, want %v", blocks, causes, tt.want)
			}
			for _, fb := range blocks {
				name := filepath.Base(fb.file)
				checkList(t, "causes of "+name, causes[fb.file], tt.want[name])
				if len(fb.previews) != 1 {
					t.Errorf("%s has %d previews, want 1", name, len(fb.previews))
				}
			}
		})
	}
}

func TestSelectAffected_AppIsNotIndexed(t *testing.T) {
	t.Parallel()
	root, tracked, cache := writeSources(t, map[string]source{"A.swift": {module: "Widget"}})
	for name, settings := range map[string]*build.Settings{
		"other module": {ModuleName: "App"},
		"no index":     {ModuleName: "App", SourceModules: map[string]string{filepath.Join(root, "B.swift"): "App"}},
	} {
		writeFile(t, filepath.Join(root, "B.swift"), "")
		if _, _, err := selectAffected(t.Context(), root, append(tracked, "B.swift"), tracked, cache, settings); err == nil {
			t.Errorf("%s: the report passes for one without affected previews", name)
		}
	}
}

// writeSources returns the directory with the files, their names and their index.
func writeSources(t *testing.T, sources map[string]source) (string, []string, *analysis.IndexStoreCache) {
	t.Helper()
	root := t.TempDir()
	files := map[string]*pb.IndexFileData{}
	types := map[string][]string{}
	names := slices.Sorted(maps.Keys(sources))
	for _, name := range names {
		src := sources[name]
		if src.content == "" {
			src.content = "import SwiftUI\n#Preview { Text(\"demo\") }"
		}
		if src.module == "" {
			src.module = "App"
		}
		path := filepath.Join(root, name)
		writeFile(t, path, src.content)
		files[path] = &pb.IndexFileData{FilePath: path, ModuleName: src.module, ReferencedTypeNames: src.uses}
		for _, typ := range src.types {
			files[path].Types = append(files[path].Types, &pb.IndexTypeInfo{Name: typ})
			name := typ[strings.LastIndex(typ, ".")+1:]
			files[path].DefinedTypeNames = append(files[path].DefinedTypeNames, name)
			types[name] = []string{path} // one file of a name wins
		}
		for typ, inherited := range src.extends {
			files[path].Types = append(files[path].Types, &pb.IndexTypeInfo{Name: typ, InheritedTypes: inherited})
		}
		for _, related := range src.related {
			files[path].RelatedFiles = append(files[path].RelatedFiles, filepath.Join(root, related))
		}
	}
	return root, names, analysis.NewIndexStoreCache(files, types)
}

func TestSwiftChanges_UnfinishedMerge(t *testing.T) {
	root := newRepo(t, map[string]string{"A.swift": "a", "B.swift": "b"})
	git(t, root, "checkout", "-qb", "theirs")
	writeFile(t, filepath.Join(root, "A.swift"), "theirs")
	git(t, root, "commit", "-qam", "theirs")
	git(t, root, "checkout", "-q", "-")
	writeFile(t, filepath.Join(root, "A.swift"), "ours")
	git(t, root, "commit", "-qam", "ours")
	if err := exec.Command("git", "-C", root, "merge", "-q", "theirs").Run(); err == nil {
		t.Fatal("the merge has no conflict")
	}
	writeFile(t, filepath.Join(root, "A.swift"), "resolved, but not added")

	t.Chdir(root)
	_, tracked, changed, err := swiftChanges(t.Context(), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	checkList(t, "tracked", tracked, []string{"A.swift", "B.swift"})
	checkList(t, "changed", changed, []string{"A.swift"})
}
