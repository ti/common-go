package mongo

import (
	"reflect"
	"slices"
	"strings"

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

// fieldNames are the names that the driver reads the fields of a struct from, with
// those of the structs that are inlined or embedded. all: it takes every field there
// is, into a map.
func fieldNames(t reflect.Type) (names []string, all bool) {
	for sf := range t.Fields() {
		if !sf.IsExported() {
			continue
		}
		tag, tagged := sf.Tag.Lookup("bson")
		if !tagged {
			tag = sf.Tag.Get("json")
		}
		if tag == "-" {
			continue
		}
		name, flags, _ := strings.Cut(tag, ",")
		inline := slices.Contains(strings.Split(flags, ","), "inline")
		ft := sf.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if inline && ft.Kind() == reflect.Map {
			return nil, true
		}
		// An embedded struct has its fields in the record too (isFirstFieldAnonymous).
		if inline || sf.Anonymous && ft.Kind() == reflect.Struct {
			inner, all := fieldNames(ft)
			if all {
				return nil, true
			}
			names = append(names, inner...)
		}
		if !inline {
			if name == "" {
				name = strings.ToLower(sf.Name)
			}
			names = append(names, name)
		}
	}
	return names, false
}
