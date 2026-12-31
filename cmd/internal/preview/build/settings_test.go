package build

import (
	"slices"
	"testing"
)

func TestSettingsClone_DeepCopySlices(t *testing.T) {
	t.Parallel()

	orig := &Settings{
		ModuleName:          "TestModule",
		ExtraIncludePaths:   []string{"/I/orig"},
		ExtraFrameworkPaths: []string{"/F/orig"},
		ExtraModuleMapFiles: []string{"/M/orig.modulemap"},
		SwiftFlags:          []string{"-DORIG"},
	}

	clone := orig.Clone()
	if clone == orig {
		t.Fatal("Clone returned the same pointer")
	}

	clone.ExtraIncludePaths[0] = "/I/clone"
	clone.ExtraFrameworkPaths[0] = "/F/clone"
	clone.ExtraModuleMapFiles[0] = "/M/clone.modulemap"

	clone.SwiftFlags[0] = "-DCLONE"

	clone.ExtraIncludePaths = append(clone.ExtraIncludePaths, "/I/clone2")
	clone.ExtraFrameworkPaths = append(clone.ExtraFrameworkPaths, "/F/clone2")
	clone.ExtraModuleMapFiles = append(clone.ExtraModuleMapFiles, "/M/clone2.modulemap")

	if got := orig.ExtraIncludePaths[0]; got != "/I/orig" {
		t.Fatalf("orig include path mutated: got %q", got)
	}
	if got := orig.ExtraFrameworkPaths[0]; got != "/F/orig" {
		t.Fatalf("orig framework path mutated: got %q", got)
	}
	if got := orig.ExtraModuleMapFiles[0]; got != "/M/orig.modulemap" {
		t.Fatalf("orig modulemap path mutated: got %q", got)
	}
	if got := orig.SwiftFlags[0]; got != "-DORIG" {
		t.Fatalf("orig swift flags mutated: got %q", got)
	}
	if len(orig.ExtraIncludePaths) != 1 || len(orig.ExtraFrameworkPaths) != 1 || len(orig.ExtraModuleMapFiles) != 1 {
		t.Fatalf("orig slice lengths mutated: include=%d framework=%d modulemap=%d",
			len(orig.ExtraIncludePaths), len(orig.ExtraFrameworkPaths), len(orig.ExtraModuleMapFiles))
	}
}

func TestBuildInfoSettings_SwiftFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args, want []string
	}{
		{"conditions", []string{"-DDEBUG", "-D", "HOGE"}, []string{"-DDEBUG", "-D", "HOGE"}},
		{"bare slash regex", []string{"-enable-bare-slash-regex"}, []string{"-enable-bare-slash-regex"}},
		{
			"language features",
			[]string{"-enable-upcoming-feature", "ExistentialAny", "-Xfrontend", "-enable-experimental-feature", "-Xfrontend", "Hoge"},
			[]string{"-enable-upcoming-feature", "ExistentialAny", "-enable-experimental-feature", "Hoge"},
		},
		{"default isolation", []string{"-default-isolation", "MainActor"}, []string{"-default-isolation", "MainActor"}},
		{"default isolation in one argument", []string{"-default-isolation=MainActor"}, []string{"-default-isolation=MainActor"}},
		{"other flags", []string{"-module-name", "Hoge", "-Xfrontend", "-enable-implicit-dynamic", "-O"}, nil},
		{"arguments of other tools", []string{"-Xcc", "-DHOGE", "-Xlinker", "-DFUGA", "-DPIYO"}, []string{"-DPIYO"}},
		{"missing value", []string{"-D"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &BuildInfo{
				Module: "Hoge", AppBundlePath: "/tmp/App.app",
				SwiftcArguments: append([]string{"-target", "arm64-apple-ios17.0-simulator"}, tt.args...),
			}
			s, err := info.Settings()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.SwiftFlags, tt.want) {
				t.Errorf("SwiftFlags = %q, want %q", s.SwiftFlags, tt.want)
			}
			if s.SwiftFlagsModule != "Hoge" {
				t.Errorf("SwiftFlagsModule = %q, want the module and not the app", s.SwiftFlagsModule)
			}
		})
	}
}
