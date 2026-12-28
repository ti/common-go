package sql

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/mongo/codecs"
	"github.com/ti/common-go/dependencies/sql/adapters/postgres"
)

// TransformDocument transform any object to bson documents
func TransformDocument(scheme string, ptrVal any, keepEmpty bool) database.D {
	docs, err := columnsOf(scheme, ptrVal, keepEmpty)
	if err != nil {
		slog.Warn("marshal error", "error", err)
	}
	return docs
}

// TransformSQLArgs transform any object to sql args
func TransformSQLArgs(scheme string, ptrVal any, keepEmpty bool,
	loc *time.Location,
) (query []string, args []any) {
	for _, e := range TransformDocument(scheme, ptrVal, keepEmpty) {
		if t, ok := e.Value.(time.Time); ok {
			e.Value = formatTime(scheme, t, loc)
		}
		query, args = append(query, "`"+e.Key+"`"), append(args, e.Value)
	}
	return query, args
}

// columnsOf is what a struct, or what a pointer points to, writes into the columns
// of its table. A field without a value is left out, or NULL with keepEmpty: a time
// has none when it is zero. An error names each field that cannot be written; the
// others are there.
func columnsOf(scheme string, data any, keepEmpty bool) (docs database.D, err error) {
	v := reflect.Indirect(reflect.ValueOf(data))
	for i := range v.NumField() {
		sf, sfv := v.Type().Field(i), v.Field(i)
		name, ok := columnName(sf)
		if !ok || !keepEmpty && isEmptyValue(sfv) {
			continue
		}
		if isEmbedded(sf) {
			if sfv.Kind() == reflect.Pointer && sfv.IsNil() {
				sfv = reflect.New(sf.Type.Elem())
			}
			more, failed := columnsOf(scheme, sfv.Interface(), keepEmpty)
			docs, err = append(docs, more...), errors.Join(err, failed)
			continue
		}
		value, failed := columnValue(scheme, sf.Type, sfv.Interface())
		if failed != nil {
			err = errors.Join(err, status.Errorf(codes.InvalidArgument, "%s: %s", name, failed))
			continue
		}
		if value != nil || keepEmpty {
			docs = append(docs, database.E{Key: name, Value: value})
		}
	}
	return docs, err
}

// columnName is the column of a field, if it has one.
func columnName(sf reflect.StructField) (name string, ok bool) {
	tag := sf.Tag.Get("json")
	if !sf.IsExported() || tag == "-" {
		return "", false
	}
	if name, _, _ = strings.Cut(tag, ","); name == "" {
		name = strings.ToLower(sf.Name)
	}
	return name, true
}

// isEmbedded reports whether the fields of a field are columns of the same table.
func isEmbedded(sf reflect.StructField) bool {
	return sf.Anonymous && structType(sf.Type) != nil
}

// EX element the kv value
type EX struct {
	name    string
	Value   any
	Holder  any
	Type    reflect.Type
	Field   reflect.Value
	Kind    reflect.Kind
	IsJSON  bool
	IsTime  bool
	IsSlice bool
	IsMap   bool
}

// TransformSQLQuery transform sql querys
func TransformSQLQuery(ptrVal any) (querys []string) {
	v := reflect.ValueOf(ptrVal).Elem()
	for i := range v.NumField() {
		sf := v.Type().Field(i)
		name, ok := columnName(sf)
		if !ok {
			continue
		}
		if isEmbedded(sf) {
			querys = append(querys, TransformSQLQuery(embedded(v.Field(i)))...)
			continue
		}
		querys = append(querys, "`"+name+"`")
	}
	return querys
}

// TransformSQLDocument transform any object to sql scheme
func TransformSQLDocument(ptrVal any, hasQuery bool,
	selectFields map[string]bool,
) (exs []*EX, query []string, args []any) {
	v := reflect.ValueOf(ptrVal).Elem()
	for i := range v.NumField() {
		sf, sfv := v.Type().Field(i), v.Field(i)
		name, ok := columnName(sf)
		if !ok {
			continue
		}
		if isEmbedded(sf) {
			e, q, a := TransformSQLDocument(embedded(sfv), hasQuery, selectFields)
			exs, query, args = append(exs, e...), append(query, q...), append(args, a...)
			continue
		}
		if len(selectFields) > 0 && !selectFields[name] {
			continue
		}
		if ex := fillHolders(sf.Type, sfv); ex != nil {
			ex.name = name
			args = append(args, ex.Holder)
			exs = append(exs, ex)
		} else {
			args = append(args, sfv.Addr().Interface())
		}
		if hasQuery {
			query = append(query, "`"+name+"`")
		}
	}
	return exs, query, args
}

// embedded is a pointer to the struct that is embedded in a record to be read.
func embedded(v reflect.Value) any {
	if v.Kind() != reflect.Pointer {
		return v.Addr().Interface()
	}
	if v.IsNil() {
		v.Set(reflect.New(v.Type().Elem()))
	}
	return v.Interface()
}

func fillHolders(ft reflect.Type, sfv reflect.Value) *EX {
	if ft == timestampPtrType || ft == timeType || ft == timePtrType {
		return &EX{
			Value:  sfv.Addr().Interface(),
			Holder: new(string),
			Type:   ft,
			Field:  sfv,
			Kind:   ft.Kind(),
			IsTime: true,
		}
	}
	kind := ft.Kind()
	switch kind {
	case reflect.Pointer, reflect.Struct, reflect.Array, reflect.Slice, reflect.Map, reflect.Interface:
		return &EX{
			Value:   sfv.Addr().Interface(),
			Holder:  new(string),
			Type:    ft,
			Field:   sfv,
			Kind:    kind,
			IsJSON:  true,
			IsSlice: kind == reflect.Slice || kind == reflect.Array,
			IsMap:   kind == reflect.Map,
		}
	default:
		return nil
	}
}

// columnValue is the value of a field of type t as a column holds it: a time.Time
// for a time, nil for what has no value, and JSON (see marshal) for what is neither
// a text nor a number nor a bool.
func columnValue(scheme string, t reflect.Type, v any) (any, error) {
	if isNil(v) {
		return nil, nil
	}
	if !jsonKinds[t.Kind()] {
		return v, nil
	}
	switch t {
	case timeType, timePtrType, timestampPtrType:
		at, _ := asTime(v)
		if at.IsZero() || t == timestampPtrType && at.Unix() == 0 {
			return nil, nil
		}
		return at, nil
	case boolPtrType:
		return v.(*wrapperspb.BoolValue).Value, nil
	}
	if !isArray(t) {
		scheme = "" // JSON on every engine
	}
	data, err := marshal(scheme, v)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

// marshal is JSON for a list, a map or a struct, and on PostgreSQL the literal of an
// array for a list. Lists of objects and of lists stay JSON, and so do bytes, which are
// a text in it or are JSON themselves.
func marshal(scheme string, val any) ([]byte, error) {
	data, err := codecs.Marshal(val)
	if err != nil || scheme != schemePostgres {
		return data, err
	}
	t := reflect.TypeOf(val)
	if (t.Kind() != reflect.Slice && t.Kind() != reflect.Array) || isBytes(t) || isDocument(t.Elem()) {
		return data, nil
	}
	if string(data) == "null" {
		return []byte("{}"), nil
	}
	if data[0] != '[' || data[1] == '{' || data[1] == '[' { // a type can write itself in its own way
		return data, nil
	}
	if bytes.Contains(data, []byte(`"`)) {
		return postgres.TextArray(data)
	}
	data[0], data[len(data)-1] = '{', '}'
	return data, nil
}

// isArray reports whether the column of a field of type t is an array on PostgreSQL. It
// is one for a list of texts, numbers or bools, and JSON for every other.
func isArray(t reflect.Type) bool {
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) &&
		scalarKind(t.Elem().Kind()) && t.Elem().Kind() != reflect.Uint8
}

func isBytes(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8
}

// isDocument reports whether a value of the type is an object in JSON.
func isDocument(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Map || t.Kind() == reflect.Struct && t != timeType
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}
