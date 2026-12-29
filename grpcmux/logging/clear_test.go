package logging

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	pref "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

// loginType is the type of
//
//	message Login {
//	  string user = 1;
//	  string password = 2;
//	  bytes picture = 3;
//	  repeated string tags = 4;
//	  repeated bytes parts = 5;
//	  repeated string hints = 6;
//	  Login next = 7;
//	  repeated Login more = 8;
//	  google.protobuf.Struct meta = 9;
//	  google.protobuf.Any extra = 10;
//	  map<string, string> labels = 11;
//	  map<string, bytes> files = 12;
//	  map<string, bytes> scans = 13;
//	  map<string, Login> named = 14;
//	}
var loginType = sync.OnceValue(func() pref.MessageType {
	const (
		one     = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		many    = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		text    = descriptorpb.FieldDescriptorProto_TYPE_STRING
		data    = descriptorpb.FieldDescriptorProto_TYPE_BYTES
		message = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
		self    = ".grpcmux.logtest.v1.Login"
	)
	field := func(of *descriptorpb.DescriptorProto, name string, label descriptorpb.FieldDescriptorProto_Label,
		typ descriptorpb.FieldDescriptorProto_Type, typeName string,
	) {
		f := &descriptorpb.FieldDescriptorProto{
			Name: new(name), Number: new(int32(len(of.Field) + 1)), Label: label.Enum(), Type: typ.Enum(),
		}
		if typeName != "" {
			f.TypeName = new(typeName)
		}
		of.Field = append(of.Field, f)
	}
	login := &descriptorpb.DescriptorProto{Name: new("Login")}
	field(login, "user", one, text, "")
	field(login, "password", one, text, "")
	field(login, "picture", one, data, "")
	field(login, "tags", many, text, "")
	field(login, "parts", many, data, "")
	field(login, "hints", many, text, "")
	field(login, "next", one, message, self)
	field(login, "more", many, message, self)
	field(login, "meta", one, message, ".google.protobuf.Struct")
	field(login, "extra", one, message, ".google.protobuf.Any")
	for _, m := range []struct {
		name, entry string
		typ         descriptorpb.FieldDescriptorProto_Type
		typeName    string
	}{
		{"labels", "LabelsEntry", text, ""},
		{"files", "FilesEntry", data, ""},
		{"scans", "ScansEntry", data, ""},
		{"named", "NamedEntry", message, self},
	} {
		entry := &descriptorpb.DescriptorProto{Name: new(m.entry), Options: &descriptorpb.MessageOptions{MapEntry: new(true)}}
		field(entry, "key", one, text, "")
		field(entry, "value", one, m.typ, m.typeName)
		login.NestedType = append(login.NestedType, entry)
		field(login, m.name, many, message, self+"."+m.entry)
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:        new("grpcmux/logtest/v1/login.proto"),
		Package:     new("grpcmux.logtest.v1"),
		Syntax:      new("proto3"),
		Dependency:  []string{structpb.File_google_protobuf_struct_proto.Path(), anypb.File_google_protobuf_any_proto.Path()},
		MessageType: []*descriptorpb.DescriptorProto{login},
	}, protoregistry.GlobalFiles)
	if err != nil {
		panic(err)
	}
	t := dynamicpb.NewMessageType(file.Messages().ByName("Login"))
	// An Any finds the type of what it holds there.
	if err := protoregistry.GlobalTypes.RegisterMessage(t); err != nil {
		panic(err)
	}
	return t
})

func login(t *testing.T, text string) proto.Message {
	t.Helper()
	m := loginType().New().Interface()
	if err := protojson.Unmarshal([]byte(text), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(got), &g); err != nil || !reflect.DeepEqual(g, w) {
		t.Errorf("logged %s\n  want %s", got, want)
	}
}

// What a masked field holds is not in the log, wherever the field is and
// whatever its type. ClearData takes out bytes besides, and only them.
func TestWhatOfABodyIsLogged(t *testing.T) {
	const anyLogin = `"@type":"type.googleapis.com/grpcmux.logtest.v1.Login"`
	body := evaluateOpt([]Option{WithBodyMaskField("password", "hints", "files")}).bodyEncoder
	for _, tt := range []struct{ name, in, want, withClearData string }{
		{
			"text", `{"user":"ann","password":"x"}`,
			`{"user":"ann","password":"*"}`, `{"user":"ann","password":"*"}`,
		},
		{
			"more than one text", `{"user":"ann","hints":["x","y"],"files":{"a":"eA=="}}`,
			`{"user":"ann"}`, `{"user":"ann"}`,
		},
		{
			"in a message", `{"next":{"next":{"user":"ann","password":"x"}}}`,
			`{"next":{"next":{"user":"ann","password":"*"}}}`, `{"next":{"next":{"user":"ann","password":"*"}}}`,
		},
		{
			"in a list", `{"more":[{"password":"x"},{"password":"y","tags":["a"]}]}`,
			`{"more":[{"password":"*"},{"password":"*","tags":["a"]}]}`, `{"more":[{"password":"*"},{"password":"*","tags":["a"]}]}`,
		},
		{
			"in a map", `{"named":{"a":{"password":"x"},"b":{"user":"bob"}}}`,
			`{"named":{"a":{"password":"*"},"b":{"user":"bob"}}}`, `{"named":{"a":{"password":"*"},"b":{"user":"bob"}}}`,
		},
		{
			"key of a map", `{"labels":{"password":"x","zone":"a"},"named":{"password":{"user":"ann"},"b":{}}}`,
			`{"labels":{"password":"*","zone":"a"},"named":{"b":{}}}`, `{"labels":{"password":"*","zone":"a"},"named":{"b":{}}}`,
		},
		{
			"in a Struct", `{"meta":{"zone":"a","password":"x","all":[{"password":"x","user":"ann"}]}}`,
			`{"meta":{"zone":"a","all":[{"user":"ann"}]}}`, `{"meta":{"zone":"a","all":[{"user":"ann"}]}}`,
		},
		{
			"in an Any", `{"extra":{` + anyLogin + `,"user":"ann","password":"x"}}`,
			`{"extra":{` + anyLogin + `,"user":"ann","password":"*"}}`, `{"extra":{` + anyLogin + `}}`,
		},
		{
			"bytes", `{"user":"ann","picture":"eA==","parts":["eA=="],"scans":{"a":"eA=="},"next":{"picture":"eA=="}}`,
			`{"user":"ann","picture":"eA==","parts":["eA=="],"scans":{"a":"eA=="},"next":{"picture":"eA=="}}`, `{"user":"ann","next":{}}`,
		},
		{
			"plain values", `{"user":"ann","tags":["a","b"],"labels":{"zone":"a"}}`,
			`{"user":"ann","tags":["a","b"],"labels":{"zone":"a"}}`, `{"user":"ann","tags":["a","b"],"labels":{"zone":"a"}}`,
		},
	} {
		for clearData, want := range map[bool]string{false: tt.want, true: tt.withClearData} {
			name := tt.name
			if clearData {
				name += " with ClearData"
			}
			t.Run(name, func(t *testing.T) {
				m := login(t, tt.in)
				sameJSON(t, body.Encode(m, clearData), want)
				if !proto.Equal(m, login(t, tt.in)) {
					t.Errorf("the message of the call is %v now", m)
				}
			})
		}
	}
}

// An Any is read for the mask as it is for the log: also when the message in it
// lacks a field that is required. One that nobody can read is not in the log.
func TestMaskInAnAnyThatIsNotWhole(t *testing.T) {
	const partType = "type.googleapis.com/google.protobuf.UninterpretedOption.NamePart"
	body := evaluateOpt([]Option{WithBodyMaskField("name_part")}).bodyEncoder
	part := &descriptorpb.UninterpretedOption_NamePart{NamePart: new("x")} // without is_extension
	packed := &anypb.Any{}
	if err := anypb.MarshalFrom(packed, part, proto.MarshalOptions{AllowPartial: true}); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, body.Encode(packed, false), `{"@type":"`+partType+`","namePart":"*"}`)
	if got := body.Encode(&anypb.Any{TypeUrl: partType, Value: []byte("secret")}, false); strings.Contains(got, "secret") {
		t.Errorf("logged %s", got)
	}
	sameJSON(t, body.Encode((*anypb.Any)(nil), false), `{}`)
}

// The names that an interceptor masks are its own. Another one may be made with
// others while it logs, by a client that is opened later.
func TestMaskedNamesAreOfOneInterceptor(t *testing.T) {
	body := evaluateOpt([]Option{WithBodyMaskField("password")}).bodyEncoder
	m := login(t, `{"user":"ann","password":"x"}`)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			evaluateOpt([]Option{WithBodyMaskField("user")})
		}
	})
	for range 100 {
		if sameJSON(t, body.Encode(m, true), `{"user":"ann","password":"*"}`); t.Failed() {
			break
		}
	}
	wg.Wait()
	sameJSON(t, evaluateOpt(nil).bodyEncoder.Encode(m, true), `{"user":"ann","password":"x"}`)
}
