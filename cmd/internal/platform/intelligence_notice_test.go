package platform

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"howett.net/plist"
)

func TestCreate_SkipsTheIntelligenceNotice(t *testing.T) {
	bin, set := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\necho HOGE-1234\n"
	if err := os.WriteFile(filepath.Join(bin, "xcrun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	create := func() {
		t.Helper()
		udid, err := (&RealSimctlRunner{}).Create(t.Context(), "axe Hoge", "type", "runtime", set)
		if err != nil || udid != "HOGE-1234" {
			t.Fatalf("Create() = %q, %v", udid, err)
		}
	}

	create() // without the directory, which must not matter

	preferences := filepath.Join(set, "HOGE-1234", "data", "Library", "Preferences")
	if err := os.MkdirAll(preferences, 0o755); err != nil {
		t.Fatal(err)
	}
	create()
	content, err := os.ReadFile(filepath.Join(preferences, "com.apple.generativeexperiences.corefollowup.plist"))
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Date time.Time `plist:"DateOfLastAppleIntelligenceReadinessCFU"`
	}
	if _, err := plist.Unmarshal(content, &stored); err != nil || time.Since(stored.Date).Abs() > time.Minute {
		t.Errorf("stored date = %v, %v, want now", stored.Date, err)
	}
}
