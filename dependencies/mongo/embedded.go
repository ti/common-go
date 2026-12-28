package mongo

import (
	"reflect"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ti/common-go/dependencies/mongo/codecs"
)

// The driver stores an embedded struct as a document with the name of its type, unless
// it has the tag inline. On SQL and in the mock its fields are fields of the record.
// Here they are for the first field of a struct, and only for that: records may lie
// there with the document of another one.

// embeddedFirst is the struct that the first field of t embeds, itself or a pointer to
// it. ok is false for one with the tag inline, which the driver takes apart.
func embeddedFirst(t reflect.Type) (inner reflect.Type, ok bool) {
	if t.Kind() != reflect.Struct || t.NumField() == 0 {
		return nil, false
	}
	first := t.Field(0)
	inner = first.Type
	if inner.Kind() == reflect.Pointer {
		inner = inner.Elem()
	}
	_, inline := fieldTag(first)
	return inner, first.Anonymous && first.IsExported() && inner.Kind() == reflect.Struct && !inline
}

// fieldTag is the name that the driver stores a field with, "-" when it does not, and
// whether the field is taken apart.
func fieldTag(field reflect.StructField) (name string, inline bool) {
	tag, tagged := field.Tag.Lookup("bson")
	if !tagged {
		tag = field.Tag.Get("json")
	}
	if tag == "-" {
		return "-", false
	}
	name, flags, _ := strings.Cut(tag, ",")
	if name == "" {
		name = strings.ToLower(field.Name)
	}
	return name, slices.Contains(strings.Split(flags, ","), "inline")
}

// encodeRecord is a record as a document.
func encodeRecord(record any) (bson.D, error) {
	doc, err := codecs.EncodeToDocument(record)
	if err != nil {
		return nil, err
	}
	v := reflect.Indirect(reflect.ValueOf(record))
	inner, ok := embeddedFirst(v.Type())
	if !ok {
		return doc, nil
	}
	part := v.Field(0)
	if part.Kind() != reflect.Pointer {
		part = part.Addr()
	} else if part.IsNil() { // its fields are empty, as on SQL
		part = reflect.New(inner)
	}
	fields, err := encodeRecord(part.Interface())
	if err != nil {
		return nil, err
	}
	name, _ := fieldTag(v.Type().Field(0))
	return append(fields, slices.DeleteFunc(doc, func(e bson.E) bool { return e.Key == name })...), nil
}

// decodeRecord reads a document into the struct that record points to: once for its
// fields, and once more for those of the struct that is embedded first.
func decodeRecord(decode func(into any) error, record any) error {
	if err := decode(record); err != nil {
		return err
	}
	v := reflect.Indirect(reflect.ValueOf(record))
	inner, ok := embeddedFirst(v.Type())
	if !ok {
		return nil
	}
	part := reflect.New(inner)
	if err := decodeRecord(decode, part.Interface()); err != nil {
		return err
	}
	if field := v.Field(0); field.Kind() == reflect.Pointer {
		field.Set(part)
	} else {
		field.Set(part.Elem())
	}
	return nil
}
