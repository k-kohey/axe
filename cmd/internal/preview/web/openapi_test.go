package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// object is a part of openapi.json.
type object = map[string]any

// description reads openapi.json.
func description(t *testing.T) object {
	t.Helper()
	data, err := assets.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var api object
	if err := json.Unmarshal(data, &api); err != nil {
		t.Fatal(err)
	}
	return api
}

// at follows a path in a description, and each $ref.
func at(api object, from object, keys ...string) object {
	for _, key := range keys {
		from, _ = from[key].(object)
		if ref, ok := from["$ref"].(string); ok {
			from = at(api, api, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...)
		}
	}
	return from
}

// The compiler does not notice if the description is out of date, but agents rely on it.
func TestDescriptionListsAllPaths(t *testing.T) {
	t.Parallel()
	var served, described []string
	for _, route := range newServer(sources{}).routes() {
		served = append(served, route.method+" "+route.path)
	}
	for path, item := range at(description(t), description(t), "paths") {
		for method := range item.(object) {
			if method != "parameters" {
				described = append(described, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(served)
	slices.Sort(described)
	if !slices.Equal(served, described) {
		t.Errorf("paths = %q, described are %q", served, described)
	}
}

func TestDescriptionHasAllFields(t *testing.T) {
	t.Parallel()
	api := description(t)
	schemas := at(api, api, "components", "schemas")
	// The other ones are only sent. The tests of the server compare them with its answers.
	messages := []proto.Message{
		&pb.PreviewRequest{}, &pb.Preview{}, &pb.Previews{}, &pb.Frame{}, &pb.InputRequest{}, &pb.Input{}, &pb.TouchEvent{}, &pb.TextEvent{},
	}
	for _, m := range messages {
		message := m.ProtoReflect().Descriptor()
		name := string(message.Name())
		properties := at(api, schemas, name, "properties")
		var fields []string
		for i := range message.Fields().Len() {
			field := message.Fields().Get(i)
			fields = append(fields, field.JSONName())
			if got, want := typeOf(api, properties, field.JSONName()), typeOfField(field); got != want {
				t.Errorf("%s.%s is described as %s, but is %s", name, field.JSONName(), got, want)
			}
		}
		if described := slices.Sorted(maps.Keys(properties)); !slices.Equal(described, slices.Sorted(slices.Values(fields))) {
			t.Errorf("%s has the fields %q, described are %q", name, fields, described)
		}
	}
}

func typeOf(api, properties object, name string) string {
	property, _ := properties[name].(object)
	if ref, ok := property["$ref"].(string); ok {
		return ref[strings.LastIndex(ref, "/")+1:]
	}
	if property["type"] == "array" {
		return "array of " + typeOf(api, property, "items")
	}
	return fmt.Sprint(property["type"])
}

func typeOfField(field protoreflect.FieldDescriptor) string {
	name := map[protoreflect.Kind]string{
		protoreflect.StringKind: "string", protoreflect.Int32Kind: "integer", protoreflect.DoubleKind: "number", protoreflect.BoolKind: "boolean",
	}[field.Kind()]
	if field.Message() != nil {
		name = string(field.Message().Name())
	}
	if field.IsList() {
		return "array of " + name
	}
	return name
}

// checkAnswer compares an answer with the description of its path.
func checkAnswer(t *testing.T, method, path string, status int, contentType string, body []byte) {
	t.Helper()
	api := description(t)
	paths := at(api, api, "paths")
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	if len(parts) > 2 && parts[1] == "previews" {
		parts[2] = "{id}"
	}
	path = strings.Join(parts, "/")
	answer := at(api, paths, path, strings.ToLower(method), "responses", fmt.Sprint(status))
	if answer == nil {
		t.Errorf("%s %s: the status %d is not described", method, path, status)
		return
	}
	content := at(api, answer, "content")
	mediaType, _, _ := strings.Cut(contentType, ";")
	if (content == nil) != (len(body) == 0) || content != nil && content[mediaType] == nil {
		t.Errorf("%s %s: answer of the type %q with %d bytes, described is %v", method, path, mediaType, len(body), content)
	}
	if schema := at(api, content, mediaType, "schema"); schema != nil {
		var value any
		if err := json.Unmarshal(body, &value); err != nil {
			t.Errorf("%s %s: %v", method, path, err)
		}
		for _, mismatch := range mismatches(api, schema, value, "") {
			t.Errorf("%s %s: %s in %s", method, path, mismatch, body)
		}
	}
}

// mismatches tells how value differs from schema. It knows what openapi.json uses, not all of JSON Schema.
func mismatches(api, schema object, value any, place string) (all []string) {
	types := map[string]reflect.Kind{
		"object": reflect.Map, "array": reflect.Slice, "string": reflect.String, "number": reflect.Float64, "integer": reflect.Float64, "boolean": reflect.Bool,
	}
	if want := fmt.Sprint(schema["type"]); reflect.ValueOf(value).Kind() != types[want] {
		return []string{fmt.Sprintf("%s is %v, described is %s", place, value, want)}
	}
	if enum, ok := schema["enum"].([]any); ok && !slices.Contains(enum, value) {
		all = append(all, fmt.Sprintf("%s is %v, which is not described", place, value))
	}
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			all = append(all, mismatches(api, at(api, schema, "items"), item, fmt.Sprintf("%s[%d]", place, i))...)
		}
	case object:
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if _, ok := value[name.(string)]; !ok {
				all = append(all, fmt.Sprintf("%s.%s is missing", place, name))
			}
		}
		for name, field := range value {
			if property := at(api, schema, "properties", name); property != nil {
				all = append(all, mismatches(api, property, field, place+"."+name)...)
			} else {
				all = append(all, fmt.Sprintf("%s.%s is not described", place, name))
			}
		}
	}
	return all
}
