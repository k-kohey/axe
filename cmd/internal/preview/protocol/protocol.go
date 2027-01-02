package protocol

import (
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// ProtocolVersion is the current version of the CLI↔Extension protocol.
// Bump this when making breaking changes to the wire format.
const ProtocolVersion = 1

var (
	jsonMarshalOpts   = protojson.MarshalOptions{EmitDefaultValues: true}
	jsonUnmarshalOpts = protojson.UnmarshalOptions{DiscardUnknown: true}
)

// MarshalEvent serializes a protobuf Event to JSON using protojson.
func MarshalEvent(e *pb.Event) ([]byte, error) {
	data, err := jsonMarshalOpts.Marshal(e)
	if err == nil {
		return data, nil
	}
	// protojson rejects strings that are not UTF-8. A compiler error can quote a source file in
	// another encoding, and the client has to learn about the error anyway.
	e = proto.CloneOf(e)
	replaceInvalidUTF8(e.ProtoReflect())
	return jsonMarshalOpts.Marshal(e)
}

// replaceInvalidUTF8 covers what events consist of: messages with single strings.
func replaceInvalidUTF8(m protoreflect.Message) {
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.IsList() || field.IsMap():
		case field.Kind() == protoreflect.StringKind:
			m.Set(field, protoreflect.ValueOfString(strings.ToValidUTF8(value.String(), "\uFFFD")))
		case field.Kind() == protoreflect.MessageKind:
			replaceInvalidUTF8(value.Message())
		}
		return true
	})
}

// MarshalCommand serializes a protobuf Command to JSON without line breaks.
func MarshalCommand(cmd *pb.Command) ([]byte, error) {
	return protojson.Marshal(cmd)
}

// UnmarshalCommand deserializes a JSON command into a protobuf Command.
func UnmarshalCommand(data []byte) (*pb.Command, error) {
	cmd := &pb.Command{}
	if err := jsonUnmarshalOpts.Unmarshal(data, cmd); err != nil {
		return nil, err
	}
	return cmd, nil
}

// UnmarshalEvent deserializes a JSON event into a protobuf Event.
func UnmarshalEvent(data []byte) (*pb.Event, error) {
	e := &pb.Event{}
	if err := jsonUnmarshalOpts.Unmarshal(data, e); err != nil {
		return nil, err
	}
	return e, nil
}
