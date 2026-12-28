package mock

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// Insert writes a document, or each one of a slice: all of them, or none when one
// is refused.
func (m *Mock) Insert(ctx context.Context, tableName string, docs any) (count int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	current, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}

	records := []any{docs}
	if v := reflect.Indirect(reflect.ValueOf(docs)); v.Kind() == reflect.Slice {
		records = make([]any, v.Len())
		for i := range records {
			records[i] = v.Index(i).Interface()
		}
	}
	if len(records) == 0 {
		return 0, errors.New("no insert data found")
	}
	after := &table{data: slices.Clone(current.data)}
	for _, record := range records {
		row, err := structToMap(record)
		if err != nil {
			return 0, err
		}
		if err := m.checkUnique(tableName, after, row, -1); err != nil {
			return 0, err
		}
		after.data = append(after.data, row)
	}
	current.data = after.data

	return len(records), nil
}

// InsertOne inserts a single document
func (m *Mock) InsertOne(ctx context.Context, tableName string, data any) error {
	_, err := m.Insert(ctx, tableName, data)
	return err
}

// Update sets the fields of doc on every record that matches: all of them, or
// none when a unique index refuses one.
func (m *Mock) Update(_ context.Context, tableName string, condition database.C, doc any) (count int, err error) {
	return m.update(tableName, condition, doc, math.MaxInt)
}

// UpdateOne sets the fields of doc on the first record that matches.
func (m *Mock) UpdateOne(_ context.Context, tableName string, condition database.C, doc any) (count int, err error) {
	return m.update(tableName, condition, doc, 1)
}

func (m *Mock) update(tableName string, condition database.C, doc any, limit int) (int, error) {
	if err := errors.Join(database.CheckUpdate(doc), checkConds(condition)); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	set, err := setOf(doc)
	if err != nil {
		return 0, err
	}

	count := 0
	current, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}
	changed := &table{data: slices.Clone(current.data)}
	for i, row := range changed.data {
		if count == limit {
			break
		}
		if !matchConditions(row, condition) {
			continue
		}
		row = maps.Clone(row)
		if err := apply(row, set); err != nil {
			return 0, err
		}
		if err := m.checkUnique(tableName, changed, row, i); err != nil {
			return 0, err
		}
		changed.data[i] = row
		count++
	}
	current.data = changed.data

	return count, nil
}

// Replace writes each document over the record with the same values in the index
// keys ("id" when there are none). One that is not there is not inserted.
func (m *Mock) Replace(_ context.Context, tableName string, indexKeys []string, docs any) (count int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(indexKeys) == 0 {
		indexKeys = []string{"id"}
	}

	table, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}

	replace := func(doc any) error {
		newRow, err := structToMap(doc)
		if err != nil {
			return err
		}
		i, err := find(tableName, table, indexKeys, newRow)
		if i < 0 || err != nil {
			return err
		}
		if err := m.checkUnique(tableName, table, newRow, i); err != nil {
			return err
		}
		table.data[i] = newRow
		count++
		return nil
	}

	v := reflect.Indirect(reflect.ValueOf(docs))
	if v.Kind() != reflect.Slice {
		err = replace(docs)
		return count, err
	}
	if v.Len() == 0 {
		return 0, fmt.Errorf("no insert data found")
	}

	failed := &database.BulkError{}
	for i := range v.Len() {
		if err := replace(v.Index(i).Interface()); err != nil {
			failed.Elements = append(failed.Elements, &database.BulkElement{Index: i, Message: err.Error()})
		}
	}
	if len(failed.Elements) > 0 {
		return count, failed
	}

	return count, nil
}

// find is the index of the row that has the same values in the keys, or -1.
func find(tableName string, t *table, keys []string, row map[string]any) (int, error) {
	cond := make(database.C, len(keys))
	for i, key := range keys {
		value := row[normalizeKey(key)]
		if !scalar(value).IsValid() {
			return -1, status.Errorf(codes.InvalidArgument, "%s: the record has no value in the key %q", tableName, key)
		}
		cond[i] = database.CE{Key: key, Value: value}
	}
	return slices.IndexFunc(t.data, func(row map[string]any) bool { return matchConditions(row, cond) }), nil
}

// ReplaceOne replaces a single document matching condition (upsert: insert if not found).
func (m *Mock) ReplaceOne(ctx context.Context, tableName string, condition database.C, data any) (count int, err error) {
	if err := checkConds(condition); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	table, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}

	newRow, err := structToMap(data)
	if err != nil {
		return 0, err
	}

	// Replace first matching row
	for i := range table.data {
		if matchConditions(table.data[i], condition) {
			if err := m.checkUnique(tableName, table, newRow, i); err != nil {
				return 0, err
			}
			table.data[i] = newRow
			return 1, nil
		}
	}

	// Not found: insert (upsert semantics, matching mongo SetUpsert(true))
	if err := m.checkUnique(tableName, table, newRow, -1); err != nil {
		return 0, err
	}
	table.data = append(table.data, newRow)
	return 1, nil
}

// Delete deletes documents matching the condition
func (m *Mock) Delete(ctx context.Context, tableName string, condition database.C) (count int, err error) {
	if err := checkConds(condition); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	table, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}

	// Filter out matching rows
	newData := make([]map[string]any, 0, len(table.data))
	for _, row := range table.data {
		if !matchConditions(row, condition) {
			newData = append(newData, row)
		} else {
			count++
		}
	}

	table.data = newData
	return count, nil
}

// DeleteOne deletes a single document matching the condition
func (m *Mock) DeleteOne(ctx context.Context, tableName string, condition database.C) (count int, err error) {
	if err := checkConds(condition); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	table, err := m.getOrCreateTable(tableName)
	if err != nil {
		return 0, err
	}

	// Find and delete first matching row
	for i, row := range table.data {
		if matchConditions(row, condition) {
			table.data = append(table.data[:i], table.data[i+1:]...)
			return 1, nil
		}
	}

	return 0, nil
}

// matching are copies of the rows that the conditions hold for, in the order
// sortBy, limit of them at most. The caller holds the lock.
func (m *Mock) matching(tableName string, condition database.C, sortBy []string, limit int) ([]map[string]any, error) {
	if err := checkConds(condition); err != nil {
		return nil, err
	}
	table, err := m.readTable(tableName)
	if err != nil {
		return nil, err
	}
	var matches []map[string]any
	for _, row := range table.data {
		if matchConditions(row, condition) {
			matches = append(matches, maps.Clone(row))
		}
	}
	if len(sortBy) > 0 {
		sortRows(matches, sortBy)
	}
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

// Find finds documents matching the condition
func (m *Mock) Find(ctx context.Context, tableName string, condition database.C, sortBy []string, limit int, arrayPtr any) error {
	m.mu.RLock()
	defer m.mu.RUnlock()

	matches, err := m.matching(tableName, condition, sortBy, limit)
	if err != nil {
		return err
	}
	return sliceToArray(matches, arrayPtr)
}

// FindOne finds a single document matching the condition
func (m *Mock) FindOne(ctx context.Context, tableName string, condition database.C, data any) error {
	m.mu.RLock()
	defer m.mu.RUnlock()

	matches, err := m.matching(tableName, condition, nil, 1)
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		return NewNotFoundError(tableName)
	}
	return mapToStruct(matches[0], data)
}

// FindRows returns a row iterator for streaming
func (m *Mock) FindRows(ctx context.Context, tableName string, condition database.C, sortBy []string, limit int, oneData any) (database.Row, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	matches, err := m.matching(tableName, condition, sortBy, limit)
	if err != nil {
		return nil, err
	}
	row := &mockRow{data: matches, current: -1}
	if t := reflect.TypeOf(oneData); t != nil && t.Kind() == reflect.Pointer {
		row.dataType = t.Elem()
	}
	return row, nil
}

// Exist checks if any document matches the condition
func (m *Mock) Exist(ctx context.Context, tableName string, condition database.C) (bool, error) {
	count, err := m.Count(ctx, tableName, condition)
	return count > 0, err
}

// Count counts documents matching the condition
func (m *Mock) Count(ctx context.Context, tableName string, condition database.C) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	matches, err := m.matching(tableName, condition, nil, 0)
	return int64(len(matches)), err
}

// sortRows sorts rows by the given sort fields
func sortRows(rows []map[string]any, sortBy []string) {
	slices.SortFunc(rows, func(a, b map[string]any) int {
		for _, field := range sortBy {
			field, desc := strings.CutPrefix(field, "-")

			// Normalize field key to snake_case for lookup
			normalizedField := normalizeKey(field)
			if c := compareValues(a[normalizedField], b[normalizedField]); c != 0 {
				if desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
}

// sliceToArray converts slice of maps to array of structs
func sliceToArray(matches []map[string]any, arrayPtr any) error {
	v := reflect.ValueOf(arrayPtr)
	if v.Kind() != reflect.Pointer {
		return fmt.Errorf("arrayPtr must be a pointer to slice")
	}

	v = v.Elem()
	if v.Kind() != reflect.Slice {
		return fmt.Errorf("arrayPtr must be a pointer to slice")
	}

	elemType := v.Type().Elem()
	pointers := elemType.Kind() == reflect.Pointer
	if pointers {
		elemType = elemType.Elem()
	}

	for _, match := range matches {
		elem := reflect.New(elemType)
		if err := mapToStruct(match, elem.Interface()); err != nil {
			return err
		}
		if pointers {
			v.Set(reflect.Append(v, elem))
		} else {
			v.Set(reflect.Append(v, elem.Elem()))
		}
	}

	return nil
}

// mockRow implements database.Row interface
type mockRow struct {
	data     []map[string]any
	current  int
	dataType reflect.Type // element type of FindRows' oneData; nil keeps raw maps
}

func (r *mockRow) Next() bool {
	r.current++
	return r.current < len(r.data)
}

func (r *mockRow) Decode() (any, error) {
	if r.current < 0 || r.current >= len(r.data) {
		return nil, NewInvalidArgumentError("row_position", "position out of range")
	}
	if r.dataType == nil {
		return r.data[r.current], nil
	}
	// Like the SQL and Mongo rows: a new *T decoded from the row.
	out := reflect.New(r.dataType).Interface()
	if err := mapToStruct(r.data[r.current], out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *mockRow) Close() error {
	r.data = nil
	return nil
}
