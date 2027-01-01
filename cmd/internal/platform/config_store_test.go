package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigStore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "not", "created", "yet", "config.json")
	store := NewConfigStoreWithPath(path)
	wantDefault(t, store, "")

	if err := store.SetDefault("A"); err != nil {
		t.Fatal(err)
	}
	wantDefault(t, NewConfigStoreWithPath(path), "A")

	if err := store.ClearDefault(); err != nil {
		t.Fatal(err)
	}
	wantDefault(t, store, "")
}

func TestConfigStore_Location(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(os.Getenv("HOME"), "Library/Developer/axe/config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"defaultSimulator": "A"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore()
	if err != nil {
		t.Fatal(err)
	}
	wantDefault(t, store, "A")
}

func TestConfigStore_KeepsAFileThatItCannotRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	const content = `{"defaultSimulator": "A",}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewConfigStoreWithPath(path)
	if got, err := store.GetDefault(); err == nil {
		t.Errorf("GetDefault() = %q, want an error", got)
	}
	if err := store.SetDefault("B"); err == nil {
		t.Error("SetDefault: no error")
	}
	if err := store.ClearDefault(); err == nil {
		t.Error("ClearDefault: no error")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != content {
		t.Errorf("the file is now %q, %v", got, err)
	}
}

func TestConfigStore_SaveFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := NewConfigStoreWithPath(path).Save(axeConfig{DefaultSimulator: "A"}); err == nil {
		t.Error("no error although a directory is in the way")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("left behind: %v, %v", files, err)
	}

	if err := NewConfigStoreWithPath(filepath.Join(path, "missing\x00", "config.json")).Save(axeConfig{}); err == nil {
		t.Error("no error although the directory cannot be created")
	}
}
