package sql

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// InsertNew implements database.Upserter.
func (s *SQL) InsertNew(ctx context.Context, table string, keys []string, doc any) (inserted bool, err error) {
	return s.insertUnlessThere(ctx, table, keys, doc, "NOTHING", nil)
}

// Upsert implements database.Upserter.
func (s *SQL) Upsert(ctx context.Context, table string, keys []string, doc any, set database.D) error {
	if err := database.CheckUpdate(set); err != nil {
		return err
	}
	if err := checkSet(set); err != nil {
		return err
	}
	if len(set) == 0 {
		return status.Errorf(codes.InvalidArgument, "upsert %s: nothing to set, use InsertNew", table)
	}
	query, args, err := convertDocsToSet(s.scheme, s.compactMode, table, set)
	if err != nil {
		return err
	}
	_, err = s.insertUnlessThere(ctx, table, keys, doc, "UPDATE SET "+query, args)
	return err
}

// insertUnlessThere inserts doc, or does what then says when the unique index on
// keys has a record with the same values. It reports whether a record was written.
func (s *SQL) insertUnlessThere(ctx context.Context, table string, keys []string, doc any,
	then string, thenArgs []any,
) (bool, error) {
	if err := checkTable(table); err != nil {
		return false, err
	}
	if s.scheme == schemeMysql {
		return false, status.Error(codes.Unimplemented, "InsertNew and Upsert on mysql")
	}
	r, err := s.keyedRecord(table, keys, doc)
	if err != nil {
		return false, err
	}
	if s.project != "" {
		// The unique indexes of a table with projects have it too (WithProjectColumn).
		keys = append([]string{"project"}, keys...)
	}
	query, args := insertSQL(table, []database.D{r})
	query += " ON CONFLICT (`" + strings.Join(keys, "`,`") + "`) DO " + then
	n, err := s.ExecQuery(ctx, query, s.timeArgs(append(args, thenArgs...))...)
	return n > 0, err
}

// keyedRecord is what InsertOne writes of doc, and each of the keys: one that is 0
// or an empty text, which InsertOne leaves to the default of the column, is what
// the other records are compared with.
func (s *SQL) keyedRecord(table string, keys []string, doc any) (database.D, error) {
	r, err := s.record(doc)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "%s: no keys", table)
	}
	whole, err := columnsOf(s.scheme, doc, true)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		is := func(e database.E) bool { return e.Key == key }
		if slices.ContainsFunc(r, is) {
			continue
		}
		i := slices.IndexFunc(whole, is)
		if i < 0 || whole[i].Value == nil {
			// To a unique index no two NULLs are the same.
			return nil, status.Errorf(codes.InvalidArgument, "%s: the record has no value in the key %q", table, key)
		}
		r = append(r, whole[i])
	}
	return r, nil
}
