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
// SQLite whether a record was written.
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
	if s.scheme == schemePostgres {
		return s.insertOrFind(ctx, table, keys, r, set, setArgs)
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
			return false, inOtherIndex(table, keys)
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

func inOtherIndex(table string, keys []string) error {
	return status.Errorf(codes.AlreadyExists, "%s: another unique index than the one on %s has a record like this", table, keys)
}

// insertOrFind is insertUnlessThere on PostgreSQL. ON CONFLICT (keys) looks at one
// index only. Where the table has another unique one, and two callers have the same
// record at once, the server can say to one of them that this other index has it: an
// error, which ends a transaction. Without keys it looks at all of them. The
// statement begins with an insert of nothing, which the server refuses when there is
// no unique index on the keys.
func (s *SQL) insertOrFind(ctx context.Context, table string, keys []string, r database.D,
	set string, setArgs []any,
) (bool, error) {
	insert, args := insertSQL(table, []database.D{r})
	args = append(args, setArgs...)
	where := make([]string, len(keys))
	for i, key := range keys {
		where[i] = "`" + key + "` = ?"
		args = append(args, r[slices.IndexFunc(r, func(e database.E) bool { return e.Key == key })].Value)
	}
	find := fmt.Sprintf("SELECT 1 FROM `%s` WHERE %s", table, strings.Join(where, queryJoinAnd))
	if set != "" {
		find = fmt.Sprintf("UPDATE `%s` SET %s WHERE %s AND NOT EXISTS (SELECT 1 FROM _inserted) RETURNING 1",
			table, set, strings.Join(where, queryJoinAnd))
	}
	query := fmt.Sprintf("WITH _index AS (INSERT INTO `%[1]s` (%[2]s) SELECT %[2]s FROM `%[1]s` WHERE FALSE ON CONFLICT (%[2]s) DO NOTHING),"+
		" _inserted AS (%[3]s ON CONFLICT DO NOTHING RETURNING 1), _found AS (%[4]s)"+
		" SELECT (SELECT count(*) FROM _inserted), (SELECT count(*) FROM _found)",
		table, "`"+strings.Join(keys, "`,`")+"`", insert, find)
	args = s.timeArgs(args)
	for range 3 {
		var inserted, found int
		if err := s.QueryRowContext(ctx, query, args...).Scan(&inserted, &found); err != nil {
			return false, s.failure(ctx, err)
		}
		if inserted+found > 0 {
			return inserted > 0, nil
		}
		// What another caller has inserted while the statement ran is in the way of an
		// insert, but only the next statement finds it.
	}
	return false, inOtherIndex(table, keys)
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
