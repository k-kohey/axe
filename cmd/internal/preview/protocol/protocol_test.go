package protocol

import (
	"encoding/json"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// The extension reads events with JSON.parse, so the names and the presence of fields matter.
func TestMarshalEvent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event *pb.Event
		want  string
	}{
		{
			"frame",
			&pb.Event{StreamId: "a", Payload: &pb.Event_Frame{Frame: &pb.Frame{Device: "iPhone 16 Pro", File: "HogeView.swift", Data: "AAAA"}}},
			`{"streamId":"a","frame":{"device":"iPhone 16 Pro","file":"HogeView.swift","data":"AAAA"}}`,
		},
		{
			"started, with a default value",
			&pb.Event{StreamId: "a", Payload: &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{}}},
			`{"streamId":"a","streamStarted":{"previewCount":0}}`,
		},
		{
			"stopped",
			&pb.Event{StreamId: "a", Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: "build_error", Message: "failed", Diagnostic: "error: x"}}},
			`{"streamId":"a","streamStopped":{"reason":"build_error","message":"failed","diagnostic":"error: x"}}`,
		},
		{
			"status",
			&pb.Event{StreamId: "a", Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: "building"}}},
			`{"streamId":"a","streamStatus":{"phase":"building","diagnostic":""}}`,
		},
		{
			"protocol error, which belongs to no stream",
			&pb.Event{Payload: &pb.Event_ProtocolError{ProtocolError: &pb.ProtocolError{Message: "bad input"}}},
			`{"streamId":"","protocolError":{"message":"bad input"}}`,
		},
		{
			"hello",
			&pb.Event{Payload: &pb.Event_Hello{Hello: &pb.Hello{ProtocolVersion: 1}}},
			`{"streamId":"","hello":{"protocolVersion":1}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data, err := MarshalEvent(tt.event)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("MarshalEvent() = %s, want %s", data, tt.want)
			}
			if event, err := UnmarshalEvent(data); err != nil || !proto.Equal(event, tt.event) {
				t.Errorf("UnmarshalEvent() = %v, %v, want %v", event, err, tt.event)
			}
		})
	}
}

// swiftc quotes the source, which can have another encoding. The stream must not end silently then.
func TestMarshalEvent_InvalidUTF8(t *testing.T) {
	t.Parallel()
	stopped := &pb.StreamStopped{Reason: "build_error", Message: "error: \x83z\x81[ is no UTF-8"}
	data, err := MarshalEvent(&pb.Event{StreamId: "a", Payload: &pb.Event_StreamStopped{StreamStopped: stopped}})
	if err != nil {
		t.Fatal(err)
	}
	event, err := UnmarshalEvent(data)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := event.GetStreamStopped().GetMessage(), "error: \uFFFDz\uFFFD[ is no UTF-8"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
}

func TestUnmarshalCommand(t *testing.T) {
	t.Parallel()

	input := func(event *pb.Input) *pb.Command {
		return &pb.Command{StreamId: "a", Payload: &pb.Command_Input{Input: event}}
	}
	tests := []struct {
		json string
		want *pb.Command
	}{
		{
			`{"streamId":"a","addStream":{"file":"/Hoge.swift","deviceType":"iPhone-16","runtime":"iOS-18-2"}}`,
			&pb.Command{StreamId: "a", Payload: &pb.Command_AddStream{AddStream: &pb.AddStream{File: "/Hoge.swift", DeviceType: "iPhone-16", Runtime: "iOS-18-2"}}},
		},
		{`{"streamId":"a","removeStream":{}}`, &pb.Command{StreamId: "a", Payload: &pb.Command_RemoveStream{RemoveStream: &pb.RemoveStream{}}}},
		{`{"streamId":"a","switchFile":{"file":"/Fuga.swift"}}`, &pb.Command{StreamId: "a", Payload: &pb.Command_SwitchFile{SwitchFile: &pb.SwitchFile{File: "/Fuga.swift"}}}},
		{`{"streamId":"a","nextPreview":{}}`, &pb.Command{StreamId: "a", Payload: &pb.Command_NextPreview{NextPreview: &pb.NextPreview{}}}},
		{`{"streamId":"a","forceRebuild":{}}`, &pb.Command{StreamId: "a", Payload: &pb.Command_ForceRebuild{ForceRebuild: &pb.ForceRebuild{}}}},
		{`{"streamId":"a","input":{"touchDown":{"x":0.1,"y":0.2}}}`, input(&pb.Input{Event: &pb.Input_TouchDown{TouchDown: &pb.TouchEvent{X: 0.1, Y: 0.2}}})},
		{`{"streamId":"a","input":{"touchMove":{"x":0.3,"y":0.4}}}`, input(&pb.Input{Event: &pb.Input_TouchMove{TouchMove: &pb.TouchEvent{X: 0.3, Y: 0.4}}})},
		{`{"streamId":"a","input":{"touchUp":{"x":0.5,"y":0.6}}}`, input(&pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{X: 0.5, Y: 0.6}}})},
		{`{"streamId":"a","input":{"text":{"value":"x"}}}`, input(&pb.Input{Event: &pb.Input_Text{Text: &pb.TextEvent{Value: "x"}}})},
		// An extension that is newer than axe may send more.
		{`{"streamId":"a","nextPreview":{"future":1},"future":{"b":[2]}}`, &pb.Command{StreamId: "a", Payload: &pb.Command_NextPreview{NextPreview: &pb.NextPreview{}}}},
	}
	for _, tt := range tests {
		if got, err := UnmarshalCommand([]byte(tt.json)); err != nil || !proto.Equal(got, tt.want) {
			t.Errorf("UnmarshalCommand(%s) = %v, %v, want %v", tt.json, got, err, tt.want)
		}
		data, err := MarshalCommand(tt.want)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := UnmarshalCommand(data); err != nil || !proto.Equal(got, tt.want) {
			t.Errorf("UnmarshalCommand(MarshalCommand(%v)) = %v, %v", tt.want, got, err)
		}
	}
	for _, invalid := range []string{"", "hello", `{"streamId":"a"`} {
		if got, err := UnmarshalCommand([]byte(invalid)); err == nil {
			t.Errorf("UnmarshalCommand(%q) = %v, want an error", invalid, got)
		}
	}
}

func TestUnmarshalEvent_Invalid(t *testing.T) {
	t.Parallel()
	if event, err := UnmarshalEvent([]byte("hello")); err == nil {
		t.Errorf("UnmarshalEvent() = %v, want an error", event)
	}
}
