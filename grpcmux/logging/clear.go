// Package logging implements grpc logging middleware.
package logging

import (
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	pref "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
)

// masked stands in the log for a text that is not for it.
var masked = pref.ValueOfString("*")

type bodyEncoder struct {
	maskFields map[pref.Name]bool
}

// Encode returns a message as JSON for the log, without what its masked fields
// hold, and with clearBytes without bytes too. The message stays as it is.
func (b *bodyEncoder) Encode(val any, clearBytes bool) (data string) {
	if bodyProto, ok := val.(proto.Message); ok {
		if clearBytes || len(b.maskFields) > 0 {
			bodyProto = proto.Clone(bodyProto)
			b.clear(bodyProto.ProtoReflect(), clearBytes)
		}
		b, err := protojson.Marshal(bodyProto)
		if err != nil {
			data = fmt.Sprintf("error: %s", err)
		} else {
			if len(b) > 2048 {
				b = b[:2048]
			}
			data = string(b)
		}
	} else {
		data = fmt.Sprintf("error: type %T", val)
	}
	return
}

// clear takes out of m what is not for the log. A masked field that is a text
// has a "*" then, and any other is not set.
func (b *bodyEncoder) clear(m pref.Message, clearBytes bool) {
	if m.Descriptor().FullName() == "google.protobuf.Any" && !clearBytes {
		b.clearAny(m)
		return
	}
	m.Range(func(fd pref.FieldDescriptor, val pref.Value) bool {
		switch isMasked := b.maskFields[fd.Name()]; {
		case isMasked && fd.Kind() == pref.StringKind && !fd.IsList():
			m.Set(fd, masked)
		case isMasked, clearBytes && fd.Kind() == pref.BytesKind:
			m.Clear(fd)
		case fd.IsMap():
			b.clearMap(val.Map(), fd.MapValue(), clearBytes)
		case fd.Message() == nil: // plain values
		case fd.IsList():
			for i := range val.List().Len() {
				b.clear(val.List().Get(i).Message(), clearBytes)
			}
		default:
			b.clear(val.Message(), clearBytes)
		}
		return true
	})
}

// clearMap does the same in a map, where a key is the name of a field. In JSON
// there is no difference, and a google.protobuf.Struct is such a map.
func (b *bodyEncoder) clearMap(m pref.Map, fd pref.FieldDescriptor, clearBytes bool) {
	m.Range(func(key pref.MapKey, val pref.Value) bool {
		switch isMasked := b.maskFields[pref.Name(key.String())]; {
		case isMasked && fd.Kind() == pref.StringKind:
			m.Set(key, masked)
		case isMasked, clearBytes && fd.Kind() == pref.BytesKind:
			m.Clear(key)
		case fd.Message() != nil:
			b.clear(val.Message(), clearBytes)
		}
		return true
	})
}

// clearAny does the same in the message that an Any holds. What cannot be read
// is not for the log: nobody can say what is in it.
func (b *bodyEncoder) clearAny(m pref.Message) {
	typeURL, value := m.Descriptor().Fields().ByName("type_url"), m.Descriptor().Fields().ByName("value")
	packed := &anypb.Any{TypeUrl: m.Get(typeURL).String(), Value: m.Get(value).Bytes()}
	// protojson does not ask for the required fields of such a message either.
	held, err := anypb.UnmarshalNew(packed, proto.UnmarshalOptions{AllowPartial: true})
	if err != nil {
		if m.Has(value) {
			m.Clear(value)
		}
		return
	}
	b.clear(held.ProtoReflect(), false)
	data, _ := proto.MarshalOptions{AllowPartial: true}.Marshal(held)
	m.Set(value, pref.ValueOfBytes(data))
}
