package sql_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/database/query"
	"github.com/ti/common-go/dependencies/sql"
)

// openSQLite opens uri and runs the statements.
func openSQLite(t *testing.T, uri string, stmts ...string) *sql.SQL {
	t.Helper()
	db, err := database.New(t.Context(), uri)
	if err != nil {
		t.Fatalf("open %s: %v", uri, err)
	}
	t.Cleanup(func() { _ = db.Close(t.Context()) })
	raw := db.(*sql.SQL)
	for _, stmt := range stmts {
		if _, err := raw.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return raw
}

type sqliteKV struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const sqliteKVTable = "CREATE TABLE kv (id text NOT NULL PRIMARY KEY, name text NOT NULL)"

func TestSQLiteURIForms(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Chdir(dir)
	abs := filepath.ToSlash(filepath.Join(dir, "with space", "abs.db"))
	for _, stmt := range []string{"sqlite:data/rel.db", "sqlite://" + strings.ReplaceAll(abs, " ", "%20")} {
		// SQLite creates the file, not its directory.
		_, err := database.New(ctx, stmt)
		if err == nil {
			t.Fatalf("%s: want an error for a missing directory", stmt)
		}
	}
	for name, uri := range map[string]string{
		"relative": "sqlite:rel.db",
		"absolute": "sqlite://" + filepath.ToSlash(filepath.Join(dir, "abs.db")),
		"escaped":  "sqlite://" + filepath.ToSlash(filepath.Join(dir, "a%20b%3Fc.db")),
	} {
		db := openSQLite(t, uri, sqliteKVTable)
		if err := db.InsertOne(ctx, "kv", &sqliteKV{ID: "1", Name: name}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = db.Close(ctx)
		// The data is in the file: another handle reads it.
		var got sqliteKV
		if err := openSQLite(t, uri).FindOne(ctx, "kv", database.C{{Key: "id", Value: "1"}}, &got); err != nil || got.Name != name {
			t.Fatalf("%s reopened: %+v, %v", name, got, err)
		}
	}
	for _, file := range []string{"rel.db", "abs.db", "a b?c.db"} {
		if matches, _ := filepath.Glob(filepath.Join(dir, file)); len(matches) != 1 {
			t.Errorf("file %q was not created in %s", file, dir)
		}
	}
	// An in-memory database belongs to its handle, and all the connections
	// of the handle see it.
	for _, uri := range []string{"sqlite::memory:", "sqlite:///:memory:"} {
		a, b := openSQLite(t, uri, sqliteKVTable), openSQLite(t, uri, sqliteKVTable)
		if err := a.InsertOne(ctx, "kv", &sqliteKV{ID: "1", Name: "a"}); err != nil {
			t.Fatal(err)
		}
		a.SetMaxIdleConns(0) // the pool closes every connection it gets back
		for range 3 {
			if n, err := a.Count(ctx, "kv", nil); err != nil || n != 1 {
				t.Fatalf("%s: count = %d, %v", uri, n, err)
			}
		}
		if n, err := b.Count(ctx, "kv", nil); err != nil || n != 0 {
			t.Fatalf("%s: a second handle sees %d rows of the first, %v", uri, n, err)
		}
	}
	for _, uri := range []string{"sqlite://data/app.db", "sqlite:", "sqlite:///", "sqlite::memory:?log=verbose", "sqlite::memory:?loc=Nowhere"} {
		if _, err := database.New(ctx, uri); err == nil {
			t.Errorf("%s: want an error", uri)
		}
	}
}

// The defaults a service wants, and a URI that sets its own.
func TestSQLitePragmas(t *testing.T) {
	pragma := func(db *sql.SQL, name string) (v string) {
		t.Helper()
		if err := db.DB.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&v); err != nil {
			t.Fatalf("PRAGMA %s: %v", name, err)
		}
		return v
	}
	uri := sqliteURI(t)
	db := openSQLite(t, uri)
	for name, want := range map[string]string{"journal_mode": "wal", "busy_timeout": "5000", "foreign_keys": "1", "synchronous": "1"} {
		if got := pragma(db, name); got != want {
			t.Errorf("default %s = %s, want %s", name, got, want)
		}
	}
	own := openSQLite(t, sqliteURI(t)+"?_pragma=journal_mode(DELETE)&_busy_timeout=100&_pragma=foreign_keys(0)")
	for name, want := range map[string]string{"journal_mode": "delete", "busy_timeout": "100", "foreign_keys": "0", "synchronous": "1"} {
		if got := pragma(own, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if got := pragma(openSQLite(t, "sqlite::memory:"), "busy_timeout"); got != "5000" {
		t.Errorf("in-memory busy_timeout = %s", got)
	}
}

// Times are text in UTC whatever the loc option and the declared column
// type, so that they compare correctly; loc is the zone of the values read.
func TestSQLiteTime(t *testing.T) {
	ctx := t.Context()
	type event struct {
		ID string    `json:"id"`
		At time.Time `json:"at"`
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip(err)
	}
	for _, columnType := range []string{"text", "datetime", "timestamp"} {
		db := openSQLite(t, sqliteURI(t)+"?loc=Asia%2FShanghai",
			"CREATE TABLE events (id text NOT NULL PRIMARY KEY, at "+columnType+" NOT NULL)")
		// The same instant written from two zones, and a later one whose
		// wall clock in its own zone is earlier.
		base := time.Date(2026, 3, 4, 5, 6, 7, 120000000, time.UTC)
		events := []*event{
			{ID: "a", At: base},
			{ID: "b", At: base.In(shanghai)},
			{ID: "c", At: base.Add(time.Hour).In(time.FixedZone("west", -8*3600))},
		}
		if _, err := db.Insert(ctx, "events", events); err != nil {
			t.Fatalf("%s: %v", columnType, err)
		}
		var stored string
		if err := db.DB.QueryRowContext(ctx, "SELECT CAST(at AS text) FROM events WHERE id = 'b'").Scan(&stored); err != nil ||
			stored != "2026-03-04 05:06:07.120000" {
			t.Fatalf("%s: stored %q, %v", columnType, stored, err)
		}
		var got []*event
		if err := db.Find(ctx, "events", database.C{{Key: "at", Value: base.In(shanghai), C: database.Lte}}, []string{"id"}, 0, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || !got[0].At.Equal(base) || !got[1].At.Equal(base) {
			t.Fatalf("%s: rows up to the instant = %+v", columnType, got)
		}
		if name := got[0].At.Location().String(); name != "Asia/Shanghai" {
			t.Errorf("%s: read in zone %s, want the loc option", columnType, name)
		}
		got = nil
		if err := db.Find(ctx, "events", nil, []string{"-at"}, 1, &got); err != nil || len(got) != 1 || got[0].ID != "c" {
			t.Fatalf("%s: latest = %+v, %v", columnType, got, err)
		}
		if n, err := db.UpdateOne(ctx, "events", database.C{{Key: "id", Value: "a"}},
			database.D{{Key: "at", Value: base.Add(2 * time.Hour)}}); err != nil || n != 1 {
			t.Fatalf("%s: update = %d, %v", columnType, n, err)
		}
		var one event
		if err := db.FindOne(ctx, "events", database.C{{Key: "at", Value: base.Add(time.Hour), C: database.Gt}}, &one); err != nil || one.ID != "a" {
			t.Fatalf("%s: after the update = %+v, %v", columnType, one, err)
		}
	}
}

// Conditions and updates inside JSON columns.
func TestSQLiteJSON(t *testing.T) {
	ctx := t.Context()
	type group struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	}
	type profile struct {
		City string `json:"city"`
		Age  int    `json:"age"`
	}
	type account struct {
		ID      string            `json:"id"`
		Tags    []string          `json:"tags"`
		Groups  []*group          `json:"groups"`
		Profile *profile          `json:"profile"`
		Attrs   map[string]string `json:"attrs"`
	}
	db := openSQLite(t, "sqlite::memory:",
		"CREATE TABLE accounts (id text NOT NULL PRIMARY KEY, tags text, `groups` text, profile text, attrs text)")
	if _, err := db.Insert(ctx, "accounts", []*account{
		{ID: "1", Tags: []string{"a", "b"}, Groups: []*group{{ID: "g1", Role: "admin"}, {ID: "g2", Role: "user"}},
			Profile: &profile{City: "Paris", Age: 30}, Attrs: map[string]string{"k": "v"}},
		{ID: "2", Tags: []string{"b"}, Groups: []*group{{ID: "g2", Role: "admin"}},
			Profile: &profile{City: "Oslo", Age: 40}, Attrs: map[string]string{"k": "w"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertOne(ctx, "accounts", &account{ID: "3"}); err != nil { // every JSON column is NULL
		t.Fatal(err)
	}
	ids := func(cond database.C) string {
		t.Helper()
		var rows []*account
		if err := db.Find(ctx, "accounts", cond, []string{"id"}, 0, &rows); err != nil {
			t.Fatalf("Find %v: %v", cond, err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	for _, tc := range []struct {
		cond database.CE
		want string
	}{
		{database.CE{Key: "profile.city", Value: "Paris"}, "1"},
		{database.CE{Key: "profile.city", Value: "Paris", C: database.Ne}, "2"},
		{database.CE{Key: "profile.age", Value: 35, C: database.Gt}, "2"},
		{database.CE{Key: "profile.city", Value: []string{"Paris", "Oslo"}, C: database.In}, "1,2"},
		{database.CE{Key: "profile.city", Value: []string{}, C: database.In}, ""},
		{database.CE{Key: "attrs.k", Value: "w"}, "2"},
		{database.CE{Key: "groups[*].id", Value: "g2"}, "1,2"},
		{database.CE{Key: "groups[*].id", Value: "g1"}, "1"},
		{database.CE{Key: "groups[*].role", Value: []string{"user", "guest"}, C: database.In}, "1"},
		{database.CE{Key: "tags[*].", Value: "a"}, "1"},
		{database.CE{Key: "tags", Value: "b", C: database.Contains}, "1,2"},
		{database.CE{Key: "tags", Value: "zz", C: database.Contains}, ""},
	} {
		if got := ids(database.C{tc.cond}); got != tc.want {
			t.Errorf("%s %v %v: got %q, want %q", tc.cond.Key, tc.cond.C, tc.cond.Value, got, tc.want)
		}
	}
	// A hostile value is a bound parameter here too.
	if got := ids(database.C{{Key: "profile.city", Value: "x' OR '1'='1"}}); got != "" {
		t.Errorf("injection through a JSON condition matched %q", got)
	}
	// "-groups[*].id" removes the matching objects from the array.
	if n, err := db.UpdateOne(ctx, "accounts", database.C{{Key: "id", Value: "1"}},
		database.D{{Key: "-groups[*].id", Value: "g1"}}); err != nil || n != 1 {
		t.Fatalf("remove from the array: %d, %v", n, err)
	}
	var got account
	if err := db.FindOne(ctx, "accounts", database.C{{Key: "id", Value: "1"}}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 1 || got.Groups[0].ID != "g2" || got.Groups[0].Role != "user" {
		t.Fatalf("groups after the removal = %+v", got.Groups)
	}
	if !slices.Equal(got.Tags, []string{"a", "b"}) || got.Profile.City != "Paris" || got.Attrs["k"] != "v" {
		t.Fatalf("the other columns changed: %+v", got)
	}
	// Whole JSON values are replaced by an update.
	if _, err := db.UpdateOne(ctx, "accounts", database.C{{Key: "id", Value: "3"}},
		database.D{{Key: "tags", Value: []string{"n"}}, {Key: "profile", Value: &profile{City: "Rome"}}}); err != nil {
		t.Fatal(err)
	}
	if got := ids(database.C{{Key: "tags", Value: "n", C: database.Contains}, {Key: "profile.city", Value: "Rome"}}); got != "3" {
		t.Errorf("after the update of JSON columns: %q", got)
	}
}

// A text column that may not be NULL has the empty text where there is no list.
// It reads as none, and to a change it is an empty one.
func TestSQLiteChangesOfEmptyText(t *testing.T) {
	type tagged struct {
		ID   string   `json:"id"`
		Tags []string `json:"tags"`
	}
	db := openSQLite(t, "sqlite::memory:",
		"CREATE TABLE tagged (id text NOT NULL PRIMARY KEY, tags text NOT NULL DEFAULT '')", "INSERT INTO tagged (id) VALUES ('1')")
	for _, step := range []struct {
		change database.Change
		want   []string
	}{
		{database.Pull("a"), nil},
		{database.AddToSet("a"), []string{"a"}},
		{database.AddToSet("b"), []string{"a", "b"}},
	} {
		var got tagged
		cond := database.C{{Key: "id", Value: "1"}}
		if _, err := db.UpdateOne(t.Context(), "tagged", cond, database.D{{Key: "tags", Value: step.change}}); err != nil {
			t.Fatalf("%v: %v", step.change, err)
		}
		if err := db.FindOne(t.Context(), "tagged", cond, &got); err != nil || !slices.Equal(got.Tags, step.want) {
			t.Errorf("after %v: %q, %v; want %q", step.change, got.Tags, err, step.want)
		}
	}
}

func TestSQLiteErrors(t *testing.T) {
	ctx := t.Context()
	db := openSQLite(t, "sqlite::memory:", sqliteKVTable,
		"CREATE TABLE auto (_id integer PRIMARY KEY AUTOINCREMENT, id text NOT NULL UNIQUE, name text)")
	if err := db.InsertOne(ctx, "kv", &sqliteKV{ID: "1", Name: "a"}); err != nil {
		t.Fatal(err)
	}
	for what, tc := range map[string]struct {
		err  error
		want codes.Code
	}{
		"primary key":   {db.InsertOne(ctx, "kv", &sqliteKV{ID: "1", Name: "b"}), codes.AlreadyExists},
		"not null":      {db.InsertOne(ctx, "kv", &sqliteKV{ID: "2"}), codes.InvalidArgument},
		"missing table": {db.InsertOne(ctx, "nope", &sqliteKV{ID: "1"}), codes.NotFound},
		"no row":        {db.FindOne(ctx, "kv", database.C{{Key: "id", Value: "9"}}, &sqliteKV{}), codes.NotFound},
		"identifier":    {db.FindOne(ctx, "kv", database.C{{Key: "id` = 1 --", Value: "9"}}, &sqliteKV{}), codes.InvalidArgument},
	} {
		if status.Code(tc.err) != tc.want {
			t.Errorf("%s: got %v, want code %s", what, tc.err, tc.want)
		}
	}
	if err := db.InsertOne(ctx, "auto", &sqliteKV{ID: "1", Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertOne(ctx, "auto", &sqliteKV{ID: "1", Name: "b"}); !database.IsAlreadyExists(err) {
		t.Errorf("unique column: %v", err)
	}
	if err := db.AutoExpirieData(ctx, "kv", "name"); status.Code(err) != codes.Unimplemented {
		t.Errorf("AutoExpirieData: %v", err)
	}
	if err := db.EnsureDatabase(ctx); err != nil {
		t.Errorf("EnsureDatabase: %v", err)
	}
	if name := database.SystemName(db); name != "sqlite" {
		t.Errorf("SystemName = %q", name)
	}
}

// Page-number and cursor queries; the cursor is the `_id` column.
func TestSQLitePageAndStream(t *testing.T) {
	ctx := t.Context()
	db := openSQLite(t, "sqlite::memory:",
		"CREATE TABLE auto (_id integer PRIMARY KEY AUTOINCREMENT, id text NOT NULL UNIQUE, name text)")
	rows := make([]*sqliteKV, 0, 7)
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		rows = append(rows, &sqliteKV{ID: id, Name: "n"})
	}
	if _, err := db.Insert(ctx, "auto", rows); err != nil {
		t.Fatal(err)
	}
	page, err := query.PageQuery[sqliteKV](ctx, db, "auto", &database.PageQueryRequest{
		Filters: database.C{{Key: "name", Value: "n"}}, Sort: []string{"-id"}, Page: 2, Limit: 3,
	})
	if err != nil || page.Total != 7 || len(page.Data) != 3 || page.Data[0].ID != "d" {
		t.Fatalf("PageQuery = %+v, %v", page, err)
	}
	var (
		got   []string
		token string
	)
	for range 4 {
		out, err := query.StreamQuery[sqliteKV](ctx, db, "auto", &database.StreamQueryRequest{PageToken: token, Limit: 3, NoCount: true})
		if err != nil {
			t.Fatalf("StreamQuery: %v", err)
		}
		for _, r := range out.Data {
			got = append(got, r.ID)
		}
		if token = out.PageToken; len(out.Data) < 3 {
			break
		}
	}
	if want := []string{"g", "f", "e", "d", "c", "b", "a"}; !slices.Equal(got, want) {
		t.Fatalf("StreamQuery order = %v, want %v", got, want)
	}
}

// A database in memory is gone when its last connection closes. The handle holds
// one, so it survives the end of the idle ones and a limit of one connection.
func TestSQLiteInMemoryPool(t *testing.T) {
	ctx := t.Context()
	record := &sqliteKV{ID: "1", Name: "here"}
	find := func(db *sql.SQL) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var got sqliteKV
		return db.FindOne(ctx, "kv", database.C{{Key: "id", Value: "1"}}, &got)
	}
	t.Run("no idle connection is kept", func(t *testing.T) {
		db := openSQLite(t, "sqlite::memory:?maxIdleConns=0", sqliteKVTable)
		if err := db.InsertOne(ctx, "kv", record); err != nil {
			t.Fatal(err)
		}
		if open := db.Stats().OpenConnections; open != 1 {
			t.Errorf("%d connections are open, want the one that is held", open)
		}
		if err := find(db); err != nil {
			t.Error(err)
		}
	})
	t.Run("idle connections end", func(t *testing.T) {
		db := openSQLite(t, "sqlite::memory:?connMaxIdleTime=1ms", sqliteKVTable)
		if err := db.InsertOne(ctx, "kv", record); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); db.Stats().OpenConnections > 1; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no idle connection has been closed")
			}
		}
		if err := find(db); err != nil {
			t.Error(err)
		}
	})
	t.Run("one connection at a time", func(t *testing.T) {
		db := openSQLite(t, "sqlite::memory:?maxOpenConns=1", sqliteKVTable)
		if err := db.InsertOne(ctx, "kv", record); err != nil {
			t.Fatal(err)
		}
		if err := find(db); err != nil {
			t.Error(err)
		}
	})
}
