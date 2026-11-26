package sql_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/sql"
	"github.com/ti/common-go/dependencies/sql/migrate"
)

// The contract of the counters is in the conformance suite (dbtest). Here:
// what is particular to SQL. The table comes from EnsureCounterTable.
func TestCounters(t *testing.T) {
	eachEngine(t, func(t *testing.T, uri string) {
		ctx := t.Context()
		db, err := database.New(ctx, uri)
		if err != nil {
			t.Fatal(err)
		}
		raw := db.(*sql.SQL)
		const table = "dbtest_project_counters"
		// Also runs as cleanup, when t.Context() is already cancelled.
		drop := func() { _, _ = raw.ExecQuery(context.Background(), "DROP TABLE IF EXISTS `"+table+"`") }
		drop()
		t.Cleanup(func() {
			drop()
			_ = db.Close(context.Background())
		})
		for range 2 { // idempotent
			if err := raw.EnsureCounterTable(ctx, table); err != nil {
				t.Fatalf("EnsureCounterTable: %v", err)
			}
		}
		get := func(view database.Database, key string) int64 {
			t.Helper()
			n, err := view.GetCounter(ctx, table, key)
			if err != nil {
				t.Fatalf("GetCounter %s: %v", key, err)
			}
			return n
		}
		// Without a project.
		for _, n := range []int64{1, 5} {
			if err := db.IncrCounter(ctx, table, "orders", 100, n); err != nil {
				t.Fatalf("IncrCounter: %v", err)
			}
		}
		if err := db.DecrCounter(ctx, table, "orders", 2); err != nil {
			t.Fatalf("DecrCounter: %v", err)
		}
		if n := get(db, "orders"); n != 103 {
			t.Fatalf("counter = %d, want 103", n)
		}
		if _, err := raw.ExecQuery(ctx, "DELETE FROM `"+table+"`"); err != nil {
			t.Fatal(err)
		}
		// The views of GetDatabase have counters of their own under the same
		// key; the project is a bound parameter.
		a, _ := db.GetDatabase(ctx, "tenant-a")
		b, _ := db.GetDatabase(ctx, "o'brien' OR '1'='1")
		for _, step := range []struct {
			view  database.Database
			delta int64
		}{{a, 1}, {b, 10}, {a, 1}, {b, -4}, {a, 1}} {
			if step.delta > 0 {
				err = step.view.IncrCounter(ctx, table, "orders", 1, step.delta)
			} else {
				err = step.view.DecrCounter(ctx, table, "orders", -step.delta)
			}
			if err != nil {
				t.Fatalf("step %+d: %v", step.delta, err)
			}
		}
		if got := []int64{get(a, "orders"), get(b, "orders"), get(a, "missing")}; !slices.Equal(got, []int64{3, 6, 0}) {
			t.Fatalf("counters of the views = %v, want [3 6 0]", got)
		}
		var rows int
		if err := raw.QueryRowContext(ctx, "SELECT count(*) FROM `"+table+"`").Scan(&rows); err != nil || rows != 2 {
			t.Fatalf("rows in the counter table = %d, %v (want one per project)", rows, err)
		}
		// A view inside a transaction.
		err = database.Transact(ctx, a, func(ctx context.Context, tx database.Database) error {
			if err := tx.IncrCounter(ctx, table, "orders", 1, 7); err != nil {
				return err
			}
			if err := tx.IncrCounter(ctx, table, "created_in_tx", 1, 1); err != nil {
				return err
			}
			return status.Error(codes.Aborted, "roll back")
		})
		if status.Code(err) != codes.Aborted {
			t.Fatalf("Transact: %v", err)
		}
		if got := []int64{get(a, "orders"), get(a, "created_in_tx")}; !slices.Equal(got, []int64{3, 0}) {
			t.Fatalf("after rollback = %v, want [3 0]", got)
		}
		// Table names are checked; a missing table is NotFound.
		for _, bad := range []string{"t; DROP TABLE x", "a b", ""} {
			if err := db.IncrCounter(ctx, bad, "k", 1, 1); status.Code(err) != codes.InvalidArgument {
				t.Errorf("IncrCounter on table %q: %v", bad, err)
			}
			if err := db.DecrCounter(ctx, bad, "k", 1); status.Code(err) != codes.InvalidArgument {
				t.Errorf("DecrCounter on table %q: %v", bad, err)
			}
			if _, err := db.GetCounter(ctx, bad, "k"); status.Code(err) != codes.InvalidArgument {
				t.Errorf("GetCounter on table %q: %v", bad, err)
			}
		}
		if err := db.IncrCounter(ctx, "dbtest_no_such_table", "k", 1, 1); status.Code(err) != codes.NotFound {
			t.Errorf("IncrCounter on a missing table: %v", err)
		}
	})
}

func TestCounterTableSQL(t *testing.T) {
	// What EnsureCounterTable creates, per dialect.
	type counterRow struct {
		Key   string `json:"key"`
		Count int64  `json:"count" sql:"notnull"`
	}
	for dialect, want := range map[string]string{
		migrate.Postgres: `"project" varchar(64) COLLATE "C" NOT NULL DEFAULT '', "key" text COLLATE "C" NOT NULL, "count" bigint NOT NULL, PRIMARY KEY ("project", "key")`,
		migrate.MySQL:    "`project` varchar(64) COLLATE utf8mb4_bin NOT NULL DEFAULT '', `key` varchar(255) COLLATE utf8mb4_bin NOT NULL, `count` bigint NOT NULL, PRIMARY KEY (`project`, `key`)",
		migrate.SQLite:   "`project` text NOT NULL DEFAULT '', `key` text NOT NULL, `count` integer NOT NULL, PRIMARY KEY (`project`, `key`)",
	} {
		got, err := sql.CreateTableSQL(dialect, counterRow{}, sql.WithTableName("counters"), sql.WithPrimaryKey("key"), sql.WithProjectColumn())
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v, %v", dialect, got, err)
		}
		if flat := strings.Join(strings.Fields(got[0]), " "); !strings.Contains(flat, want) {
			t.Errorf("%s:\n got %s\nwant it to contain %s", dialect, flat, want)
		}
	}
}
