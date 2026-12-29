package mongo

import (
	"reflect"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ti/common-go/dependencies/database"
)

// partOf is the projection that reads the fields of a struct, or of the one that is
// pointed to, and no others, for a type that is a database.PartOfRecord. It is nil for
// every other type, and for one that takes whatever a record has: then the server
// sends the whole record.
func partOf(t reflect.Type) bson.D {
	if t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(reflect.TypeFor[database.PartOfRecord]()) {
		return nil
	}
	names, all := fieldNames(t)
	if all || len(names) == 0 {
		return nil
	}
	part := make(bson.D, 0, len(names)+1)
	for _, name := range names {
		part = append(part, bson.E{Key: name, Value: 1})
	}
	if !slices.Contains(names, docID) {
		// The server sends it unless it is told not to, and has to open the record
		// for it where an index has all the rest.
		part = append(part, bson.E{Key: docID, Value: 0})
	}
	return part
}

// fieldNames are the names that the fields of a struct have in a record, with those of
// the structs in it that are taken apart. all: it takes every field there is, into a map.
func fieldNames(t reflect.Type) (names []string, all bool) {
	_, takesFirst := embeddedFirst(t)
	for i := range t.NumField() {
		field := t.Field(i)
		name, inline := fieldTag(field)
		if !field.IsExported() || name == "-" {
			continue
		}
		if !inline && (i > 0 || !takesFirst) {
			names = append(names, name)
			continue
		}
		inner := field.Type
		if inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if inner.Kind() != reflect.Struct { // a map
			return nil, true
		}
		its, all := fieldNames(inner)
		if all {
			return nil, true
		}
		names = append(names, its...)
	}
	return names, false
}
