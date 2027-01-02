package preview

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuiltElsewhereAt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pc := ProjectConfig{Project: filepath.Join(dir, "Hoge.xcodeproj")}
	if at := BuiltElsewhereAt(pc); !at.IsZero() {
		t.Errorf("without build info = %v", at)
	}
	pc.BuildInfoPath = filepath.Join(dir, "build-info.json")
	if at := BuiltElsewhereAt(pc); !at.IsZero() {
		t.Errorf("without the file = %v", at)
	}
	writeFixtureFile(t, dir, "build-info.json", `{"schemaVersion":1,"module":"Hoge","appBundlePath":"out/Hoge.app","appBundleId":"com.example.Hoge","swiftcArguments":["-target","arm64-apple-ios17.0-simulator"]}`)
	if err := os.MkdirAll(filepath.Join(dir, "out", "Hoge.app"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := writeFixtureFile(t, filepath.Join(dir, "out", "Hoge.app"), "Hoge", "")
	built := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(app, built, built); err != nil {
		t.Fatal(err)
	}
	if at := BuiltElsewhereAt(pc); !at.Equal(built) {
		t.Errorf("BuiltElsewhereAt() = %v, want %v", at, built)
	}
}

func TestSavedAt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	last := time.Now().Add(-time.Hour).Truncate(time.Second)
	for name, saved := range map[string]time.Time{
		"HogeView.swift": last.Add(-time.Hour),
		"FugaView.swift": last,
		"Notes.txt":      last.Add(time.Minute),
		"FromZip.swift":  last.AddDate(10, 0, 0),
	} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, saved, saved); err != nil {
			t.Fatal(err)
		}
	}
	if got := SavedAt(t.Context(), ProjectConfig{Root: root}); !got.Equal(last) {
		t.Errorf("SavedAt() = %s, want %s, when the last Swift file was saved", got, last)
	}
}
