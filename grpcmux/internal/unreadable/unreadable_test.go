package unreadable

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestMessage(t *testing.T) {
	const invalid = codes.InvalidArgument
	for name, tt := range map[string]struct {
		said, message string
		code          codes.Code
		want          string
	}{
		"nothing was unreadable":               {"", "name is missing", invalid, "name is missing"},
		"the words of a parser":                {`parsing "x y": no`, `parsing "x y": no`, invalid, "unreadable"},
		"with words before and after":          {"x", "field a: x; again: x.", invalid, "field a: unreadable; again: unreadable."},
		"with the place":                       {"at (line 3:14): x", "read: at (line 3:14): x", invalid, "read: unreadable (line 3:14)"},
		"with another code":                    {"x y", "read: x y", codes.Internal, "read: unreadable"},
		"another error than that of a parser":  {"x y", "too large", codes.ResourceExhausted, "too large"},
		"that nobody has noted":                {"", "read: proto: (line 1:2): x\ny", invalid, "read: unreadable (line 1:2)"},
		"that nobody has noted, syntax":        {"", "proto:\u00a0syntax error (line 1:2): x", invalid, "unreadable (line 1:2)"},
		"of a parser, but not of this request": {"", "settings: proto: (line 1:2): x", codes.Internal, "settings: proto: (line 1:2): x"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := NewContext(t.Context())
			if tt.said != "" {
				err := errors.New(tt.said)
				if got := Note(ctx, err); !errors.Is(got, err) {
					t.Errorf("Note returned %v", got)
				}
			}
			if got := Message(ctx, status.New(tt.code, tt.message)); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Of a stream the last message counts. Only the context of a request takes a
// note.
func TestNote(t *testing.T) {
	ctx := NewContext(t.Context())
	for _, said := range []string{"one", "two"} {
		_ = Note(ctx, errors.New(said))
	}
	if got := Message(ctx, status.New(codes.InvalidArgument, "read: two")); got != "read: unreadable" {
		t.Errorf("got %q", got)
	}
	_ = Note(context.Background(), errors.New("x"))
	if got := Message(context.Background(), status.New(codes.InvalidArgument, "read: x")); got != "read: x" {
		t.Errorf("got %q", got)
	}
}

// The words of protobuf are known without a note.
func TestProtobufIsKnown(t *testing.T) {
	for _, json := range []string{`{"a": secret}`, `{"a": "b" "secret"}`, `{"a": 1e999999}`} {
		err := protojson.Unmarshal([]byte(json), &structpb.Struct{})
		if err == nil {
			t.Fatalf("%s can be read", json)
		}
		want := "unreadable " + place.FindString(err.Error())
		if got := Message(t.Context(), status.New(codes.InvalidArgument, err.Error())); got != want || want == "unreadable " {
			t.Errorf("%q became %q, want %q", err, got, want)
		}
	}
}
