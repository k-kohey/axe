package storehook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/k-kohey/axe/internal/configfile"
	"howett.net/plist"
)

// Values is a validated file with values that the app stores before its own code
// runs. It never changes after LoadValues, so goroutines can share one value.
type Values struct {
	path     string // absolute
	requests []map[string]any
}

// The file types mirror the JSON that users write. A raw message tells "absent" from null.
type (
	valuesFile struct {
		Defaults []json.RawMessage `json:"defaults"`
		Keychain []json.RawMessage `json:"keychain"`
	}
	defaultFile struct {
		Suite string `json:"suite"`
		Key   string `json:"key"`
		valueFile
	}
	passwordFile struct {
		Service     string `json:"service"`
		Account     string `json:"account"`
		AccessGroup string `json:"accessGroup"`
		valueFile
	}
	valueFile struct {
		Type      string          `json:"type"`
		Value     json.RawMessage `json:"value"`
		ValueFile *string         `json:"valueFile"`
	}
)

// LoadValues reads and validates a values file together with the files it refers to.
// An error names the entry and the field that caused it, but not the value, which may
// be a secret.
func LoadValues(path string) (*Values, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("stored values: %w", err)
	}
	requests, err := loadRequests(path)
	if err != nil {
		return nil, fmt.Errorf("stored values %s: %w", path, err)
	}
	return &Values{path: path, requests: requests}, nil
}

// Latest reads the file again. If it has a mistake now, Latest returns v and the error.
func (v *Values) Latest() (*Values, error) {
	latest, err := LoadValues(v.path)
	if err != nil {
		return v, err
	}
	return latest, nil
}

func loadRequests(path string) ([]map[string]any, error) {
	var file valuesFile
	if err := configfile.Load(path, &file); err != nil {
		return nil, err
	}
	var requests []map[string]any
	add := func(list string, entries []json.RawMessage, parse func(json.RawMessage, string) (map[string]any, error)) error {
		for i, raw := range entries {
			name := fmt.Sprintf("%s[%d]", list, i)
			request, err := parse(raw, filepath.Dir(path))
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			request["name"] = name // for the errors of the app
			requests = append(requests, request)
		}
		return nil
	}
	if err := add("defaults", file.Defaults, parseDefault); err != nil {
		return nil, err
	}
	if err := add("keychain", file.Keychain, parsePassword); err != nil {
		return nil, err
	}
	return requests, nil
}

func parseDefault(raw json.RawMessage, baseDir string) (map[string]any, error) {
	var file defaultFile
	if err := configfile.Decode(raw, &file); err != nil {
		return nil, err
	}
	if file.Key == "" {
		return nil, errors.New("key: missing")
	}
	value, err := file.load(baseDir)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return defaultsRequest("delete", file.Suite, file.Key), nil
	}
	return setDefaultRequest(file.Suite, file.Key, value), nil
}

func parsePassword(raw json.RawMessage, baseDir string) (map[string]any, error) {
	var file passwordFile
	if err := configfile.Decode(raw, &file); err != nil {
		return nil, err
	}
	// Nearly every app sets the account. An entry without it is more likely a mistake.
	if file.Account == "" {
		return nil, errors.New("account: missing")
	}
	p := Password{Service: file.Service, Account: file.Account, AccessGroup: file.AccessGroup}
	value, err := file.load(baseDir)
	if err != nil {
		return nil, err
	}
	switch content := value.(type) {
	case nil:
		return p.request("delete"), nil
	case string:
		return p.setRequest([]byte(content)), nil
	case []byte:
		return p.setRequest(content), nil
	}
	return nil, errors.New("value: the keychain stores a string, or data as Base64 with the type data")
}

// load returns the value, or nil for null, which deletes.
func (f valueFile) load(baseDir string) (any, error) {
	switch {
	case f.Value != nil && f.ValueFile != nil:
		return nil, errors.New("only one of value and valueFile can be set")
	case f.ValueFile != nil:
		value, err := f.read(baseDir)
		if err != nil {
			return nil, fmt.Errorf("valueFile: %w", err)
		}
		return value, nil
	case f.Value == nil:
		return nil, errors.New("value or valueFile is missing. The value null deletes what is stored")
	case string(f.Value) == "null":
		return nil, nil
	}

	value, err := f.convert()
	if err != nil {
		return nil, fmt.Errorf("value: %w", err)
	}
	return value, nil
}

func (f valueFile) convert() (any, error) {
	var text string
	if err := json.Unmarshal(f.Value, &text); err == nil {
		if f.Type == "" {
			return text, nil
		}
		return ParseValue(text, f.Type)
	}
	if f.Type == "string" {
		return nil, errors.New("the JSON is not a string")
	}
	if f.Type == "" {
		return parseJSON(string(f.Value))
	}
	return ParseValue(string(f.Value), f.Type)
}

func (f valueFile) read(baseDir string) (any, error) {
	content, err := configfile.ReadFile(*f.ValueFile, baseDir)
	if err != nil {
		return nil, err
	}
	if f.Type == "data" {
		return content, nil
	}
	if !utf8.Valid(content) {
		return nil, errors.New("the file is not text. Set the type data")
	}
	typeName := f.Type
	if typeName == "" {
		typeName = "string"
	}
	return ParseValue(TrimLineBreak(string(content)), typeName)
}

// TrimLineBreak drops one line break at the end, which editors and echo add to a value.
func TrimLineBreak(text string) string {
	return strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
}

// plan returns the file that the dylib reads.
func (v *Values) plan() ([]byte, error) {
	return plist.Marshal(v.requests, plist.BinaryFormat)
}

// CheckValues returns an error if the app could not store some of the Values that it
// was launched with. The error does not contain the values.
func (a App) CheckValues(ctx context.Context) error {
	_, err := a.call(ctx, map[string]any{"operation": "values.check"})
	return err
}
