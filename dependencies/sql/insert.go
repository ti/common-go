package sql

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// maxParams is how many parameters a statement of SQLite can have. A server takes
// twice as many.
const maxParams = 32766

// record is what InsertOne writes of a value: the columns that are not empty.
func (s *SQL) record(data any) (database.D, error) {
	columns, err := columnsOf(s.scheme, data, false)
	if s.project != "" {
		columns = append(database.D{{Key: "project", Value: s.project}}, columns...)
	}
	return columns, err
}

// InsertOne insert one data
func (s *SQL) InsertOne(ctx context.Context, table string, data any) error {
	r, err := s.record(data)
	if err = errors.Join(checkTable(table), err); err != nil {
		return err
	}
	_, err = s.insert(ctx, table, []database.D{r})
	return err
}

// Insert writes a record, or each one of a slice, as InsertOne does. When one of
// them fails, none is written.
func (s *SQL) Insert(ctx context.Context, table string, docs any) (count int, err error) {
	data := reflect.ValueOf(docs)
	if data.Kind() != reflect.Slice {
		if err = s.InsertOne(ctx, table, docs); err != nil {
			return 0, err
		}
		return 1, nil
	}
	if data.Len() == 0 {
		return 0, errors.New("no insert data found")
	}
	if err = checkTable(table); err != nil {
		return 0, err
	}
	records := make([]database.D, data.Len())
	for i := range records {
		if records[i], err = s.record(data.Index(i).Interface()); err != nil {
			return 0, status.Errorf(codes.InvalidArgument, "record %d: %s", i, status.Convert(err).Message())
		}
	}
	if s.together(records) == len(records) {
		return s.insert(ctx, table, records)
	}
	err = s.atomically(ctx, func(s *SQL) error {
		for len(records) > 0 {
			n := s.together(records)
			inserted, err := s.insert(ctx, table, records[:n])
			if err != nil {
				return err
			}
			count += inserted
			records = records[n:]
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *SQL) insert(ctx context.Context, table string, records []database.D) (int, error) {
	query, args := insertSQL(table, records)
	return s.ExecQuery(ctx, query, s.timeArgs(args)...)
}

// together is how many of the records, from the first one on, fit into one
// statement. SQLite has no DEFAULT in a list of values, so there they have the same
// columns.
func (s *SQL) together(records []database.D) int {
	same := func(a, b database.E) bool { return a.Key == b.Key }
	params := 0
	for i, r := range records {
		params += len(r)
		if i > 0 && (params > maxParams || s.scheme == schemeSQLite && !slices.EqualFunc(r, records[0], same)) {
			return i
		}
	}
	return len(records)
}

// insertSQL is one INSERT of the records. A column that a record leaves out has its
// default there, as if the record was inserted alone.
func insertSQL(table string, records []database.D) (query string, args []any) {
	var columns []string
	at := map[string]int{}
	for _, r := range records {
		for _, e := range r {
			if _, ok := at[e.Key]; !ok {
				at[e.Key] = len(columns)
				columns = append(columns, "`"+e.Key+"`")
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "INSERT INTO `%s` (%s) VALUES ", table, strings.Join(columns, ","))
	for i, r := range records {
		if i > 0 {
			b.WriteString(",")
		}
		row := make([]*any, len(columns)) // nil for a column that the record leaves out
		for j := range r {
			row[at[r[j].Key]] = &r[j].Value
		}
		for j, value := range row {
			b.WriteString(map[bool]string{true: "(", false: ","}[j == 0])
			if value == nil {
				b.WriteString("DEFAULT")
				continue
			}
			b.WriteString("?")
			args = append(args, *value)
		}
		b.WriteString(")")
	}
	return b.String(), args
}

// atomically runs fn in a transaction. In the one of the handle, if it has one, a
// failure undoes what fn has done and leaves the rest.
func (s *SQL) atomically(ctx context.Context, fn func(s *SQL) error) error {
	if s.tx == nil {
		return database.Transact(ctx, s, func(_ context.Context, tx database.Database) error {
			return fn(tx.(*SQL))
		})
	}
	if _, err := s.ExecQuery(ctx, "SAVEPOINT atomically"); err != nil {
		return err
	}
	if err := fn(s); err != nil {
		_, undone := s.ExecQuery(ctx, "ROLLBACK TO SAVEPOINT atomically")
		return errors.Join(err, undone)
	}
	_, err := s.ExecQuery(ctx, "RELEASE SAVEPOINT atomically")
	return err
}
