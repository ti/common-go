package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// env is the URI of a server, without which the test is skipped.
func env(t *testing.T, name string) string {
	t.Helper()
	uri := os.Getenv(name)
	if uri == "" {
		t.Skipf("%s is not set", name)
	}
	return uri
}

func open(t *testing.T, uri string) *SQL {
	t.Helper()
	db, err := New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db.(*SQL)
}

// eachServer runs fn against the servers that are configured.
func eachServer(t *testing.T, fn func(t *testing.T, s *SQL)) {
	t.Helper()
	for _, name := range []string{"TEST_POSTGRES_URI", "TEST_MYSQL_URI"} {
		t.Run(name, func(t *testing.T) { fn(t, open(t, env(t, name))) })
	}
}

func (s *SQL) mustExec(t *testing.T, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := s.ExecQuery(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// analyze tells the server how many records there are, so that its plan is one for many.
func (s *SQL) analyze(t *testing.T, table string) {
	t.Helper()
	s.mustExec(t, map[string]string{schemePostgres: "ANALYZE ", schemeMysql: "ANALYZE TABLE ", schemeSQLite: "ANALYZE "}[s.scheme]+table)
}

// plan is how the engine runs a statement.
func (s *SQL) plan(t *testing.T, query string, args ...any) string {
	t.Helper()
	explain := map[string]string{schemePostgres: "EXPLAIN ", schemeMysql: "EXPLAIN FORMAT=TREE ", schemeSQLite: "EXPLAIN QUERY PLAN "}[s.scheme]
	rows, err := s.QueryContext(t.Context(), explain+query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string // the last column
		into := make([]any, len(columns))
		for i := range into {
			into[i] = new(any)
		}
		into[len(into)-1] = &line
		if err := rows.Scan(into...); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan.String()
}

// The three conditions on a list use an index, on texts and on numbers.
func TestListsUseTheIndex(t *testing.T) {
	type row struct {
		ID      int64    `json:"id"`
		Labels  []string `json:"labels"`
		Numbers []int64  `json:"numbers"`
	}
	rows := make([]*row, 5000)
	for i := range rows {
		rows[i] = &row{ID: int64(i + 1), Labels: []string{fmt.Sprintf("l%d", i), fmt.Sprintf("m%d", i)}, Numbers: []int64{int64(i), int64(-i)}}
	}
	eachServer(t, func(t *testing.T, s *SQL) {
		types, index := "labels text[], numbers bigint[]", "USING gin (%s)"
		casts := map[string]string{"labels": "labels", "numbers": "numbers"}
		if s.scheme == schemeMysql {
			types, index = "labels json, numbers json", "((%s))"
			casts = map[string]string{"labels": "CAST(labels AS CHAR(64) ARRAY)", "numbers": "CAST(numbers AS SIGNED ARRAY)"}
		}
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_lists", "CREATE TABLE dbtest_lists (id bigint PRIMARY KEY, "+types+")")
		defer s.mustExec(t, "DROP TABLE dbtest_lists")
		if n, err := s.Insert(t.Context(), "dbtest_lists", rows); err != nil || n != len(rows) {
			t.Fatalf("Insert = %d, %v", n, err)
		}
		for column, cast := range casts {
			s.mustExec(t, fmt.Sprintf("CREATE INDEX dbtest_lists_%s ON dbtest_lists "+index, column, cast))
		}
		s.analyze(t, "dbtest_lists")
		for _, tc := range []struct {
			cond database.CE
			want int
		}{
			{database.CE{Key: "labels", Value: "l7", C: database.Contains}, 1},
			{database.CE{Key: "labels", Value: []string{"l7", "m7"}, C: database.ContainsAll}, 1},
			{database.CE{Key: "labels", Value: []string{"l7", "l8"}, C: database.ContainsAny}, 2},
			{database.CE{Key: "numbers", Value: 7, C: database.Contains}, 1},
			{database.CE{Key: "numbers", Value: []int64{7, -7}, C: database.ContainsAll}, 1},
			{database.CE{Key: "numbers", Value: []int64{7, 8}, C: database.ContainsAny}, 2},
		} {
			where, args, err := s.where(database.C{tc.cond})
			if err != nil {
				t.Fatal(err)
			}
			plan := s.plan(t, "SELECT id FROM dbtest_lists WHERE "+where, args...)
			if want := "dbtest_lists_" + tc.cond.Key; !strings.Contains(plan, want) {
				t.Errorf("%s: the plan does not use %s:\n%s", where, want, plan)
			}
			if n, err := s.Count(t.Context(), "dbtest_lists", database.C{tc.cond}); err != nil || n != int64(tc.want) {
				t.Errorf("%s: %d records, %v; want %d", where, n, err, tc.want)
			}
		}
	})
}

// Each page goes on after the last record of the one before. In one direction it begins
// there in the index too, and reads none again of the many that have the same time.
func TestPagesOfOneMoment(t *testing.T) {
	const table = "dbtest_moments"
	type row struct {
		Owner string    `json:"owner"`
		At    time.Time `json:"at"`
		ID    string    `json:"id"`
		Body  string    `json:"body"`
	}
	rows := make([]*row, 2500)
	for i := range rows {
		rows[i] = &row{Owner: "a", At: time.Date(2026, 3, 4, 5, i/1200, 0, 0, time.UTC), ID: fmt.Sprintf("%04d", i), Body: "b"}
	}
	owner := database.C{{Key: "owner", Value: "a"}}
	begins := map[string][2]string{ // what the plan has, and what it has not
		schemePostgres: {"AND (ROW(at, id) ", "Filter:"},
		schemeMysql:    {"Index range scan", "Filter:"}, // the ranges are of all the columns
		schemeSQLite:   {"(owner=? AND (at,id)", "USE TEMP B-TREE"},
	}
	check := func(t *testing.T, s *SQL) {
		s.mustExec(t, "DROP TABLE IF EXISTS "+table)
		if err := s.EnsureTable(t.Context(), &row{}, WithTableName(table), WithPrimaryKey("id"),
			WithIndexes(database.Index{Fields: []string{"owner", "at", "id"}})); err != nil {
			t.Fatal(err)
		}
		defer s.mustExec(t, "DROP TABLE "+table)
		if _, err := s.Insert(t.Context(), table, rows); err != nil {
			t.Fatal(err)
		}
		s.analyze(t, table)
		for _, order := range [][]string{{"at", "id"}, {"-at", "-id"}, {"-at", "id"}} {
			var all, paged []*row
			err := s.Find(t.Context(), table, owner, order, 0, &all)
			for after := []any(nil); err == nil; {
				var page []*row
				err = s.FindAfter(t.Context(), table, owner, order, after, 700, &page)
				if paged = append(paged, page...); len(page) < 700 {
					break
				}
				after = []any{page[len(page)-1].At, page[len(page)-1].ID}
			}
			if err != nil || len(all) != len(rows) || !reflect.DeepEqual(paged, all) {
				t.Errorf("%v: %d records in pages, %d at once, %v; want the same %d", order, len(paged), len(all), err, len(rows))
			}
			if order[0] == "-at" && order[1] == "id" {
				continue // no comparison says that, so the page begins at the time
			}
			where, args := keysetSQL(s.scheme, order, []any{rows[600].At, rows[600].ID})
			plan := s.plan(t, fmt.Sprintf("SELECT * FROM %s WHERE owner = ? AND %s ORDER BY %s, %s LIMIT 50",
				table, where, getSortValue(order[0]), getSortValue(order[1])), s.timeArgs(append([]any{"a"}, args...))...)
			if want := begins[s.scheme]; !strings.Contains(plan, want[0]) || strings.Contains(plan, want[1]) {
				t.Errorf("%v: %s is not looked up in the index:\n%s", order, where, plan)
			}
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, open(t, "sqlite::memory:?loc=UTC")) })
	eachServer(t, check)
}

// What a server says when it gives up a statement, by the reason.
func TestGivenUp(t *testing.T) {
	first, more := database.C{{Key: "id", Value: 1}}, database.D{{Key: "n", Value: database.Inc(1)}}
	change := func(ctx context.Context, tx *SQL) error {
		_, err := tx.UpdateOne(ctx, "dbtest_waits", first, more)
		return err
	}
	run := func(statement string) func(ctx context.Context, tx *SQL) error {
		return func(ctx context.Context, tx *SQL) error {
			_, err := tx.ExecQuery(ctx, statement)
			return err
		}
	}
	eachServer(t, func(t *testing.T, s *SQL) {
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_waits", "CREATE TABLE dbtest_waits (id bigint PRIMARY KEY, n bigint)",
			"INSERT INTO dbtest_waits VALUES (1, 0)")
		defer s.mustExec(t, "DROP TABLE dbtest_waits")
		holder, err := s.StartTransaction(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback() }()
		if err := change(t.Context(), s.WithTransaction(t.Context(), holder).(*SQL)); err != nil {
			t.Fatal(err)
		}
		wait, long, end := "SET LOCAL lock_timeout = '50ms'", "SELECT pg_sleep(5)", "SELECT pg_terminate_backend(pg_backend_pid())"
		limit := "SET LOCAL statement_timeout = '50ms'"
		if s.scheme == schemeMysql {
			wait, long, end = "SET innodb_lock_wait_timeout = 1", "SELECT n FROM dbtest_waits WHERE SLEEP(5)", "KILL CONNECTION_ID()"
			limit = "SET max_execution_time = 50"
		}
		for _, tc := range []struct {
			name   string
			before string
			call   func(ctx context.Context, tx *SQL) error
			want   codes.Code
		}{
			{"a lock that does not come", wait, change, codes.Aborted},
			{"a lock that is not waited for", "", run("SELECT n FROM dbtest_waits FOR UPDATE NOWAIT"), codes.Aborted},
			{"a statement that takes too long", limit, run(long), codes.DeadlineExceeded},
			{"a caller who has gone", "", func(ctx context.Context, tx *SQL) error {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(50*time.Millisecond, cancel)
				return change(ctx, tx)
			}, codes.Canceled},
			{"a caller without more time", "", func(ctx context.Context, tx *SQL) error {
				ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
				return change(ctx, tx)
			}, codes.DeadlineExceeded},
			{"a connection that the server ends", "", func(ctx context.Context, tx *SQL) error {
				_ = run(end)(ctx, tx)
				return run("SELECT n FROM dbtest_waits")(ctx, tx)
			}, codes.Unavailable},
		} {
			tx, err := s.StartTransaction(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			in := s.WithTransaction(t.Context(), tx).(*SQL)
			if tc.before != "" {
				in.mustExec(t, tc.before)
			}
			if err := tc.call(t.Context(), in); status.Code(err) != tc.want {
				t.Errorf("%s: %v, want %s", tc.name, err, tc.want)
			}
			_ = tx.Rollback()
		}
	})
}

// What is found only when a transaction ends has a code too.
func TestCommitThatFails(t *testing.T) {
	type row struct {
		ID int64 `json:"id"`
		N  int64 `json:"n"`
	}
	t.Run("TEST_POSTGRES_URI", func(t *testing.T) {
		s := open(t, env(t, "TEST_POSTGRES_URI"))
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_ends", "CREATE TABLE dbtest_ends (id bigint UNIQUE DEFERRABLE INITIALLY DEFERRED, n bigint)")
		defer s.mustExec(t, "DROP TABLE dbtest_ends")
		insert := func(ctx context.Context, tx database.Database) error {
			return errors.Join(tx.InsertOne(ctx, "dbtest_ends", &row{ID: 1}), tx.InsertOne(ctx, "dbtest_ends", &row{ID: 1}))
		}
		if err := database.Transact(t.Context(), s, insert); status.Code(err) != codes.AlreadyExists {
			t.Errorf("a key that is there twice at the end: %v, want AlreadyExists", err)
		}

		// Each of two counts what is there, and inserts one more: one of them has to do it again.
		var txs []database.Transaction
		for id := range 2 {
			tx, err := s.StartTransaction(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			in := s.WithTransaction(t.Context(), tx).(*SQL)
			in.mustExec(t, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
			n, err := in.Count(t.Context(), "dbtest_ends", nil)
			if err = errors.Join(err, in.InsertOne(t.Context(), "dbtest_ends", &row{ID: int64(id + 1), N: n + 1})); err != nil {
				t.Fatal(err)
			}
			txs = append(txs, tx)
		}
		if err := txs[0].Commit(); err != nil {
			t.Fatal(err)
		}
		if err := s.Commit(t.Context(), txs[1]); !database.IsConflict(err) {
			t.Errorf("the second of two that depend on each other: %v, want a conflict", err)
		}
	})
	eachServer(t, func(t *testing.T, s *SQL) {
		end := map[string]string{schemePostgres: "SELECT pg_terminate_backend(pg_backend_pid())", schemeMysql: "KILL CONNECTION_ID()"}[s.scheme]
		err := database.Transact(t.Context(), s, func(ctx context.Context, tx database.Database) error {
			_, _ = tx.(*SQL).ExecQuery(ctx, end)
			return nil
		})
		if status.Code(err) != codes.Unavailable {
			t.Errorf("a connection that is gone: %v, want Unavailable", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		err = database.Transact(ctx, s, func(context.Context, database.Database) error {
			cancel()
			time.Sleep(20 * time.Millisecond) // the pool rolls it back meanwhile
			return nil
		})
		if status.Code(err) != codes.Canceled {
			t.Errorf("a caller who has gone before the end: %v, want Canceled", err)
		}
	})
}

// A program that has more to say in a transaction takes it as what it is.
func TestTransactionOfTheDriver(t *testing.T) {
	tx, err := open(t, "sqlite::memory:").StartTransaction(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, ok := tx.(*sql.Tx); !ok {
		t.Errorf("StartTransaction gives a %T, want a *sql.Tx", tx)
	}
}

// The same record from several callers at once, in a table with two unique indexes: one
// inserts it, the others find it, whichever index says so first.
func TestSameRecordAtOnce(t *testing.T) {
	type row struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
		N     int64  `json:"n"`
	}
	const rounds, callers = 50, 8
	keys, more := []string{"id"}, database.D{{Key: "n", Value: database.Inc(1)}}
	check := func(t *testing.T, s *SQL) {
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_same", "CREATE TABLE dbtest_same (id bigint PRIMARY KEY, email varchar(20) UNIQUE, n bigint)")
		defer s.mustExec(t, "DROP TABLE dbtest_same")
		var inserted atomic.Int64
		errs := make(chan error, 2*rounds*callers)
		for round := range int64(rounds) {
			var wg sync.WaitGroup
			for caller := range callers {
				call := func(ctx context.Context, db database.Database) error {
					ok, err := database.InsertNew(ctx, db, "dbtest_same", keys, &row{ID: 2 * round, Email: fmt.Sprint(2 * round), N: 1})
					if ok {
						inserted.Add(1)
					}
					other := &row{ID: 2*round + 1, Email: fmt.Sprint(2*round + 1), N: 1}
					return errors.Join(err, database.Upsert(ctx, db, "dbtest_same", keys, other, more))
				}
				wg.Go(func() {
					if caller%2 == 0 {
						errs <- call(t.Context(), s)
					} else {
						errs <- database.Transact(t.Context(), s, call)
					}
				})
			}
			wg.Wait()
		}
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		var sum int64
		if err := s.QueryRowContext(t.Context(), "SELECT sum(n) FROM dbtest_same").Scan(&sum); err != nil || sum != rounds*(1+callers) || inserted.Load() != rounds {
			t.Errorf("%d inserted, and all together %d, %v; want %d and %d", inserted.Load(), sum, err, rounds, rounds*(1+callers))
		}

		// An address that somebody else has is an error, and the transaction goes on.
		if err := database.Transact(t.Context(), s, func(ctx context.Context, tx database.Database) error {
			_, err := database.InsertNew(ctx, tx, "dbtest_same", keys, &row{ID: -1, Email: "1"})
			for _, err := range []error{err, database.Upsert(ctx, tx, "dbtest_same", keys, &row{ID: -1, Email: "1"}, more)} {
				if status.Code(err) != codes.AlreadyExists {
					t.Errorf("an address that is taken: %v, want AlreadyExists", err)
				}
			}
			return database.Upsert(ctx, tx, "dbtest_same", keys, &row{ID: 1, Email: "1"}, more)
		}); err != nil {
			t.Error(err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, open(t, "sqlite::memory:")) })
	eachServer(t, check)
}

// A server that takes no more connections is unavailable, and may be there again.
func TestTooManyConnections(t *testing.T) {
	eachServer(t, func(t *testing.T, s *SQL) {
		if s.scheme == schemePostgres {
			s.mustExec(t, "DROP ROLE IF EXISTS dbtest_few", "CREATE ROLE dbtest_few LOGIN PASSWORD 'few' CONNECTION LIMIT 1")
			defer s.mustExec(t, "DROP ROLE dbtest_few")
		} else {
			s.mustExec(t, "DROP USER IF EXISTS dbtest_few", "CREATE USER dbtest_few IDENTIFIED BY 'few' WITH MAX_USER_CONNECTIONS 1",
				"GRANT ALL ON *.* TO dbtest_few")
			defer s.mustExec(t, "DROP USER dbtest_few")
		}
		uri, err := url.Parse(env(t, map[string]string{schemePostgres: "TEST_POSTGRES_URI", schemeMysql: "TEST_MYSQL_URI"}[s.scheme]))
		if err != nil {
			t.Fatal(err)
		}
		uri.User = url.UserPassword("dbtest_few", "few")
		few := open(t, uri.String())
		tx, err := few.StartTransaction(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := few.StartTransaction(t.Context()); status.Code(err) != codes.Unavailable {
			t.Errorf("one more connection than the user may have: %v, want Unavailable", err)
		}
		if _, err := few.ExecQuery(t.Context(), "SELECT 1"); status.Code(err) != codes.Unavailable {
			t.Errorf("a statement that needs one: %v, want Unavailable", err)
		}
	})
}

// A proxy takes a connection also while no server is behind it, and ends it before
// anybody has said a word.
func TestConnectionThatEndsWhileItIsOpened(t *testing.T) {
	proxy, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			go func() {
				// Nothing is left unread, or the client is told of a reset and not of an end.
				_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
				_, _ = conn.Read(make([]byte, 1024))
				_ = conn.Close()
			}()
		}
	}()
	for scheme, uri := range map[string]string{
		schemePostgres: "postgres://user:password@" + proxy.Addr().String() + "/db?sslmode=disable",
		schemeMysql:    "user:password@tcp(" + proxy.Addr().String() + ")/db",
	} {
		t.Run(scheme, func(t *testing.T) {
			pool, err := sql.Open(scheme, uri)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Over(pool, scheme)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close(t.Context()) }()
			for name, call := range map[string]func() error{
				"a transaction": func() error { _, err := s.StartTransaction(t.Context()); return err },
				"a statement":   func() error { _, err := s.ExecQuery(t.Context(), "SELECT 1"); return err },
				"a question":    func() error { _, err := s.Count(t.Context(), "notes", nil); return err },
			} {
				if err := call(); status.Code(err) != codes.Unavailable {
					t.Errorf("%s: %v, want Unavailable", name, err)
				}
			}
		})
	}
}

// A result that ends before its last record is an error, not a shorter result.
func TestResultThatBreaks(t *testing.T) {
	type row struct {
		ID int64 `json:"id"`
		N  int64 `json:"n"`
	}
	check := func(t *testing.T, s *SQL, expr string) {
		t.Helper()
		s.mustExec(t, "DROP VIEW IF EXISTS dbtest_broken", "CREATE VIEW dbtest_broken AS WITH RECURSIVE all_of(i) AS"+
			" (SELECT 1 UNION ALL SELECT i + 1 FROM all_of WHERE i < 1000) SELECT i AS id, "+expr+" AS n FROM all_of")
		defer s.mustExec(t, "DROP VIEW dbtest_broken")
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
	t.Run("sqlite", func(t *testing.T) {
		check(t, open(t, "sqlite::memory:"), "abs(CASE i WHEN 900 THEN -9223372036854775808 ELSE i END)")
	})
	t.Run("TEST_POSTGRES_URI", func(t *testing.T) { check(t, open(t, env(t, "TEST_POSTGRES_URI")), "1 / (900 - i)") })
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
	if want := "INSERT INTO `t` (`a`,`b`) VALUES (?,DEFAULT),(?,?),(DEFAULT,DEFAULT)"; query != want || !slices.Equal(args, []any{1, 3, 2}) {
		t.Errorf("insertSQL = %s %v, want %s [1 3 2]", query, args, want)
	}
}
