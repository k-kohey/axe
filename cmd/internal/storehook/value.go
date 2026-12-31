package storehook

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Go types of the values in UserDefaults are string, bool, int64, float64,
// time.Time, []byte, []any and map[string]any, and uint64 for integers that do
// not fit into int64. This file converts them from and to text.

// TypeNames lists the names that ParseValue takes and TypeName returns.
var TypeNames = []string{"string", "int", "float", "bool", "date", "data", "array", "dict"}

// TypeName returns the name of the type of a value.
func TypeName(value any) string {
	switch value.(type) {
	case string:
		return "string"
	case int64, uint64:
		return "int"
	case float64:
		return "float"
	case bool:
		return "bool"
	case time.Time:
		return "date"
	case []byte:
		return "data"
	case []any:
		return "array"
	case map[string]any:
		return "dict"
	}
	return "unknown"
}

// ParseValue converts text to a value of the named type:
//
//   - date is in the form of RFC 3339, and data is Base64
//   - array and dict are JSON, which has no dates and no data
//
// Without a type name, true, false, a number, an array or an object in JSON
// syntax gets its type from there. All other text is a string.
//
// The errors do not contain the text, because it may be a secret.
func ParseValue(text, typeName string) (any, error) {
	if typeName == "" {
		value, err := parseJSON(text)
		if _, isString := value.(string); err != nil || isString {
			return text, nil
		}
		return value, nil
	}

	value, err := parseAs(text, typeName)
	if err != nil {
		return nil, fmt.Errorf("not a value of type %s: %w", typeName, err)
	}
	return value, nil
}

func parseAs(text, typeName string) (any, error) {
	switch typeName {
	case "string":
		return text, nil
	case "int":
		return plain(strconv.ParseInt(text, 10, 64))
	case "float":
		return plain(strconv.ParseFloat(text, 64))
	case "bool":
		switch text {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, errors.New("use true or false")
	case "date":
		date, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return nil, errors.New("use the form 2006-01-02T15:04:05Z")
		}
		// The property list package would store another date without an error.
		if !time.Unix(0, date.UnixNano()).Equal(date) {
			return nil, errors.New("use a date from 1678 to 2261")
		}
		return date, nil
	case "data":
		data, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return nil, errors.New("use Base64")
		}
		return data, nil
	case "array", "dict":
		value, err := parseJSON(text)
		if err != nil {
			return nil, err
		}
		if got := TypeName(value); got != typeName {
			return nil, fmt.Errorf("the JSON is of type %s", got)
		}
		return value, nil
	}
	return nil, fmt.Errorf("unknown type: use one of %s", strings.Join(TypeNames, ", "))
}

// plain drops from an error of strconv the text and the name of the Go function.
func plain[T any](value T, err error) (any, error) {
	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		return nil, numErr.Err
	}
	return value, err
}

// parseJSON decodes text as one JSON value. null is an error, because UserDefaults cannot store it.
func parseJSON(text string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber() // tells 1 from 1.0
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid JSON: more text follows the value")
	}
	return fromJSON(value)
}

func fromJSON(value any) (any, error) {
	var err error
	switch value := value.(type) {
	case nil:
		return nil, errors.New("null cannot be stored")
	case json.Number:
		if i, err := value.Int64(); err == nil {
			return i, nil
		}
		// Not rounded silently, because such a number is most likely an ID.
		if !strings.ContainsAny(value.String(), ".eE") {
			return nil, fmt.Errorf("%w for an integer of 64 bits: use a string", strconv.ErrRange)
		}
		return value.Float64()
	case []any:
		for i := range value {
			if value[i], err = fromJSON(value[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range value {
			if value[key], err = fromJSON(value[key]); err != nil {
				return nil, err
			}
		}
	}
	return value, nil
}

// FormatValue is the reverse of ParseValue. Dates and data in an array or a
// dictionary turn into JSON strings.
func FormatValue(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case time.Time:
		return value.UTC().Format(time.RFC3339Nano)
	case []byte:
		return base64.StdEncoding.EncodeToString(value)
	case float64:
		return strconv.FormatFloat(value, 'g', -1, 64)
	case []any, map[string]any:
		var text strings.Builder
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(toJSON(value)); err != nil {
			return fmt.Sprint(value) // unreachable: toJSON leaves only what JSON has
		}
		return strings.TrimSuffix(text.String(), "\n")
	}
	return fmt.Sprint(value) // int64, uint64 and bool
}

func toJSON(value any) any {
	switch value := value.(type) {
	case time.Time, []byte:
		return FormatValue(value)
	case float64:
		if math.IsInf(value, 0) || math.IsNaN(value) {
			return FormatValue(value)
		}
	case []any:
		list := slices.Clone(value)
		for i := range list {
			list[i] = toJSON(list[i])
		}
		return list
	case map[string]any:
		dict := make(map[string]any, len(value))
		for key := range value {
			dict[key] = toJSON(value[key])
		}
		return dict
	}
	return value
}

// normalize gives the numbers of a decoded property list one type each. The decoder
// returns integers that are not negative as uint64, and what an app stored as a Swift
// Float as float32.
func normalize(value any) any {
	switch value := value.(type) {
	case uint64:
		if value <= math.MaxInt64 {
			return int64(value)
		}
	case float32:
		// By way of the shortest text, because float64(value) turns 0.1 into 0.10000000149011612.
		short, _ := strconv.ParseFloat(strconv.FormatFloat(float64(value), 'g', -1, 32), 64)
		return short
	case []any:
		for i := range value {
			value[i] = normalize(value[i])
		}
	case map[string]any:
		for key := range value {
			value[key] = normalize(value[key])
		}
	}
	return value
}
