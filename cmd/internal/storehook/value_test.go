package storehook_test

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/storehook"
)

func TestParseValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		text, typeName string
		want           any
	}{
		{"hello", "", "hello"},
		{"", "", ""},
		{"true", "", true},
		{"True", "", "True"},
		{"7", "", int64(7)},
		{"-7", "", int64(-7)},
		{"1.0", "", 1.0},
		{"1e3", "", 1000.0},
		{"007", "", "007"},
		{"1.2.3", "", "1.2.3"},
		{"null", "", "null"},
		{`"quoted"`, "", `"quoted"`},
		{"[draft] title", "", "[draft] title"},
		{`["a", 1, [2.5]]`, "", []any{"a", int64(1), []any{2.5}}},
		{`{"a": {"b": false}}`, "", map[string]any{"a": map[string]any{"b": false}}},

		{"7", "string", "7"},
		{"7", "int", int64(7)},
		{"7", "float", 7.0},
		{"inf", "float", math.Inf(1)},
		{"true", "string", "true"},
		{"false", "bool", false},
		{"1678-01-01T00:00:00Z", "date", time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"2261-12-31T23:59:59Z", "date", time.Date(2261, 12, 31, 23, 59, 59, 0, time.UTC)},
		{"12345678901234567890", "", "12345678901234567890"},
		{"2027-01-02T03:04:05Z", "date", time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)},
		{"AAH/", "data", []byte{0, 1, 255}},
		{"[]", "array", []any{}},
		{"{}", "dict", map[string]any{}},
	}
	for _, tt := range tests {
		got, err := storehook.ParseValue(tt.text, tt.typeName)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseValue(%q, %q) = %#v, %v, want %#v", tt.text, tt.typeName, got, err, tt.want)
		}
	}
}

func TestParseValueRejects(t *testing.T) {
	t.Parallel()
	tests := []struct{ text, typeName, want string }{
		{"1.5", "int", "invalid syntax"},
		{"99999999999999999999", "int", "out of range"},
		{"x", "float", "invalid syntax"},
		{"YES", "bool", "use true or false"},
		{"tomorrow", "date", "2006-01-02T15:04:05Z"},
		{"9999-12-31T23:59:59Z", "date", "from 1678 to 2261"},
		{"0001-01-01T00:00:00Z", "date", "from 1678 to 2261"},
		{"[12345678901234567890]", "array", "use a string"},
		{"!", "data", "Base64"},
		{"{}", "array", "of type dict"},
		{"[1", "array", "invalid JSON"},
		{"[1] 2", "array", "more text follows"},
		{`{"a": [null]}`, "dict", "null cannot be stored"},
		{"1", "number", "one of string, int"},
	}
	for _, tt := range tests {
		_, err := storehook.ParseValue(tt.text, tt.typeName)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseValue(%q, %q) error = %v, want %q", tt.text, tt.typeName, err, tt.want)
		}
	}
}

func TestFormatValue(t *testing.T) {
	t.Parallel()
	date := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		value    any
		typeName string
		want     string
	}{
		{"a\nb", "string", "a\nb"},
		{int64(-7), "int", "-7"},
		{uint64(math.MaxUint64), "int", "18446744073709551615"},
		{0.1, "float", "0.1"},
		{true, "bool", "true"},
		{date, "date", "2027-01-02T03:04:05Z"},
		{[]byte{0, 1, 255}, "data", "AAH/"},
		{[]any{date, []byte{0}, math.Inf(-1), "<&>"}, "array", `["2027-01-02T03:04:05Z","AA==","-Inf","<&>"]`},
		{map[string]any{"b": int64(1), "a": []any{}}, "dict", `{"a":[],"b":1}`},
	}
	for _, tt := range tests {
		if got := storehook.TypeName(tt.value); got != tt.typeName {
			t.Errorf("TypeName(%#v) = %q, want %q", tt.value, got, tt.typeName)
		}
		if got := storehook.FormatValue(tt.value); got != tt.want {
			t.Errorf("FormatValue(%#v) = %s, want %s", tt.value, got, tt.want)
		}
	}
}
