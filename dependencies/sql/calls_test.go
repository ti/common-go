package sql

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// connect opens the server that the variable names, or skips the test.
func connect(t *testing.T, env string) *SQL {
	t.Helper()
	uri := os.Getenv(env)
	if uri == "" {
		t.Skipf("%s is not set", env)
	}
	db, err := New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db.(*SQL)
}

func (s *SQL) mustExec(t *testing.T, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := s.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// The three conditions on a list use a GIN index of PostgreSQL, on texts and on
// numbers.
func TestListsUseTheIndex(t *testing.T) {
	s := connect(t, "TEST_POSTGRES_URI")
	s.mustExec(t, "DROP TABLE IF EXISTS dbtest_lists",
		"CREATE TABLE dbtest_lists (id bigint PRIMARY KEY, labels text[], numbers bigint[])",
		"INSERT INTO dbtest_lists SELECT i, ARRAY['l' || i % 5000, 'all'], ARRAY[i % 5000, -1] FROM generate_series(1, 20000) i",
		"CREATE INDEX dbtest_lists_labels ON dbtest_lists USING gin (labels)",
		"CREATE INDEX dbtest_lists_numbers ON dbtest_lists USING gin (numbers)",
		"ANALYZE dbtest_lists")
	defer s.mustExec(t, "DROP TABLE dbtest_lists")
	for _, cond := range []database.CE{
		{Key: "labels", Value: "l7", C: database.Contains},
		{Key: "labels", Value: []string{"l7", "all"}, C: database.ContainsAll},
		{Key: "labels", Value: []string{"l7", "l8"}, C: database.ContainsAny},
		{Key: "numbers", Value: 7, C: database.Contains},
		{Key: "numbers", Value: []int64{7, -1}, C: database.ContainsAll},
		{Key: "numbers", Value: []int64{7, 8}, C: database.ContainsAny},
	} {
		where, args, err := s.where(database.C{cond})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.QueryContext(t.Context(), "EXPLAIN SELECT id FROM dbtest_lists WHERE "+where, args...)
		if err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if want := "Index Scan on dbtest_lists_" + cond.Key; !strings.Contains(plan.String(), want) {
			t.Errorf("%s: no %q in the plan:\n%s", where, want, plan.String())
		}
	}
}

// What a server says when it gives up a statement, by the reason.
func TestGivenUp(t *testing.T) {
	s := connect(t, "TEST_POSTGRES_URI")
	s.mustExec(t, "DROP TABLE IF EXISTS dbtest_waits", "CREATE TABLE dbtest_waits (id bigint PRIMARY KEY, n bigint)",
		"INSERT INTO dbtest_waits VALUES (1, 0)")
	defer s.mustExec(t, "DROP TABLE dbtest_waits")
	first, more := database.C{{Key: "id", Value: 1}}, database.D{{Key: "n", Value: database.Inc(1)}}
	holder, err := s.StartTransaction(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := s.WithTransaction(t.Context(), holder).UpdateOne(t.Context(), "dbtest_waits", first, more); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		call func(ctx context.Context, tx *SQL) error
		want codes.Code
	}{
		{"a lock that does not come", func(ctx context.Context, tx *SQL) error {
			tx.exec(t, "SET LOCAL lock_timeout = '50ms'")
			_, err := tx.UpdateOne(ctx, "dbtest_waits", first, more)
			return err
		}, codes.Aborted},
		{"a statement that takes too long", func(ctx context.Context, tx *SQL) error {
			tx.exec(t, "SET LOCAL statement_timeout = '50ms'")
			_, err := tx.UpdateOne(ctx, "dbtest_waits", first, more)
			return err
		}, codes.DeadlineExceeded},
		{"a caller who has gone", func(ctx context.Context, tx *SQL) error {
			ctx, cancel := context.WithCancel(ctx)
			time.AfterFunc(50*time.Millisecond, cancel)
			_, err := tx.UpdateOne(ctx, "dbtest_waits", first, more)
			return err
		}, codes.Canceled},
		{"a caller without more time", func(ctx context.Context, tx *SQL) error {
			ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			_, err := tx.UpdateOne(ctx, "dbtest_waits", first, more)
			return err
		}, codes.DeadlineExceeded},
		{"a connection that the server ends", func(ctx context.Context, tx *SQL) error {
			_, err := tx.ExecQuery(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
			return err
		}, codes.Unavailable},
	} {
		tx, err := s.StartTransaction(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = tc.call(t.Context(), s.WithTransaction(t.Context(), tx).(*SQL))
		if status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, err, tc.want)
		}
		_ = tx.Rollback()
	}
}

func (s *SQL) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := s.ExecQuery(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// A result that ends before its last record is an error, not a shorter result.
func TestResultThatBreaks(t *testing.T) {
	s := connect(t, "TEST_POSTGRES_URI")
	s.mustExec(t, "DROP VIEW IF EXISTS dbtest_broken",
		"CREATE VIEW dbtest_broken AS SELECT i AS id, 1 / (900 - i) AS n FROM generate_series(1, 1000) AS i")
	defer s.mustExec(t, "DROP VIEW dbtest_broken")
	type row struct {
		ID int64 `json:"id"`
		N  int64 `json:"n"`
	}
	ctx := t.Context()
	var list []*row
	rows, err := s.FindRows(ctx, "dbtest_broken", nil, nil, 0, &row{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Close(); err == nil || n == 0 {
		t.Errorf("FindRows: Close = %v after %d records, want what has ended them", err, n)
	}
	_, page := PageQuery[row](ctx, s, "dbtest_broken", &database.PageQueryRequest{NoCount: true})
	for name, err := range map[string]error{
		"Find":      s.Find(ctx, "dbtest_broken", nil, nil, 0, &list),
		"FindAfter": s.FindAfter(ctx, "dbtest_broken", nil, []string{"id"}, []any{1}, 0, &list),
		"Run":       s.Run(ctx, "SELECT id, n FROM dbtest_broken", nil, &list),
		"PageQuery": page,
	} {
		if err == nil || len(list) != 0 {
			t.Errorf("%s: %d records and the error %v, want an error alone", name, len(list), err)
		}
	}
}

// A thousand records with the same fields are one statement, and so are records
// with different ones on a server.
func TestInsertIsOneStatement(t *testing.T) {
	type row struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Note string `json:"note"`
	}
	same, different := make([]database.D, 1000), make([]database.D, 1000)
	for scheme, want := range map[string]bool{schemePostgres: true, schemeMysql: true, schemeSQLite: false} {
		s := &SQL{scheme: scheme}
		for i := range same {
			r := &row{ID: int64(i + 1), Name: "n"}
			same[i], _ = s.record(r)
			if i%2 == 0 {
				r.Note = "x"
			}
			different[i], _ = s.record(r)
		}
		if n := s.together(same); n != len(same) {
			t.Errorf("%s: %d of %d records with the same fields in one statement", scheme, n, len(same))
		}
		if n := s.together(different); (n == len(different)) != want {
			t.Errorf("%s: %d of %d records with different fields in one statement", scheme, n, len(different))
		}
	}
	query, args := insertSQL("t", []database.D{{{Key: "a", Value: 1}}, {{Key: "b", Value: 2}, {Key: "a", Value: 3}}, {}})
	if want := "INSERT INTO `t` (`a`,`b`) VALUES (?,DEFAULT),(?,?),(DEFAULT,DEFAULT)"; query != want || fmt.Sprint(args) != "[1 3 2]" {
		t.Errorf("insertSQL = %s %v, want %s [1 3 2]", query, args, want)
	}
}
