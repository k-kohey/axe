package simruntime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBundleIDFromApp(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ plist, want string }{
		"an app": {`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.example.App</string>
</dict></plist>`, "com.example.App"},
		"no identifier": {`<plist version="1.0"><dict/></plist>`, ""},
		"not a plist":   {`<plist`, ""},
		"no such file":  {"", ""},
	} {
		app := filepath.Join(t.TempDir(), "Example.app")
		if tt.plist != "" {
			writeFile(t, filepath.Join(app, "Info.plist"), tt.plist)
		}
		var wantErr error
		if tt.want == "" {
			wantErr = ErrInvalidArgument
		}
		if got, err := bundleIDFromApp(app); got != tt.want || !errors.Is(err, wantErr) {
			t.Errorf("%s: bundleIDFromApp() = %q, %v, want %q, %v", name, got, err, tt.want, wantErr)
		}
	}
}

func writeBundle(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Hoge.app")
	for path, content := range map[string]string{
		"Info.plist":                        "plist",
		"Hoge":                              "binary",
		"Frameworks/Fuga.framework/Fuga":    "library",
		"PlugIns/Widget.appex/Info.plist":   "widget plist",
		"Base.lproj/Localizable.strings":    "",
		"Assets/large-enough-for-two-reads": string(make([]byte, 3<<20/2)),
	} {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("Fuga", filepath.Join(root, "Frameworks/Fuga.framework/Current")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSameBundle(t *testing.T) {
	t.Parallel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name   string
		change func(root string)
		want   bool
	}{
		{"no change", func(string) {}, true},
		{"permissions, which installing changes", func(root string) {
			must(os.Chmod(filepath.Join(root, "Frameworks/Fuga.framework/Fuga"), 0o644))
		}, true},
		{"same size, other content", func(root string) {
			must(os.WriteFile(filepath.Join(root, "Hoge"), []byte("BINARY"), 0o755))
		}, false},
		{"last byte of a large file", func(root string) {
			data := make([]byte, 3<<20/2)
			data[len(data)-1] = 1
			must(os.WriteFile(filepath.Join(root, "Assets/large-enough-for-two-reads"), data, 0o755))
		}, false},
		{"resource of an extension", func(root string) {
			must(os.WriteFile(filepath.Join(root, "PlugIns/Widget.appex/Info.plist"), []byte("other"), 0o644))
		}, false},
		{"additional empty file", func(root string) {
			must(os.WriteFile(filepath.Join(root, "new"), nil, 0o644))
		}, false},
		{"missing empty file", func(root string) {
			must(os.Remove(filepath.Join(root, "Base.lproj/Localizable.strings")))
		}, false},
		{"other link target", func(root string) {
			link := filepath.Join(root, "Frameworks/Fuga.framework/Current")
			must(os.Remove(link))
			must(os.Symlink("Piyo", link))
		}, false},
		{"directory instead of a file", func(root string) {
			must(os.Remove(filepath.Join(root, "Hoge")))
			must(os.Mkdir(filepath.Join(root, "Hoge"), 0o755))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, b := writeBundle(t), writeBundle(t)
			tt.change(b)
			got, err := sameBundle(a, b)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("sameBundle() = %v, want %v", got, tt.want)
			}
		})
	}

	if same, err := sameBundle(writeBundle(t), filepath.Join(t.TempDir(), "missing")); err == nil || same {
		t.Errorf("sameBundle() with a missing bundle = %v, %v; want an error", same, err)
	}
}
