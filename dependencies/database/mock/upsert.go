package mock

import (
	"context"
	"maps"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// InsertNew implements database.Upserter.
func (m *Mock) InsertNew(_ context.Context, tableName string, keys []string, doc any) (inserted bool, err error) {
	return m.insertUnlessThere(tableName, keys, doc, nil)
}

// Upsert implements database.Upserter.
func (m *Mock) Upsert(_ context.Context, tableName string, keys []string, doc any, set database.D) error {
	if err := database.CheckUpdate(set); err != nil {
		return err
	}
	if len(set) == 0 {
		return status.Errorf(codes.InvalidArgument, "upsert %s: nothing to set, use InsertNew", tableName)
	}
	fields, err := setOf(set)
	if err != nil {
		return err
	}
	_, err = m.insertUnlessThere(tableName, keys, doc, fields)
	return err
}

func (m *Mock) insertUnlessThere(tableName string, keys []string, doc any, set map[string]any) (inserted bool, err error) {
	if len(keys) == 0 {
		return false, status.Errorf(codes.InvalidArgument, "%s: no keys", tableName)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	table, err := m.getOrCreateTable(tableName)
	if err != nil {
		return false, err
	}
	row, err := structToMap(doc)
	if err != nil {
		return false, err
	}
	i, err := find(tableName, table, keys, row)
	if err != nil || i >= 0 && len(set) == 0 {
		return false, err
	}
	if i < 0 {
		if err := m.checkUnique(tableName, table, row, -1); err != nil {
			return false, err
		}
		table.data = append(table.data, row)
		return true, nil
	}
	changed := maps.Clone(table.data[i])
	if err := apply(changed, set); err != nil {
		return false, err
	}
	if err := m.checkUnique(tableName, table, changed, i); err != nil {
		return false, err
	}
	table.data[i] = changed
	return false, nil
}
