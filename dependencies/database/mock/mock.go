// Package mock provides an in-memory mock database implementation for testing
package mock

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

func init() {
	database.RegisterImplements("mock", func(ctx context.Context, u *url.URL) (database.Database, error) {
		m := &Mock{}
		return m, m.Init(ctx, u)
	})
}

// Mock is an in-memory database implementation for testing
type Mock struct {
	mu              sync.RWMutex
	tables          map[string]*table
	defaultDatabase string
	counters        map[string]int64
	// unique holds, per table, the field sets declared unique with
	// EnsureIndexes; Insert enforces them like a real unique index.
	unique map[string][][]string
}

type table struct {
	data []map[string]any
}

// New creates a new mock database instance
func New(ctx context.Context, uri string) (*Mock, error) {
	m := &Mock{}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, err
	}
	return m, m.Init(ctx, u)
}

// Init initializes the mock database from URL
// URL format: mock://host/database?option=value
func (m *Mock) Init(ctx context.Context, u *url.URL) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.tables = make(map[string]*table)
	m.counters = make(map[string]int64)

	// Parse database name from path
	if u.Path == "" || u.Path == "/" {
		return NewInvalidArgumentError("uri_path", "database name not specified in mock URI")
	}
	m.defaultDatabase = strings.TrimPrefix(u.Path, "/")

	return nil
}

// GetDatabase returns a database instance for the specified project
func (m *Mock) GetDatabase(ctx context.Context, project string) (database.Database, error) {
	// For mock, we just return self with different namespace
	return m, nil
}

// errClosed is the answer of a database that is closed.
var errClosed = status.Error(codes.Unavailable, "mock database is closed")

// Close removes the data. As on a server, a call that comes later fails, and a
// second Close does nothing.
func (m *Mock) Close(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Clear all data
	m.tables = nil
	m.counters = nil

	return nil
}

// getOrCreateTable gets or creates a table
func (m *Mock) getOrCreateTable(tableName string) (*table, error) {
	if m.tables == nil {
		return nil, errClosed
	}
	if m.tables[tableName] == nil {
		m.tables[tableName] = &table{
			data: make([]map[string]any, 0),
		}
	}
	return m.tables[tableName], nil
}

// readTable returns the table for a read path, which holds only the read lock
// and therefore must not insert into m.tables. A table nobody has written to
// yet reads as empty: the returned value is private to the caller and is never
// stored.
func (m *Mock) readTable(tableName string) (*table, error) {
	if m.tables == nil {
		return nil, errClosed
	}
	if t := m.tables[tableName]; t != nil {
		return t, nil
	}
	return &table{data: make([]map[string]any, 0)}, nil
}

// toSnakeCase converts camelCase or PascalCase to snake_case
// Examples:
//   - userId -> user_id
//   - UserName -> user_name
//   - HTTPResponse -> http_response
//   - user_id -> user_id (already snake_case)
func toSnakeCase(s string) string {
	if s == "" {
		return s
	}

	var result strings.Builder
	result.Grow(len(s) + 5) // preallocate some extra space

	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			// Check if previous char is lowercase or if next char is lowercase
			// This handles cases like "HTTPResponse" -> "http_response"
			prevLower := s[i-1] >= 'a' && s[i-1] <= 'z'
			nextLower := i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z'

			if prevLower || nextLower {
				result.WriteByte('_')
			}
		}
		result.WriteRune(r)
	}

	return strings.ToLower(result.String())
}

// normalizeKey converts a key to snake_case for consistent storage
func normalizeKey(key string) string {
	return toSnakeCase(key)
}

// structToMap is the row that a record makes: what a server stores of it. A
// field without a value, one that is empty and has the option omitempty, is not
// in the row.
func structToMap(data any) (map[string]any, error) {
	v := reflect.ValueOf(data)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}

	if v.Kind() != reflect.Struct {
		return nil, fmt.Errorf("data must be a struct or struct pointer, got %T", data)
	}

	result := make(map[string]any)
	t := v.Type()

	for i := range v.NumField() {
		name, omitEmpty, ok := columnOf(t.Field(i))
		if !ok || omitEmpty && isEmpty(v.Field(i)) {
			continue
		}
		result[name] = v.Field(i).Interface()
	}

	return result, nil
}

// columnOf is the name a field is stored under, in snake_case, and whether its
// tag has the option omitempty. An unexported field is not stored, nor one with
// the tag "-".
func columnOf(field reflect.StructField) (name string, omitEmpty, ok bool) {
	if !field.IsExported() {
		return "", false, false
	}

	tag := field.Tag.Get("json")
	if tag == "" {
		tag = field.Tag.Get("bson")
	}
	if tag == "-" {
		return "", false, false
	}

	name, options, _ := strings.Cut(tag, ",")
	if name == "" {
		name = field.Name
	}

	return normalizeKey(name), slices.Contains(strings.Split(options, ","), "omitempty"), true
}

// isEmpty reports whether omitempty leaves a field out.
func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}

// setOf is what an update writes: the fields of a [database.D] or of a map, or
// those of a struct that have a value.
func setOf(doc any) (map[string]any, error) {
	set := map[string]any{}

	switch fields := doc.(type) {
	case database.D:
		for _, e := range fields {
			set[normalizeKey(e.Key)] = e.Value
		}
	case map[string]any:
		for key, value := range fields {
			set[normalizeKey(key)] = value
		}
	default:
		return structToMap(doc)
	}

	return set, nil
}

// mapToStruct converts a map to struct
func mapToStruct(m map[string]any, dest any) error {
	v := reflect.ValueOf(dest)
	if v.Kind() != reflect.Pointer {
		return fmt.Errorf("dest must be a pointer")
	}

	v = v.Elem()
	if v.Kind() != reflect.Struct {
		return fmt.Errorf("dest must be a struct pointer")
	}

	t := v.Type()

	for i := range v.NumField() {
		name, _, ok := columnOf(t.Field(i))
		if !ok {
			continue
		}

		if value, ok := m[name]; ok {
			if fieldValue := v.Field(i); fieldValue.CanSet() {
				read(fieldValue, reflect.ValueOf(value))
			}
		}
	}

	return nil
}

// read sets field to a value of a row, which an update may have written with
// another type: an int for an int64, a value for a pointer, a list of those.
func read(field, value reflect.Value) {
	t := field.Type()
	switch {
	case !value.IsValid():
		// A stored nil (NULL) reads back as the zero value.
		field.SetZero()
	case value.Type().AssignableTo(t):
		field.Set(value)
	case value.CanConvert(t):
		field.Set(value.Convert(t))
	case t.Kind() == reflect.Pointer && value.CanConvert(t.Elem()):
		field.Set(reflect.New(t.Elem()))
		field.Elem().Set(value.Convert(t.Elem()))
	case t.Kind() == reflect.Slice && value.Kind() == reflect.Slice:
		field.Set(reflect.MakeSlice(t, value.Len(), value.Len()))
		for i := range value.Len() {
			read(field.Index(i), value.Index(i))
		}
	}
}

// matchCondition checks if a row matches the given condition
func matchCondition(row map[string]any, cond database.CE) bool {
	if alternatives, ok := cond.Alternatives(); ok {
		return slices.ContainsFunc(alternatives, func(c database.C) bool { return matchConditions(row, c) })
	}

	// A field that the record does not have is a NULL, as in MongoDB: Eq finds it
	// with nil, Ne with everything else, a range never.
	value := row[normalizeKey(cond.Key)]

	switch cond.C {
	case database.Eq:
		return valuesEqual(value, cond.Value)
	case database.Ne:
		return !valuesEqual(value, cond.Value)
	case database.Contains:
		return containsValue(cond.Value, value)
	case database.Gt, database.Gte, database.Lt, database.Lte:
		return inRange(value, cond)
	case database.In:
		return containsValue(value, cond.Value)
	case database.Nin:
		return !containsValue(value, cond.Value)
	default:
		return false
	}
}

// inRange reports whether value is on the side of cond.Value that the condition
// names. What has no order with it is in no range: a NULL, as on the servers, or
// a value of another type.
func inRange(value any, cond database.CE) bool {
	c, ok := compareOrdered(value, cond.Value)
	if !ok {
		return false
	}
	switch cond.C {
	case database.Gt:
		return c > 0
	case database.Gte:
		return c >= 0
	case database.Lt:
		return c < 0
	default:
		return c <= 0
	}
}

// valuesEqual is equality as a database sees it: times are equal when they
// are the same instant (whatever the zone), numbers when they have the same
// value (whatever the Go type), and a NULL is equal to a NULL alone.
func valuesEqual(a, b any) bool {
	if cmp, ok := compareOrdered(a, b); ok {
		return cmp == 0
	}
	if va, vb := scalar(a), scalar(b); !va.IsValid() || !vb.IsValid() {
		return va.IsValid() == vb.IsValid()
	}
	return reflect.DeepEqual(a, b)
}

// compareValues compares two values for sorting. A NULL comes before every
// value, as in MongoDB, MySQL and SQLite; values that cannot be ordered against
// each other compare as equal.
func compareValues(a, b any) int {
	if va, vb := scalar(a), scalar(b); !va.IsValid() || !vb.IsValid() {
		switch {
		case vb.IsValid():
			return -1
		case va.IsValid():
			return 1
		default:
			return 0
		}
	}
	cmp, _ := compareOrdered(a, b)
	return cmp
}

var timeType = reflect.TypeFor[time.Time]()

// scalar is v as a column holds it: a Timestamp is a time, a pointer what it
// points to. A NULL is the zero Value.
func scalar(v any) reflect.Value {
	if ts, ok := v.(*timestamppb.Timestamp); ok && ts != nil {
		return reflect.ValueOf(ts.AsTime())
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	return rv
}

// compareOrdered orders strings, numbers of any kind, bools and times.
func compareOrdered(a, b any) (int, bool) {
	va, vb := scalar(a), scalar(b)
	if !va.IsValid() || !vb.IsValid() {
		return 0, false
	}
	switch {
	case va.Type() == timeType && vb.Type() == timeType:
		return va.Interface().(time.Time).Compare(vb.Interface().(time.Time)), true
	case va.Kind() == reflect.String && vb.Kind() == reflect.String:
		return strings.Compare(va.String(), vb.String()), true
	case va.Kind() == reflect.Bool && vb.Kind() == reflect.Bool:
		switch {
		case va.Bool() == vb.Bool():
			return 0, true
		case vb.Bool():
			return -1, true
		default:
			return 1, true
		}
	case va.CanInt() && vb.CanInt():
		return cmp.Compare(va.Int(), vb.Int()), true
	case va.CanUint() && vb.CanUint():
		return cmp.Compare(va.Uint(), vb.Uint()), true
	}
	fa, okA := toFloat(va)
	fb, okB := toFloat(vb)
	if okA && okB {
		return cmp.Compare(fa, fb), true
	}
	return 0, false
}

func toFloat(v reflect.Value) (float64, bool) {
	switch {
	case v.CanInt():
		return float64(v.Int()), true
	case v.CanUint():
		return float64(v.Uint()), true
	case v.CanFloat():
		return v.Float(), true
	default:
		return 0, false
	}
}

// containsValue checks if value is in the slice
func containsValue(value any, slice any) bool {
	sliceValue := reflect.ValueOf(slice)
	if sliceValue.Kind() != reflect.Slice {
		return false
	}

	for i := range sliceValue.Len() {
		if valuesEqual(value, sliceValue.Index(i).Interface()) {
			return true
		}
	}

	return false
}

// matchConditions checks if a row matches all conditions
func matchConditions(row map[string]any, conditions database.C) bool {
	for _, cond := range conditions {
		if !matchCondition(row, cond) {
			return false
		}
	}
	return true
}
