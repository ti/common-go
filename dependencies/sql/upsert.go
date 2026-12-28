package sql

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	gomysql "github.com/go-sql-driver/mysql"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// InsertNew implements database.Upserter.
func (s *SQL) InsertNew(ctx context.Context, table string, keys []string, doc any) (inserted bool, err error) {
	return s.insertUnlessThere(ctx, table, keys, doc, "", nil)
}

// Upsert implements database.Upserter.
func (s *SQL) Upsert(ctx context.Context, table string, keys []string, doc any, set database.D) error {
	if err := errors.Join(database.CheckUpdate(set), checkSet(set)); err != nil {
		return err
	}
	if len(set) == 0 {
		return status.Errorf(codes.InvalidArgument, "upsert %s: nothing to set, use InsertNew", table)
	}
	query, args, err := convertDocsToSet(s.scheme, s.compactMode, table, set)
	if err != nil {
		return err
	}
	_, err = s.insertUnlessThere(ctx, table, keys, doc, query, args)
	return err
}

// insertUnlessThere inserts doc, or changes the record with the same keys as set
// says, or leaves it when set is empty. It reports whether doc was inserted, or on
// PostgreSQL and SQLite whether a record was written.
func (s *SQL) insertUnlessThere(ctx context.Context, table string, keys []string, doc any,
	set string, setArgs []any,
) (bool, error) {
	if err := checkTable(table); err != nil {
		return false, err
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
	switch conflict := " ON CONFLICT (`" + strings.Join(keys, "`,`") + "`) DO "; {
	case s.scheme == schemeMysql:
		query += " ON DUPLICATE KEY UPDATE " + sameKeysSQL(table, keys)
		if set != "" {
			query += ", " + set
		}
	case set == "":
		query += conflict + "NOTHING"
	default:
		query += conflict + "UPDATE SET " + set
	}
	result, err := s.exec(ctx, query, s.timeArgs(append(args, setArgs...))...)
	if err != nil {
		if e, ok := errors.AsType[*gomysql.MySQLError](err); ok && e.Number == otherKeys {
			return false, status.Errorf(codes.AlreadyExists, "%s: another unique index than the one on %s has a record like this", table, keys)
		}
		return false, s.failure(ctx, err)
	}
	if s.scheme == schemeMysql {
		id, err := result.LastInsertId()
		return id != wasThere, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

const (
	// wasThere is what LastInsertId says on MySQL when the record was there. No
	// counter comes that far.
	wasThere = 1 << 62
	// otherKeys is the error of MySQL for a subquery with two records.
	otherKeys = 1242
)

// sameKeysSQL is the first assignment after ON DUPLICATE KEY UPDATE. It leaves the
// record as it is and says what the statement cannot be asked for:
//
//   - MySQL changes the record that is in the way in any unique index, and cannot
//     be told which one is meant. Where the keys differ it is another record, and
//     the assignment is an error on purpose.
//   - The number of changed records is the same for one that was inserted and one
//     that was there, if the connection counts what was found (clientFoundRows). So
//     LAST_INSERT_ID says it. Its argument looks at the record, because MariaDB
//     works out a constant one also when there is none.
func sameKeysSQL(table string, keys []string) string {
	same := make([]string, len(keys))
	for i, key := range keys {
		same[i] = fmt.Sprintf("`%s`.`%s` = VALUES(`%s`)", table, key, key)
	}
	return fmt.Sprintf("`%[1]s` = IF(LAST_INSERT_ID(IF(%[2]s, %[3]d, 0)), %[4]s, (SELECT %[4]s UNION ALL SELECT %[4]s))",
		keys[0], strings.Join(same, queryJoinAnd), wasThere, "`"+table+"`.`"+keys[0]+"`")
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
