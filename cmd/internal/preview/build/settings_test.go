package build

import (
	"reflect"
	"slices"
	"testing"
)

// Streams change their settings at the same time.
func TestSettingsClone_SharesNothing(t *testing.T) {
	t.Parallel()
	newSettings := func() *Settings {
		return &Settings{
			ModuleName:          "Hoge",
			SwiftFlags:          []string{"-DHOGE"},
			ExtraIncludePaths:   []string{"/I"},
			ExtraFrameworkPaths: []string{"/F"},
			ExtraModuleMapFiles: []string{"/M"},
			SourceModules:       map[string]string{"/Hoge.swift": "Hoge"},
		}
	}
	orig := newSettings()
	clone := orig.Clone()
	if !reflect.DeepEqual(clone, orig) {
		t.Errorf("clone = %+v, want %+v", clone, orig)
	}
	for v, i := reflect.ValueOf(clone).Elem(), 0; i < v.NumField(); i++ {
		switch field := v.Field(i); field.Kind() {
		case reflect.String:
			field.SetString("changed")
		case reflect.Slice:
			for j := range field.Len() {
				field.Index(j).SetString("changed")
			}
		case reflect.Map:
			field.SetMapIndex(reflect.ValueOf("/Fuga.swift"), reflect.ValueOf("changed"))
		default:
			t.Fatalf("this test does not know how to change a %s", field.Kind())
		}
	}
	if !reflect.DeepEqual(orig, newSettings()) {
		t.Errorf("a change of the clone changed the original to %+v", orig)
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
