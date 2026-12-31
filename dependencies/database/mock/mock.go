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
	depuri "github.com/ti/common-go/dependencies/uri"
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
	unique map[string][]uniqueIndex
}

type table struct {
	data []map[string]any
}

// New creates a new mock database instance
func New(ctx context.Context, uri string) (*Mock, error) {
	m := &Mock{}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, depuri.RedactError(err, uri)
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
	addFields(result, v)

	return result, nil
}

// addFields puts the fields of a struct into a row, with those of the structs that
// are embedded in it: they are fields of the record on the servers. A field of the
// struct itself comes before one with the same name in an embedded one.
func addFields(row map[string]any, v reflect.Value) {
	t := v.Type()

	for i := range v.NumField() {
		inner, ok := embeddedType(t.Field(i))
		if !ok {
			continue
		}
		value := reflect.Indirect(v.Field(i))
		if !value.IsValid() { // a pointer to none: its fields are empty, as on the servers
			value = reflect.Zero(inner)
		}
		addFields(row, value)
	}

	for i := range v.NumField() {
		if _, ok := embeddedType(t.Field(i)); ok {
			continue
		}
		name, omitEmpty, ok := columnOf(t.Field(i))
		if !ok || omitEmpty && isEmpty(v.Field(i)) {
			continue
		}
		row[name] = v.Field(i).Interface()
	}
}

// embeddedType is the struct that a field embeds, if it does: itself or a pointer to
// it. One that is not exported is not stored.
func embeddedType(field reflect.StructField) (inner reflect.Type, ok bool) {
	inner = field.Type
	if inner.Kind() == reflect.Pointer {
		inner = inner.Elem()
	}

	return inner, field.Anonymous && field.IsExported() && inner.Kind() == reflect.Struct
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
	for key := range set {
		if strings.HasPrefix(key, "-") || strings.ContainsAny(key, ".[") {
			return nil, status.Errorf(codes.Unimplemented, "mock: an update inside a field: %s", key)
		}
	}

	return set, nil
}

// checkConds refuses what the servers refuse, a condition on a list without one, and
// what the mock does not have: a row holds a struct as it is, without fields.
func checkConds(conds database.C) error {
	for _, c := range conds {
		if strings.ContainsAny(c.Key, ".[") {
			return status.Errorf(codes.Unimplemented, "mock: a condition inside a field: %s", c.Key)
		}
		alternatives, _ := c.Alternatives()
		for _, alternative := range alternatives {
			if err := checkConds(alternative); err != nil {
				return err
			}
		}
		switch c.C {
		case database.ContainsAll, database.ContainsAny:
			if _, err := c.Members(); err != nil {
				return err
			}
		case database.In, database.Nin:
			if kind := reflect.ValueOf(c.Value).Kind(); kind != reflect.Slice && kind != reflect.Array {
				return status.Errorf(codes.InvalidArgument, "condition on %s: In/Nin need a slice", c.Key)
			}
		}
	}
	return nil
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
	case database.ContainsAll, database.ContainsAny:
		members, _ := cond.Members() // checkConds has refused what is no list
		has := func(member any) bool { return containsValue(member, value) }
		if cond.C == database.ContainsAny {
			return slices.ContainsFunc(members, has)
		}
		return !slices.ContainsFunc(members, func(member any) bool { return !has(member) })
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
	if kind := sliceValue.Kind(); kind != reflect.Slice && kind != reflect.Array {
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
