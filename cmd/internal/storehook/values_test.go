package storehook_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/storehook"
)

// writeValues writes a values file next to the given other files and returns its path.
func writeValues(t *testing.T, values string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "values.json")
	if err := os.WriteFile(path, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadValues(t *testing.T, values string, files map[string]string) *storehook.Values {
	t.Helper()
	v, err := storehook.LoadValues(writeValues(t, values, files))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestValuesAreStoredBeforeTheAppStarts(t *testing.T) {
	t.Parallel()
	bundleID := fmt.Sprintf("com.example.storehook.values%d", os.Getpid())
	values := loadValues(t, `{
		"defaults": [
			{"key": "title", "value": "signed in"},
			{"key": "count", "value": 7},
			{"key": "ratio", "value": 2, "type": "float"},
			{"key": "tags", "value": ["a", {"b": true}]},
			{"key": "since", "value": "2027-01-02T03:04:05Z", "type": "date"},
			{"key": "session", "valueFile": "session.json", "type": "data"},
			{"key": "note", "valueFile": "note.txt"},
			{"key": "missing", "value": null},
			{"suite": "`+bundleID+`.suite", "key": "title", "value": "in the suite"}
		],
		"keychain": [
			{"service": "hoge", "account": "token", "value": "abc"},
			{"service": "hoge", "account": "file", "valueFile": "note.txt"},
			{"service": "hoge", "account": "data", "value": "AAH/", "type": "data"},
			{"service": "hoge", "account": "raw", "valueFile": "note.txt", "type": "data"},
			{"service": "hoge", "account": "shared", "accessGroup": "TEAM.shared", "value": ""},
			{"service": "seeded", "account": "as data", "value": null},
			{"service": "hoge", "account": "missing", "value": null}
		]
	}`, map[string]string{"session.json": `{"id": 1}`, "note.txt": "a note\n"})
	ctx, p := timeout(t), start(t, options{bundleID: bundleID, values: values})

	if got, want := p.readLine(t), "starts with signed in"; got != want {
		t.Errorf("the app %q, want %q", got, want)
	}
	if err := p.CheckValues(ctx); err != nil {
		t.Errorf("CheckValues() = %v", err)
	}
	want := map[string]any{
		"title": "signed in", "count": int64(7), "ratio": 2.0, "tags": []any{"a", map[string]any{"b": true}},
		"since": time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), "session": []byte(`{"id": 1}`), "note": "a note",
	}
	if got, err := p.Defaults(ctx, ""); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Defaults() = %#v, %v, want %#v", got, err, want)
	}
	if got, err := p.Default(ctx, p.suite, "title"); err != nil || got != "in the suite" {
		t.Errorf("title in the suite = %v, %v", got, err)
	}
	for account, want := range map[string]string{
		"token": "abc", "file": "a note", "data": "\x00\x01\xff", "raw": "a note\n", "shared": "",
	} {
		if got, err := p.Password(ctx, storehook.Password{Service: "hoge", Account: account}); err != nil || string(got) != want {
			t.Errorf("password %s = %q, %v, want %q", account, got, err, want)
		}
	}
	if _, err := p.Password(ctx, storehook.Password{Service: "seeded", Account: "as data"}); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("the deleted password: %v, want ErrNotFound", err)
	}
}

func TestValuesThatCannotBeStored(t *testing.T) {
	t.Parallel()
	values := loadValues(t, `{
		"defaults": [{"suite": "NSGlobalDomain", "key": "a", "value": "secret"}, {"key": "title", "value": "x"}],
		"keychain": [{"account": "token", "accessGroup": "TEAM.other", "value": "secret"}]
	}`, nil)
	ctx, p := timeout(t), start(t, options{values: values})

	err := p.CheckValues(ctx)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"defaults[0]: iOS does not open", "keychain[0]: The app has no entitlement"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v contains a value", err)
	}
	if got, err := p.Default(ctx, "", "title"); err != nil || got != "x" {
		t.Errorf("a valid entry next to the others = %v, %v", got, err)
	}
}

func TestCheckValuesWithoutValues(t *testing.T) {
	t.Parallel()
	for _, values := range []*storehook.Values{nil, loadValues(t, `{}`, nil)} {
		ctx, p := timeout(t), start(t, options{values: values})
		if err := p.CheckValues(ctx); err != nil {
			t.Errorf("CheckValues() = %v", err)
		}
	}
}

func TestWithoutValuesDeletesTheCopy(t *testing.T) {
	t.Parallel()
	p := start(t, options{values: loadValues(t, `{"keychain": [{"account": "token", "value": "abc"}]}`, nil)})
	path := p.injection.Env["STOREHOOK_VALUES"]
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %o, want 600", got)
	}

	without, err := p.injection.WithoutValues()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the copy still exists: %v", err)
	}
	if want := map[string]string{"STOREHOOK_SOCKET": p.Socket}; without.Library != p.injection.Library || !reflect.DeepEqual(without.Env, want) {
		t.Errorf("WithoutValues() = %+v, want only the socket", without)
	}
	if again, err := without.WithoutValues(); err != nil || !reflect.DeepEqual(again, without) {
		t.Errorf("WithoutValues() again = %+v, %v", again, err)
	}
}

func TestLoadValuesRejects(t *testing.T) {
	t.Parallel()
	const secret = "s3cret"
	tests := []struct{ values, want string }{
		{`{"defaults": [{"key": "a", "value": 1}, {"value": "s3cret"}]}`, "defaults[1]: key: missing"},
		{`{"defaults": [{"key": "a"}]}`, "defaults[0]: value or valueFile is missing"},
		{`{"defaults": [{"key": "a", "value": "s3cret", "valueFile": "b"}]}`, "only one of"},
		{`{"defaults": [{"key": "a", "value": "s3cret", "type": "int"}]}`, "defaults[0]: value: not a value of type int"},
		{`{"defaults": [{"key": "a", "value": "s3cret", "type": "text"}]}`, "unknown type"},
		{`{"defaults": [{"key": "a", "value": 1, "type": "string"}]}`, "not a string"},
		{`{"defaults": [{"key": "a", "value": 1.5, "type": "int"}]}`, "not a value of type int"},
		{`{"defaults": [{"key": "a", "value": ["s3cret", null]}]}`, "null cannot be stored"},
		{`{"defaults": [{"key": "a", "valueFile": "missing"}]}`, "defaults[0]: valueFile: open"},
		{`{"defaults": [{"key": "a", "valueFile": "binary"}]}`, "Set the type data"},
		{`{"keychain": [{"service": "a", "value": "s3cret"}]}`, "keychain[0]: account: missing"},
		{`{"keychain": [{"account": "a", "value": 7}]}`, "keychain[0]: value: the keychain stores a string"},
		{`{"keychain": [{"account": "a", "value": "s3cret", "type": "data"}]}`, "use Base64"},
		{`{"keychain": [{"account": "a", "value": "s3cret", "class": "internet"}]}`, `unknown field "class"`},
		{`{"cookies": []}`, `unknown field "cookies"`},
		{"{\n\"defaults\": [}\n", "line 2"},
	}
	for _, tt := range tests {
		path := writeValues(t, tt.values, map[string]string{"binary": "\xff"})
		_, err := storehook.LoadValues(path)
		if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), path) {
			t.Errorf("LoadValues(%s) error = %v, want %q and the path", tt.values, err, tt.want)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("LoadValues(%s) error = %v contains the value", tt.values, err)
		}
	}
}

func TestLatestValues(t *testing.T) {
	t.Parallel()
	path := writeValues(t, `{}`, nil)
	first, err := storehook.LoadValues(path)
	if err != nil {
		t.Fatal(err)
	}
	if latest, err := first.Latest(); err != nil || !reflect.DeepEqual(latest, first) {
		t.Errorf("Latest() without a change = %+v, %v", latest, err)
	}

	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"defaults": [{"key": "a", "value": 1}]}`)
	second, err := first.Latest()
	if err != nil || reflect.DeepEqual(second, first) {
		t.Errorf("Latest() after a change = %+v, %v", second, err)
	}
	write(`{"defaults"`)
	if latest, err := second.Latest(); err == nil || latest != second {
		t.Errorf("Latest() with a mistake = %+v, %v, want the values from before and an error", latest, err)
	}
}
