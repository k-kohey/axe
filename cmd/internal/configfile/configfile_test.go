package configfile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/configfile"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.json")
	for _, tt := range []struct{ content, wantErr string }{
		{`{"name": "hoge"}`, ""},
		{"{\n\"name\": \"hoge\"\n\"b\"}", "line 3"},
		{`{"nam": "hoge"}`, `unknown field "nam"`},
		{`{} {}`, "after the closing brace"},
		{``, "EOF"},
	} {
		write(t, path, tt.content)
		var v struct{ Name string }
		err := configfile.Load(path, &v)
		if tt.wantErr == "" {
			if err != nil || v.Name != "hoge" {
				t.Errorf("Load(%s) = %+v, %v", tt.content, v, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("Load(%s) error = %v, want %q", tt.content, err, tt.wantErr)
		}
	}
	if err := configfile.Load(path+".missing", &struct{}{}); !os.IsNotExist(err) {
		t.Errorf("missing file: %v", err)
	}
}

func TestReadFileResolvesThePath(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	write(t, filepath.Join(home, "a"), "home")
	write(t, filepath.Join(dir, "a"), "dir")
	for path, want := range map[string]string{"~/a": "home", "a": "dir", filepath.Join(home, "a"): "home"} {
		if got, err := configfile.ReadFile(path, dir); err != nil || string(got) != want {
			t.Errorf("ReadFile(%s) = %q, %v, want %q", path, got, err, want)
		}
	}
}
