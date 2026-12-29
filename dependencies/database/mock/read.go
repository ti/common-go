package mock

import (
	"fmt"
	"reflect"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

var timestampType = reflect.TypeFor[*timestamppb.Timestamp]()

// mapToStruct sets the fields of the struct that dest points to from a row.
func mapToStruct(row map[string]any, dest any) error {
	v := reflect.ValueOf(dest)
	if v.Kind() != reflect.Pointer {
		return fmt.Errorf("dest must be a pointer")
	}

	v = v.Elem()
	if v.Kind() != reflect.Struct {
		return fmt.Errorf("dest must be a struct pointer")
	}

	return readFields(v, row, "")
}

func readFields(v reflect.Value, row map[string]any, prefix string) error {
	t := v.Type()

	for i := range v.NumField() {
		if inner, ok := embeddedType(t.Field(i)); ok {
			into := v.Field(i)
			if into.Kind() == reflect.Pointer {
				into.Set(reflect.New(inner))
				into = into.Elem()
			}
			if err := readFields(into, row, prefix); err != nil {
				return err
			}
			continue
		}
		name, _, ok := columnOf(t.Field(i))
		if !ok {
			continue
		}
		if value, ok := row[name]; ok {
			if err := read(v.Field(i), reflect.ValueOf(value), prefix+name); err != nil {
				return err
			}
		}
	}

	return nil
}

// read sets field to a value of a row, which an update may have written with
// another type, or another struct. It reads what every server reads into such a
// field: a number of another type that has the same value, a time for a
// Timestamp, what a pointer points to, a list or a document of those. The rest is
// an error, as from the servers, where the field would silently stay empty.
// path names the field in it.
func read(field, value reflect.Value, path string) error {
	t := field.Type()
	stored := value

	for {
		if !value.IsValid() { // a stored nil (NULL) reads back as the zero value
			field.SetZero()
			return nil
		}
		if value.Type().AssignableTo(t) {
			field.Set(value)
			return nil
		}
		if value.Type() == timestampType && !value.IsNil() {
			value = reflect.ValueOf(value.Interface().(*timestamppb.Timestamp).AsTime())
			continue
		}
		if value.Kind() != reflect.Pointer && value.Kind() != reflect.Interface {
			break
		}
		value = value.Elem()
	}

	refused := func() error {
		return status.Errorf(codes.Internal, "mock: field %s: a stored %s cannot be read into a %s", path, stored.Type(), t)
	}

	switch {
	case t == timestampType:
		var at time.Time
		if read(reflect.ValueOf(&at).Elem(), value, path) != nil {
			return refused()
		}
		field.Set(reflect.ValueOf(timestamppb.New(at)))
		return nil
	case t.Kind() == reflect.Pointer:
		target := reflect.New(t.Elem())
		if err := read(target.Elem(), value, path); err != nil {
			return err
		}
		field.Set(target)
		return nil
	case t == timeType && value.Kind() == reflect.String:
		at, err := time.Parse(time.RFC3339, value.String())
		if err != nil {
			return refused()
		}
		field.Set(reflect.ValueOf(at))
		return nil
	case isNumber(t.Kind()) || t.Kind() == reflect.Bool:
		if !readNumber(field, value) {
			return refused()
		}
		return nil
	case value.Kind() == t.Kind() && value.CanConvert(t), isText(value.Type()) && isText(t):
		field.Set(value.Convert(t))
		return nil
	case t.Kind() == reflect.Slice && value.Kind() == reflect.Slice:
		list := reflect.MakeSlice(t, value.Len(), value.Len())
		for i := range value.Len() {
			if err := read(list.Index(i), value.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		field.Set(list)
		return nil
	case t.Kind() == reflect.Struct && t != timeType:
		if doc, ok := document(value); ok {
			row := make(map[string]any, len(doc))
			for key, v := range doc {
				row[normalizeKey(key)] = v
			}
			return readFields(field, row, path+".")
		}
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		if doc, ok := document(value); ok {
			target := reflect.MakeMapWithSize(t, len(doc))
			for key, v := range doc {
				element := reflect.New(t.Elem()).Elem()
				if err := read(element, reflect.ValueOf(v), path+"."+key); err != nil {
					return err
				}
				target.SetMapIndex(reflect.ValueOf(key).Convert(t.Key()), element)
			}
			field.Set(target)
			return nil
		}
	}

	return refused()
}

// document is the fields of a value that a server stores as a document (or as a
// JSON object): a struct, a map with texts as keys, a [database.D].
func document(v reflect.Value) (map[string]any, bool) {
	switch {
	case v.Type() == reflect.TypeFor[database.D]():
		doc := map[string]any{}
		for _, e := range v.Interface().(database.D) {
			doc[e.Key] = e.Value
		}
		return doc, true
	case v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String:
		doc := make(map[string]any, v.Len())
		for key, value := range v.Seq2() {
			doc[key.String()] = value.Interface()
		}
		return doc, true
	case v.Kind() == reflect.Struct && v.Type() != timeType:
		doc, err := structToMap(v.Interface())
		return doc, err == nil
	default:
		return nil, false
	}
}

// readNumber sets a number or a bool to a number or a bool of the same value (1
// is true). It reports false for one that does not fit: 1.5 or 300 in an int8.
func readNumber(field, value reflect.Value) bool {
	if value.Kind() == reflect.Bool {
		n := 0
		if value.Bool() {
			n = 1
		}
		if field.Kind() == reflect.Bool {
			field.SetBool(value.Bool())
			return true
		}
		value = reflect.ValueOf(n)
	}
	if !isNumber(value.Kind()) {
		return false
	}
	if field.Kind() == reflect.Bool {
		one := valuesEqual(value.Interface(), 1)
		field.SetBool(one)
		return one || valuesEqual(value.Interface(), 0)
	}
	if field.CanFloat() {
		f, _ := toFloat(value)
		field.SetFloat(f)
		return !field.OverflowFloat(f)
	}
	if value.CanFloat() { // outside of these the result of the conversion is not defined
		low, high := 0.0, float64(1<<64)
		if field.CanInt() {
			low, high = -(1 << 63), 1<<63
		}
		if f := value.Float(); f < low || f >= high {
			return false
		}
	}
	converted := value.Convert(field.Type())
	if negative(converted) != negative(value) || !converted.Convert(value.Type()).Equal(value) {
		return false
	}
	field.Set(converted)
	return true
}

func negative(v reflect.Value) bool {
	return v.CanInt() && v.Int() < 0 || v.CanFloat() && v.Float() < 0
}

func isNumber(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// isText reports whether t is a string or a []byte.
func isText(t reflect.Type) bool {
	return t.Kind() == reflect.String || t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8
}
