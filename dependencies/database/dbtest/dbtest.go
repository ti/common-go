// Package dbtest is the conformance suite of the storage layer: one set of
// behavioural tests that every database.Database backend must pass, so that
// code tested against the mock behaves the same on PostgreSQL, MySQL, SQLite
// and MongoDB.
//
// The backends of this module run it in their own tests (SQLite always, the
// servers when TEST_POSTGRES_URI, TEST_MYSQL_URI or TEST_MONGODB_URI is set). A
// product with its own backend, or its own wrapper around one, can run it
// too.
package dbtest

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

// Table is the table the suite reads and writes. SQL backends must create it
// first with Migrations; document stores create it on the first write.
const Table = "dbtest_items"

// CounterTable is the table of the counters the suite increments. SQL
// backends must create it first with Migrations as well.
const CounterTable = "dbtest_counters"

// Migrations holds the SQL schema of Table, CounterTable, MemberTable and
// LabelTable for dependencies/sql/migrate (directory "migrations").
//
//go:embed migrations/*.sql
var Migrations embed.FS

// Item is the entity of the suite.
type Item struct {
	ID         string    `json:"id"`
	Owner      string    `json:"owner"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Labels     []string  `json:"labels"`
	Rank       int64     `json:"rank"`
	Etag       string    `json:"etag"`
	CreateTime time.Time `json:"create_time"`
	// DueTime has no value (NULL, an absent field) unless a test sets it.
	DueTime *timestamppb.Timestamp `json:"due_time"`
	// Nor have Numbers and Score.
	Numbers []int64  `json:"numbers"`
	Score   *float64 `json:"score"`
}

// Options describe what the engine under test can do.
type Options struct {
	// TimePrecision is the precision the engine stores a time.Time with:
	// time.Microsecond for SQL (the default), time.Millisecond for MongoDB.
	TimePrecision time.Duration
	// NoTransactions skips the transaction tests (a standalone MongoDB).
	NoTransactions bool
	// NoLocks: the backend is no database.Locker (MongoDB, the mock).
	NoLocks bool
	// OneWriter: a second transaction waits at its beginning (SQLite).
	OneWriter bool
	// Open opens another handle on the engine, with the tables of the suite. The
	// test of Close ends it; without Open that test is skipped.
	Open func(t *testing.T) database.Database
}

// Schema is the schema of the suite's collection.
var Schema = database.Schema{
	Table:   Table,
	Scope:   "owner",
	Version: "etag",
	OrderBy: []string{"-create_time", "-id"},
}

// Run runs the suite against db. It deletes the content of Table first.
func Run(t *testing.T, db database.Database, opts Options) {
	t.Helper()
	if opts.TimePrecision == 0 {
		opts.TimePrecision = time.Microsecond
	}
	s := &suite{db: db, opts: opts, base: time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC).Truncate(opts.TimePrecision)}
	s.items = database.MustCollection[Item](db, Schema)
	if err := database.EnsureIndexes(t.Context(), db, Table,
		database.Index{Fields: []string{"id"}, Unique: true},
		database.Index{Fields: []string{"owner", "-create_time", "-id"}},
	); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}
	// Idempotent: a second replica doing the same at startup must be fine.
	if err := database.EnsureIndexes(t.Context(), db, Table, database.Index{Fields: []string{"id"}, Unique: true}); err != nil {
		t.Fatalf("EnsureIndexes again: %v", err)
	}
	for _, tc := range []struct {
		name string
		fn   func(*testing.T)
	}{
		{"HealthCheck", s.testHealth},
		{"CreateGet", s.testCreateGet},
		{"Conditions", s.testConditions},
		{"AnyOf", s.testAnyOf},
		{"Lists", s.testLists},
		{"NoValue", s.testNoValue},
		{"Nil", s.testNil},
		{"TimePointers", s.testTimePointers},
		{"Reads", s.testReads},
		{"PartOfRecord", s.testPartOfRecord},
		{"Embedded", s.testEmbedded},
		{"Updates", s.testUpdates},
		{"Changes", s.testChanges},
		{"ChangesOfNoValue", s.testChangesOfNoValue},
		{"ChangesOfMembers", s.testChangesOfMembers},
		{"ConcurrentChanges", s.testConcurrentChanges},
		{"PatchChanges", s.testPatchChanges},
		{"Replace", s.testReplace},
		{"Scope", s.testScope},
		{"CompareAndSwap", s.testCompareAndSwap},
		{"ConcurrentWriters", s.testConcurrentWriters},
		{"List", s.testList},
		{"PageTokens", s.testPageTokens},
		{"InsertMany", s.testInsertMany},
		{"InsertNew", s.testInsertNew},
		{"Upsert", s.testUpsert},
		{"SparseIndexes", s.testSparseIndexes},
		{"Transactions", s.testTransactions},
		{"Locks", s.testLocks},
		{"Counters", s.testCounters},
		{"Close", s.testClose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.reset(t)
			tc.fn(t)
		})
	}
	s.reset(t)
}

type suite struct {
	db    database.Database
	opts  Options
	items *database.Collection[Item]
	base  time.Time
}

func (s *suite) reset(t *testing.T) {
	t.Helper()
	if _, err := s.db.Delete(t.Context(), Table, database.C{{Key: "id", Value: "", C: database.Ne}}); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if _, err := s.db.Delete(t.Context(), CounterTable, database.C{{Key: "key", Value: "", C: database.Ne}}); err != nil {
		t.Fatalf("reset counters: %v", err)
	}
	if _, err := s.db.Delete(t.Context(), MemberTable, database.C{{Key: "user_id", Value: int64(-1), C: database.Gt}}); err != nil {
		t.Fatalf("reset members: %v", err)
	}
	if _, err := s.db.Delete(t.Context(), LabelTable, database.C{{Key: "id", Value: "", C: database.Ne}}); err != nil {
		t.Fatalf("reset labels: %v", err)
	}
}

func (s *suite) item(n int, owner string) *Item {
	return &Item{
		ID: fmt.Sprintf("i%03d", n), Owner: owner, Title: fmt.Sprintf("title %d", n), Body: "body",
		Labels: []string{"all", fmt.Sprintf("mod%d", n%3)}, Rank: int64(n), Etag: "v1",
		// Two items share each timestamp, so the id must break ties.
		CreateTime: s.base.Add(time.Duration(n/2) * time.Second),
	}
}

func (s *suite) seed(t *testing.T, owner string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if err := s.items.Scope(owner).Create(t.Context(), s.item(i, owner)); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
}

func wantCode(t *testing.T, err error, want codes.Code, what string) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("%s: got %v (code %s), want code %s", what, err, status.Code(err), want)
	}
}

func (s *suite) testHealth(t *testing.T) {
	if err := database.HealthCheck(s.db)(t.Context()); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	if name := database.SystemName(s.db); name == "" || name == "unknown" {
		t.Fatalf("SystemName = %q", name)
	}
}

func (s *suite) testCreateGet(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	in := s.item(1, "")
	if err := alice.Create(ctx, in); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if in.Owner != "alice" {
		t.Fatalf("Create did not stamp the scope: owner = %q", in.Owner)
	}
	got, err := alice.Get(ctx, "i001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != in.ID || got.Owner != "alice" || got.Title != in.Title || got.Body != in.Body ||
		!slices.Equal(got.Labels, in.Labels) || got.Rank != in.Rank || got.Etag != in.Etag {
		t.Fatalf("Get = %+v, want %+v", got, in)
	}
	if !got.CreateTime.Equal(in.CreateTime) {
		t.Fatalf("time did not round-trip at %s precision: got %s, want %s",
			s.opts.TimePrecision, got.CreateTime.Format(time.RFC3339Nano), in.CreateTime.Format(time.RFC3339Nano))
	}
	wantCode(t, alice.Create(ctx, s.item(1, "alice")), codes.AlreadyExists, "duplicate Create")
	if !database.IsAlreadyExists(alice.Create(ctx, s.item(1, "alice"))) {
		t.Fatal("IsAlreadyExists is false for a duplicate")
	}
	_, err = alice.Get(ctx, "missing")
	wantCode(t, err, codes.NotFound, "Get missing")
	if !database.IsNotFound(err) {
		t.Fatal("IsNotFound is false for a missing record")
	}
	if ok, err := alice.Exists(ctx, "i001"); err != nil || !ok {
		t.Fatalf("Exists = %v, %v", ok, err)
	}
	if ok, err := alice.Exists(ctx, "missing"); err != nil || ok {
		t.Fatalf("Exists(missing) = %v, %v", ok, err)
	}
	// A record without the optional fields reads back with empty values.
	if err := alice.Create(ctx, &Item{ID: "bare", CreateTime: s.base}); err != nil {
		t.Fatalf("Create bare: %v", err)
	}
	bare, err := alice.Get(ctx, "bare")
	if err != nil || bare.Body != "" || len(bare.Labels) != 0 || bare.Rank != 0 {
		t.Fatalf("bare = %+v, %v", bare, err)
	}
}

// testConditions exercises the raw Database interface the way repositories
// with hand-written queries use it.
func (s *suite) testConditions(t *testing.T) {
	ctx := t.Context()
	s.seed(t, "alice", 6) // ranks 1..6; create_time base+0s (1), +1s (2,3), +2s (4,5), +3s (6)
	ids := func(cond database.C, sortBy []string, limit int) []string {
		t.Helper()
		var rows []*Item
		if err := s.db.Find(ctx, Table, cond, sortBy, limit, &rows); err != nil {
			t.Fatalf("Find %v: %v", cond, err)
		}
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	check := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
	}
	asc := []string{"id"}
	check("Eq", ids(database.C{{Key: "rank", Value: int64(3)}}, asc, 0), "i003")
	check("Ne", ids(database.C{{Key: "rank", Value: int64(3), C: database.Ne}}, asc, 0), "i001", "i002", "i004", "i005", "i006")
	check("Lt", ids(database.C{{Key: "rank", Value: int64(3), C: database.Lt}}, asc, 0), "i001", "i002")
	check("Lte", ids(database.C{{Key: "rank", Value: int64(3), C: database.Lte}}, asc, 0), "i001", "i002", "i003")
	check("Gt", ids(database.C{{Key: "rank", Value: int64(4), C: database.Gt}}, asc, 0), "i005", "i006")
	check("Gte", ids(database.C{{Key: "rank", Value: int64(4), C: database.Gte}}, asc, 0), "i004", "i005", "i006")
	check("In", ids(database.C{{Key: "id", Value: []string{"i002", "i005"}, C: database.In}}, asc, 0), "i002", "i005")
	check("Nin", ids(database.C{{Key: "id", Value: []string{"i002", "i005"}, C: database.Nin}}, asc, 0), "i001", "i003", "i004", "i006")
	check("In nothing", ids(database.C{{Key: "id", Value: []string{}, C: database.In}}, asc, 0))
	check("Nin nothing", ids(database.C{{Key: "id", Value: []string{}, C: database.Nin}, {Key: "rank", Value: int64(2), C: database.Lte}}, asc, 0),
		"i001", "i002")
	check("Contains", ids(database.C{{Key: "labels", Value: "mod0", C: database.Contains}}, asc, 0), "i003", "i006")
	check("time Lt", ids(database.C{{Key: "create_time", Value: s.base.Add(2 * time.Second), C: database.Lt}}, asc, 0),
		"i001", "i002", "i003")
	check("time Eq", ids(database.C{{Key: "create_time", Value: s.base.Add(2 * time.Second)}}, asc, 0), "i004", "i005")
	check("AND", ids(database.C{{Key: "owner", Value: "alice"}, {Key: "rank", Value: int64(2), C: database.Gt},
		{Key: "labels", Value: "mod1", C: database.Contains}}, asc, 0), "i004")
	check("sort desc, limit", ids(database.C{{Key: "owner", Value: "alice"}}, []string{"-create_time", "-id"}, 3),
		"i006", "i005", "i004")

	// Conditions that name one field more than once hold together.
	check("range", ids(database.C{{Key: "rank", Value: int64(2), C: database.Gt}, {Key: "rank", Value: int64(5), C: database.Lte}}, asc, 0),
		"i003", "i004", "i005")
	check("range without some", ids(database.C{{Key: "rank", Value: int64(2), C: database.Gte},
		{Key: "rank", Value: int64(3), C: database.Ne}, {Key: "rank", Value: int64(5), C: database.Ne}}, asc, 0), "i002", "i004", "i006")
	check("In and In", ids(database.C{{Key: "id", Value: []string{"i001", "i002"}, C: database.In},
		{Key: "id", Value: []string{"i002", "i003"}, C: database.In}}, asc, 0), "i002")
	check("Eq and Eq", ids(database.C{{Key: "id", Value: "i001"}, {Key: "id", Value: "i002"}}, asc, 0))
	check("Contains and Contains", ids(database.C{{Key: "labels", Value: "all", C: database.Contains},
		{Key: "labels", Value: "mod2", C: database.Contains}}, asc, 0), "i002", "i005")

	// Both slice shapes are accepted by every backend.
	var values []Item
	if err := s.db.Find(ctx, Table, database.C{{Key: "owner", Value: "alice"}}, asc, 2, &values); err != nil || len(values) != 2 {
		t.Fatalf("Find into []T: %d rows, %v", len(values), err)
	}
	if n, err := s.db.Count(ctx, Table, database.C{{Key: "rank", Value: int64(2), C: database.Gt}}); err != nil || n != 4 {
		t.Fatalf("Count = %d, %v", n, err)
	}
	if ok, err := s.db.Exist(ctx, Table, database.C{{Key: "id", Value: "i004"}}); err != nil || !ok {
		t.Fatalf("Exist = %v, %v", ok, err)
	}
	if ok, err := s.db.Exist(ctx, Table, database.C{{Key: "id", Value: "nope"}}); err != nil || ok {
		t.Fatalf("Exist(nope) = %v, %v", ok, err)
	}
	var one Item
	wantCode(t, s.db.FindOne(ctx, Table, database.C{{Key: "id", Value: "nope"}}, &one), codes.NotFound, "FindOne missing")
}

// testAnyOf: at least one of the alternatives holds, beside what else is asked.
func (s *suite) testAnyOf(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	s.seed(t, "alice", 6)
	if err := s.items.Scope("bob").Create(ctx, s.item(9, "bob")); err != nil {
		t.Fatal(err)
	}
	rank := func(c database.Condition, n int64) database.CE { return database.CE{Key: "rank", Value: n, C: c} }
	first := database.C{rank(database.Lte, 1)}
	last := database.C{rank(database.Gte, 5), {Key: "labels", Value: "mod0", C: database.Contains}} // 6; 9 of bob
	for _, tc := range []struct {
		name string
		cond database.C
		want []string
	}{
		{"one or the other", database.C{database.AnyOf(first, last)}, []string{"i001", "i006", "i009"}},
		{"both at once", database.C{database.AnyOf(first, first)}, []string{"i001"}},
		{"one alternative", database.C{database.AnyOf(last)}, []string{"i006", "i009"}},
		{"beside a condition before and after it", database.C{{Key: "owner", Value: "alice"}, database.AnyOf(first, last), rank(database.Ne, 1)},
			[]string{"i006"}},
		{"beside one on the same field", database.C{rank(database.Lt, 9), database.AnyOf(first, last)}, []string{"i001", "i006"}},
		{"twice", database.C{database.AnyOf(first, last), database.AnyOf(last, database.C{{Key: "id", Value: "i002"}})}, []string{"i006", "i009"}},
		{"one in another", database.C{database.AnyOf(first, database.C{rank(database.Gt, 2),
			database.AnyOf(database.C{{Key: "id", Value: "i002"}}, database.C{{Key: "id", Value: "i003"}})})}, []string{"i001", "i003"}},
		// It never becomes "every record".
		{"no alternative", database.C{database.AnyOf()}, nil},
		{"alternatives without a condition", database.C{database.AnyOf(nil, database.C{})}, nil},
		{"one of them without a condition", database.C{database.AnyOf(first, nil)}, []string{"i001"}},
	} {
		var rows []*Item
		if err := s.db.Find(ctx, Table, tc.cond, []string{"id"}, 0, &rows); err != nil || !slices.Equal(itemIDs(rows), tc.want) {
			t.Errorf("%s: %v, %v; want %v", tc.name, itemIDs(rows), err, tc.want)
		}
		if n, err := s.db.Count(ctx, Table, tc.cond); err != nil || n != int64(len(tc.want)) {
			t.Errorf("%s: Count = %d, %v; want %d", tc.name, n, err, len(tc.want))
		}
	}

	// In a list the scope stays outside, the position too, and a field in an
	// alternative is checked like any other.
	req := database.ListRequest{Filter: database.C{database.AnyOf(first, last, database.C{{Key: "id", Value: "i003"}})},
		OrderBy: []string{"id"}, PageSize: 2}
	page, err := alice.List(ctx, req)
	if err != nil || !slices.Equal(itemIDs(page.Items), []string{"i001", "i003"}) || page.NextPageToken == "" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	req.PageToken = page.NextPageToken
	if page, err = alice.List(ctx, req); err != nil || !slices.Equal(itemIDs(page.Items), []string{"i006"}) || page.NextPageToken != "" {
		t.Fatalf("second page = %+v, %v", page, err)
	}
	for _, other := range []database.CE{
		database.AnyOf(first, last), database.AnyOf(first, last, database.C{{Key: "id", Value: "i004"}}),
		database.AnyOf(append(slices.Clone(first), last...), database.C{{Key: "id", Value: "i003"}}),
	} {
		req.Filter = database.C{other}
		if _, err := alice.List(ctx, req); !database.IsInvalidPageToken(err) {
			t.Errorf("the token with other alternatives: %v, want it refused", err)
		}
	}
	_, err = alice.Count(ctx, database.C{database.AnyOf(first, database.C{{Key: "$where", Value: "1"}})})
	wantCode(t, err, codes.InvalidArgument, "an alternative on an undeclared field")

	// Writes choose their records with it as well.
	if n, err := s.db.Update(ctx, Table, database.C{database.AnyOf(first, last)}, database.D{{Key: "title", Value: "chosen"}}); err != nil || n != 3 {
		t.Errorf("Update of the alternatives changed %d, %v; want 3", n, err)
	}
	if n, err := s.db.Delete(ctx, Table, database.C{{Key: "title", Value: "chosen"}, database.AnyOf(first, database.C{{Key: "owner", Value: "bob"}})}); err != nil || n != 2 {
		t.Errorf("Delete of the alternatives removed %d, %v; want 2", n, err)
	}
	if n, err := s.db.Delete(ctx, Table, database.C{database.AnyOf()}); err != nil || n != 0 {
		t.Errorf("Delete without an alternative removed %d, %v; want 0", n, err)
	}
	if n, err := s.items.Unscoped().Count(ctx, nil); err != nil || n != 5 {
		t.Errorf("records left = %d, %v; want 5", n, err)
	}
}

// testNoValue: a record without a value in a field is in no range of it, in
// whichever direction. "What is due" must not find what has no date. The field
// is a Timestamp, which is a time to the engine and compares with a time.Time.
func (s *suite) testNoValue(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	noon := s.base.Truncate(time.Second) // SQL stores a Timestamp to the second
	for i, due := range []*timestamppb.Timestamp{nil, timestamppb.New(noon), timestamppb.New(noon.Add(time.Hour))} {
		item := s.item(i, "alice")
		item.DueTime = due
		if err := alice.Create(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		c    database.Condition
		want []string
	}{
		{"Eq", database.Eq, []string{"i001"}},
		{"Lt", database.Lt, nil},
		{"Lte", database.Lte, []string{"i001"}},
		{"Gt", database.Gt, []string{"i002"}},
		{"Gte", database.Gte, []string{"i001", "i002"}},
	} {
		rows, err := alice.ListAfter(ctx, database.C{{Key: "due_time", Value: noon, C: tc.c}}, []string{"id"}, nil, 0)
		if err != nil || !slices.Equal(itemIDs(rows), tc.want) {
			t.Errorf("due_time %s noon = %v, %v; want %v", tc.name, itemIDs(rows), err, tc.want)
		}
	}
	if n, err := s.db.Delete(ctx, Table, database.C{{Key: "due_time", Value: noon, C: database.Lte}}); err != nil || n != 1 {
		t.Errorf("Delete of what was due at noon removed %d, %v; want 1", n, err)
	}
}

// testUpdates: an update sets the fields it is given, in whatever form, and
// leaves the others. A value that a unique index refuses is not written.
func (s *suite) testUpdates(t *testing.T) {
	ctx := t.Context()
	first := database.C{{Key: "id", Value: "i001"}}
	type some struct {
		Title  string   `json:"title,omitempty"`
		Body   string   `json:"body,omitempty"`
		Labels []string `json:"labels,omitempty"`
		Rank   int64    `json:"rank,omitempty"`
	}
	for name, titled := range map[string]func(string) any{
		"fields":        func(title string) any { return database.D{{Key: "title", Value: title}} },
		"map":           func(title string) any { return map[string]any{"title": title} },
		"struct":        func(title string) any { return &some{Title: title} }, // an empty field with omitempty is not given
		"struct, whole": func(title string) any { i := s.item(1, "alice"); i.Title = title; return i },
	} {
		t.Run(name, func(t *testing.T) {
			s.reset(t)
			s.seed(t, "alice", 3)
			want := map[string]string{"i001": "one", "i002": "title 2", "i003": "title 3"}
			if n, err := s.db.UpdateOne(ctx, Table, first, titled("one")); err != nil || n != 1 {
				t.Fatalf("UpdateOne = %d, %v", n, err)
			}
			s.titled(t, want)
			if name == "struct, whole" {
				return // it names the id
			}
			many := database.C{{Key: "rank", Value: 2, C: database.Gte}}
			if n, err := s.db.Update(ctx, Table, many, titled("many")); err != nil || n != 2 {
				t.Fatalf("Update = %d, %v", n, err)
			}
			want["i002"], want["i003"] = "many", "many"
			s.titled(t, want)
		})
	}

	s.reset(t)
	s.seed(t, "alice", 3)
	taken := database.D{{Key: "id", Value: "i002"}, {Key: "title", Value: "taken"}}
	_, err := s.db.UpdateOne(ctx, Table, first, taken)
	wantCode(t, err, codes.AlreadyExists, "UpdateOne to an id that is taken")
	_, err = s.db.Update(ctx, Table, first, taken)
	wantCode(t, err, codes.AlreadyExists, "Update to an id that is taken")
	other := s.item(2, "alice")
	other.Title = "taken"
	_, err = s.db.ReplaceOne(ctx, Table, first, other)
	wantCode(t, err, codes.AlreadyExists, "ReplaceOne with an id that is taken")
	s.titled(t, map[string]string{"i001": "title 1", "i002": "title 2", "i003": "title 3"})
}

// testChanges: a value that the server works out from the one it has. What the
// update does not name stays as it is.
func (s *suite) testChanges(t *testing.T) {
	ctx := t.Context()
	s.seed(t, "alice", 3)
	type (
		role  string
		count int32
	)
	first := s.item(1, "alice")
	for _, step := range []struct {
		name string
		doc  any
		then func()
	}{
		{"a new member", database.D{{Key: "labels", Value: database.AddToSet("new")}},
			func() { first.Labels = []string{"all", "mod1", "new"} }},
		{"a member that is there", database.D{{Key: "labels", Value: database.AddToSet("all")}}, func() {}},
		{"one in capitals", database.D{{Key: "labels", Value: database.AddToSet("ALL")}},
			func() { first.Labels = []string{"all", "mod1", "new", "ALL"} }},
		{"a member less", database.D{{Key: "labels", Value: database.Pull("all")}},
			func() { first.Labels = []string{"mod1", "new", "ALL"} }},
		{"one that is not there", database.D{{Key: "labels", Value: database.Pull("al")}}, func() {}},
		{"the whole list", database.D{{Key: "labels", Value: []string{"a", "b", "a", "c"}}},
			func() { first.Labels = []string{"a", "b", "a", "c"} }},
		{"each time it is there", database.D{{Key: "labels", Value: database.Pull("a")}},
			func() { first.Labels = []string{"b", "c"} }},
		{"a type of its own", database.D{{Key: "labels", Value: database.AddToSet(role("d"))}, {Key: "rank", Value: database.Inc(count(1))}},
			func() { first.Labels, first.Rank = []string{"b", "c", "d"}, 2 }},
		{"more", database.D{{Key: "rank", Value: database.Inc(5)}}, func() { first.Rank = 7 }},
		{"less", database.D{{Key: "rank", Value: database.Inc(-10)}}, func() { first.Rank = -3 }},
		{"nothing more", database.D{{Key: "rank", Value: database.Inc(0)}}, func() {}},
		{"numbers", database.D{{Key: "numbers", Value: []int64{1, 2}}, {Key: "score", Value: 0.5}},
			func() { first.Numbers, first.Score = []int64{1, 2}, new(0.5) }},
		{"a number that is there", database.D{{Key: "numbers", Value: database.AddToSet(2)}}, func() {}},
		{"a new number", database.D{{Key: "numbers", Value: database.AddToSet(int64(3))}, {Key: "score", Value: database.Inc(0.25)}},
			func() { first.Numbers, first.Score = []int64{1, 2, 3}, new(0.75) }},
		{"a number less", database.D{{Key: "numbers", Value: database.Pull(1)}, {Key: "score", Value: database.Inc(-1)}},
			func() { first.Numbers, first.Score = []int64{2, 3}, new(-0.25) }},
		{"beside values", database.D{{Key: "title", Value: "t"}, {Key: "labels", Value: database.Pull("b")}, {Key: "body", Value: "b"},
			{Key: "rank", Value: database.Inc(1)}, {Key: "etag", Value: "v2"}},
			func() {
				first.Title, first.Labels, first.Body, first.Rank, first.Etag = "t", []string{"c", "d"}, "b", -2, "v2"
			}},
		{"in a map", map[string]any{"title": "map", "labels": database.AddToSet("e"), "rank": database.Inc(2)},
			func() { first.Title, first.Labels, first.Rank = "map", []string{"c", "d", "e"}, 0 }},
		{"the last ones", database.D{{Key: "labels", Value: []string{"last"}}}, func() { first.Labels = []string{"last"} }},
		{"no member left", database.D{{Key: "labels", Value: database.Pull("last")}}, func() { first.Labels = nil }},
		{"and one again", database.D{{Key: "labels", Value: database.AddToSet("again")}}, func() { first.Labels = []string{"again"} }},
	} {
		s.change(t, s.db, "i001", step.doc)
		step.then()
		s.holds(t, step.name, first)
	}

	// Of many records each has a value of its own to begin with.
	n, err := s.db.Update(ctx, Table, database.C{{Key: "id", Value: "i001", C: database.Ne}},
		database.D{{Key: "labels", Value: database.AddToSet("mod2")}, {Key: "rank", Value: database.Inc(10)}})
	if err != nil || n != 2 {
		t.Errorf("Update = %d, %v; want 2", n, err)
	}
	second, third := s.item(2, "alice"), s.item(3, "alice")
	second.Rank, third.Rank, third.Labels = 12, 13, []string{"all", "mod0", "mod2"}
	s.holds(t, "many", first, second, third)

	// The condition is about the value before: what is left never falls below 0.
	for range 4 {
		_, err := s.db.UpdateOne(ctx, Table, database.C{{Key: "id", Value: "i003"}, {Key: "rank", Value: 5, C: database.Gte}},
			database.D{{Key: "rank", Value: database.Inc(-5)}})
		if err != nil && !database.IsNotFound(err) {
			t.Fatal(err)
		}
	}
	third.Rank = 3
	s.holds(t, "while there is enough", third)

	// One value for one field, in a D or a map.
	for name, doc := range map[string]any{
		"two changes":          database.D{{Key: "labels", Value: database.AddToSet("a")}, {Key: "labels", Value: database.Pull("mod2")}},
		"a change and a value": database.D{{Key: "rank", Value: int64(1)}, {Key: "title", Value: "x"}, {Key: "rank", Value: database.Inc(1)}},
		"in a struct": &struct {
			Title string `json:"title"`
			Rank  any    `json:"rank"`
		}{"x", database.Inc(1)},
		"none": database.D{{Key: "title", Value: "x"}, {Key: "rank", Value: database.Change{}}},
	} {
		_, err := s.db.UpdateOne(ctx, Table, database.C{{Key: "id", Value: "i002"}}, doc)
		wantCode(t, err, codes.InvalidArgument, "UpdateOne, "+name)
		_, err = s.db.Update(ctx, Table, database.C{{Key: "id", Value: "i002"}}, doc)
		wantCode(t, err, codes.InvalidArgument, "Update, "+name)
	}
	s.holds(t, "what was refused", second)
}

// change updates a record of alice, which must be there.
func (s *suite) change(t *testing.T, db database.Database, id string, doc any) {
	t.Helper()
	cond := database.C{{Key: "owner", Value: "alice"}, {Key: "id", Value: id}}
	if _, err := db.UpdateOne(t.Context(), Table, cond, doc); err != nil {
		t.Fatalf("UpdateOne of %s with %v: %v", id, doc, err)
	}
}

// holds: these records of alice are stored like this, in every field.
func (s *suite) holds(t *testing.T, what string, want ...*Item) {
	t.Helper()
	score := func(i *Item) string {
		if i.Score == nil {
			return "none"
		}
		return fmt.Sprint(*i.Score)
	}
	for _, w := range want {
		got, err := s.items.Scope("alice").Get(t.Context(), w.ID)
		if err != nil {
			t.Fatalf("%s: %s: %v", what, w.ID, err)
		}
		if got.Title != w.Title || got.Body != w.Body || got.Rank != w.Rank || got.Etag != w.Etag || score(got) != score(w) ||
			!slices.Equal(got.Labels, w.Labels) || !slices.Equal(got.Numbers, w.Numbers) || !got.CreateTime.Equal(w.CreateTime) {
			t.Errorf("%s:\n got %+v, score %s\nwant %+v, score %s", what, got, score(got), w, score(w))
		}
	}
}

// testChangesOfNoValue: a field without a value counts as an empty list, or as 0,
// in whichever way the record came to have none.
func (s *suite) testChangesOfNoValue(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	bare := func(id string) *Item { return &Item{ID: id, Owner: "alice", CreateTime: s.base} }
	full := func(id string) *Item {
		i := bare(id)
		i.Labels, i.Numbers, i.Score = []string{"old"}, []int64{9}, new(9.0)
		return i
	}
	ways := map[string]func(id string) error{
		"created": func(id string) error { return alice.Create(ctx, bare(id)) },
		"replaced": func(id string) error {
			return errors.Join(alice.Create(ctx, full(id)), alice.Replace(ctx, bare(id), nil))
		},
		"replaced as a whole": func(id string) error {
			if err := alice.Create(ctx, full(id)); err != nil {
				return err
			}
			_, err := s.db.ReplaceOne(ctx, Table, database.C{{Key: "id", Value: id}}, bare(id))
			return err
		},
		"cleared": func(id string) error {
			if err := alice.Create(ctx, full(id)); err != nil {
				return err
			}
			_, err := s.db.UpdateOne(ctx, Table, database.C{{Key: "id", Value: id}},
				database.D{{Key: "labels"}, {Key: "numbers"}, {Key: "score"}})
			return err
		},
		"not in the record": func(id string) error {
			return s.db.InsertOne(ctx, Table, &struct {
				ID         string    `json:"id"`
				Owner      string    `json:"owner"`
				CreateTime time.Time `json:"create_time"`
			}{id, "alice", s.base})
		},
	}
	more := database.D{{Key: "labels", Value: database.AddToSet("b")}, {Key: "numbers", Value: database.AddToSet(1)},
		{Key: "score", Value: database.Inc(1.5)}, {Key: "title", Value: "more"}}
	many := []*Item{full("full")}
	if err := alice.Create(ctx, full("full")); err != nil {
		t.Fatal(err)
	}
	for name, make := range ways {
		for _, use := range []string{"one", "less", "tx", "many"} {
			if err := make(name + ", " + use); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		one := bare(name + ", one")
		s.holds(t, "before", one)
		s.change(t, s.db, one.ID, database.D{{Key: "labels", Value: database.AddToSet("a")}})
		one.Labels = []string{"a"}
		s.holds(t, "the first member", one)
		// One of the fields has a value now, the others have none.
		s.change(t, s.db, one.ID, more)
		one.Labels, one.Numbers, one.Score, one.Title = []string{"a", "b"}, []int64{1}, new(1.5), "more"
		s.holds(t, "the first number", one)

		less := bare(name + ", less")
		s.change(t, s.db, less.ID, database.D{{Key: "labels", Value: database.Pull("a")}, {Key: "numbers", Value: database.Pull(1)}})
		s.holds(t, "a member less than none", less)

		if !s.opts.NoTransactions {
			tx := bare(name + ", tx")
			undone := errors.New("undone")
			for _, end := range []error{undone, nil} {
				err := database.Transact(ctx, s.db, func(_ context.Context, db database.Database) error {
					s.change(t, db, tx.ID, more)
					return end
				})
				if !errors.Is(err, end) {
					t.Fatalf("Transact: %v, want %v", err, end)
				}
				if end != nil {
					s.holds(t, "undone", tx)
				}
			}
			tx.Labels, tx.Numbers, tx.Score, tx.Title = []string{"b"}, []int64{1}, new(1.5), "more"
			s.holds(t, "in a transaction", tx)
		}
		many = append(many, bare(name+", many"))
	}

	// Among many records, some with a value and some without.
	ids := itemIDs(many)
	if n, err := s.db.Update(ctx, Table, database.C{{Key: "id", Value: ids, C: database.In}}, more); err != nil || n != len(many) {
		t.Errorf("Update = %d, %v; want %d", n, err, len(many))
	}
	for _, i := range many {
		i.Labels, i.Numbers, i.Title = append(i.Labels, "b"), append(i.Numbers, 1), "more"
		if i.Score == nil {
			i.Score = new(0.0)
		}
		i.Score = new(*i.Score + 1.5)
	}
	s.holds(t, "many", many...)
}

// testChangesOfMembers: a member is a text like any other, and the same one
// whether it was written alone or with the list.
func (s *suite) testChangesOfMembers(t *testing.T) {
	ctx := t.Context()
	members := []string{"R&D", "<b>", "50%", "a_b", "a_", "it's", `say "hi"`, `back\slash`, "two\nlines", "tab\t", "caf\u00e9",
		"$set", "{a,b}", "[1]", "null", "NULL", "true", "1", "?", "`", " ", ""}
	whole := s.item(1, "alice")
	whole.Labels = slices.Clone(members)
	single := s.item(2, "alice")
	single.Labels = nil
	for _, i := range []*Item{whole, single} {
		if err := s.items.Scope("alice").Create(ctx, i); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range members {
		for range 2 {
			s.change(t, s.db, single.ID, database.D{{Key: "labels", Value: database.AddToSet(m)}})
		}
		s.change(t, s.db, whole.ID, database.D{{Key: "labels", Value: database.AddToSet(m)}})
		single.Labels = append(single.Labels, m)
	}
	s.holds(t, "every member once", whole, single)
	for _, m := range members {
		n, err := s.db.Count(ctx, Table, database.C{{Key: "labels", Value: m, C: database.Contains}})
		if err != nil || n != 2 {
			t.Errorf("%q is in %d lists, %v; want 2", m, n, err)
		}
		for _, i := range []*Item{whole, single} {
			s.change(t, s.db, i.ID, database.D{{Key: "labels", Value: database.Pull(m)}})
			i.Labels = i.Labels[1:]
		}
		s.holds(t, fmt.Sprintf("without %q", m), whole, single)
	}
}

// testConcurrentChanges: of changes at the same time every one is kept, also
// where the field has no value at the beginning.
func (s *suite) testConcurrentChanges(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	want := s.item(1, "alice")
	want.Labels, want.Rank = nil, 0
	// The replacement writes that there is no list; Create leaves the field out.
	if err := errors.Join(alice.Create(ctx, want), alice.Replace(ctx, want, nil)); err != nil {
		t.Fatal(err)
	}
	const writers = 16
	var (
		wg     sync.WaitGroup
		failed atomic.Value
	)
	for i := range writers {
		wg.Go(func() {
			own := fmt.Sprintf("w%02d", i)
			for _, doc := range []database.D{
				{{Key: "labels", Value: database.AddToSet(own)}, {Key: "numbers", Value: database.AddToSet(7)}, {Key: "score", Value: database.Inc(0.5)}},
				{{Key: "labels", Value: database.AddToSet(own + "+")}, {Key: "rank", Value: database.Inc(i)}},
				{{Key: "labels", Value: database.Pull(own)}, {Key: "rank", Value: database.Inc(1)}},
			} {
				if _, err := s.db.UpdateOne(ctx, Table, database.C{{Key: "id", Value: want.ID}}, doc); err != nil {
					failed.Store(err)
					return
				}
			}
		})
		want.Labels = append(want.Labels, fmt.Sprintf("w%02d+", i))
		want.Rank += int64(i) + 1
	}
	wg.Wait()
	if err, _ := failed.Load().(error); err != nil {
		t.Fatalf("a writer failed: %v", err)
	}
	got, err := alice.Get(ctx, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Sort(got.Labels); !slices.Equal(got.Labels, want.Labels) || got.Rank != want.Rank || !slices.Equal(got.Numbers, []int64{7}) ||
		got.Score == nil || *got.Score != writers*0.5 {
		t.Errorf("after %d writers: %+v, want the labels %v, the number 7 once, rank %d and score %v",
			writers, got, want.Labels, want.Rank, writers*0.5)
	}

	// A limit in the condition holds: there are five places for all of them.
	s.change(t, s.db, want.ID, database.D{{Key: "rank", Value: 5}})
	var taken atomic.Int64
	for range writers {
		wg.Go(func() {
			left := database.C{{Key: "id", Value: want.ID}, {Key: "rank", Value: 0, C: database.Gt}}
			n, err := s.db.UpdateOne(ctx, Table, left, database.D{{Key: "rank", Value: database.Inc(-1)}})
			if err != nil && !database.IsNotFound(err) {
				failed.Store(err)
			}
			taken.Add(int64(n))
		})
	}
	wg.Wait()
	if err, _ := failed.Load().(error); err != nil {
		t.Fatalf("a writer failed: %v", err)
	}
	if got, err = alice.Get(ctx, want.ID); err != nil || got.Rank != 0 || taken.Load() != 5 {
		t.Errorf("%d writers took one of 5 places, %+v, %v", taken.Load(), got, err)
	}
}

// testPatchChanges: a repository takes a change where the field of the entity
// can: engines differ in what they make of a number that is added to a text.
func (s *suite) testPatchChanges(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	s.seed(t, "alice", 1)
	want := s.item(1, "alice")
	share := database.D{{Key: "labels", Value: database.AddToSet("shared")}}
	for range 2 {
		if err := alice.Patch(ctx, "i001", nil, share); err != nil {
			t.Fatalf("Patch: %v", err)
		}
	}
	if err := alice.Patch(ctx, "i001", nil, append(share, database.E{Key: "score", Value: database.Inc(1)})); err != nil {
		t.Fatalf("Patch: %v", err)
	}
	want.Labels, want.Score = append(want.Labels, "shared"), new(1.0)
	s.holds(t, "Patch", want)
	wantCode(t, alice.Patch(ctx, "i002", nil, share), codes.NotFound, "Patch of a record that is not there")
	wantCode(t, s.items.Scope("bob").Patch(ctx, "i001", nil, share), codes.NotFound, "Patch of a record of somebody else")

	for _, e := range []database.E{
		{Key: "title", Value: database.Inc(1)}, {Key: "title", Value: database.AddToSet("a")}, {Key: "labels", Value: database.Inc(1)},
		{Key: "labels", Value: database.AddToSet(1)}, {Key: "numbers", Value: database.Pull("1")}, {Key: "rank", Value: database.Pull(1)},
		{Key: "create_time", Value: database.Inc(1)}, {Key: "owner", Value: database.AddToSet("bob")}, {Key: "nothing", Value: database.Inc(1)},
	} {
		wantCode(t, alice.Patch(ctx, "i001", nil, database.D{e}), codes.InvalidArgument, fmt.Sprintf("Patch %s with %v", e.Key, e.Value))
	}

	// A number as the version of a record is one more with each write.
	numbered := database.MustCollection[Item](s.db, database.Schema{Table: Table, Scope: "owner", Version: "rank"}).Scope("alice")
	next := func(by int) database.D {
		return database.D{{Key: "body", Value: "next"}, {Key: "rank", Value: database.Inc(by)}}
	}
	if err := numbered.Patch(ctx, "i001", int64(1), next(1)); err != nil {
		t.Fatalf("Patch of the first version: %v", err)
	}
	wantCode(t, numbered.Patch(ctx, "i001", int64(1), next(1)), codes.Aborted, "Patch of a version that is over")
	wantCode(t, numbered.Patch(ctx, "i001", int64(2), next(0)), codes.InvalidArgument, "Patch that keeps the version")
	want.Body, want.Rank = "next", 2
	s.holds(t, "the second version", want)
}

// testReplace: a replacement writes the whole record, its empty fields too. In
// bulk the index keys say which, and a record that is not there is not inserted.
func (s *suite) testReplace(t *testing.T) {
	ctx := t.Context()
	s.seed(t, "alice", 4)
	byID := []string{"id"}
	bare := func(id, title string) *Item { return &Item{ID: id, Owner: "alice", Title: title, CreateTime: s.base} }
	if n, err := s.db.Replace(ctx, Table, byID, bare("i001", "one")); err != nil || n != 1 {
		t.Errorf("Replace one = %d, %v", n, err)
	}
	if n, err := s.db.Replace(ctx, Table, byID, []*Item{bare("i002", "two"), bare("i003", "three")}); err != nil || n != 2 {
		t.Errorf("Replace two = %d, %v", n, err)
	}
	if n, err := s.db.Replace(ctx, Table, byID, bare("i001", "one")); err != nil || n != 1 {
		t.Errorf("Replace one by the same = %d, %v; want 1, it is there", n, err)
	}
	if n, err := s.db.Replace(ctx, Table, byID, []*Item{bare("i002", "two"), bare("i009", "nine"), bare("i003", "3")}); err != nil || n != 2 {
		t.Errorf("Replace three: the same, one that is not there, another = %d, %v; want 2", n, err)
	}
	if n, err := s.db.Replace(ctx, Table, byID, bare("i009", "nine")); err != nil || n != 0 {
		t.Errorf("Replace one that is not there = %d, %v; want 0", n, err)
	}
	if n, err := s.db.Replace(ctx, Table, byID, []*Item{bare("i009", "nine"), bare("i003", "3")}); err != nil || n != 1 {
		t.Errorf("Replace two of which one is there = %d, %v; want 1", n, err)
	}
	if _, err := s.db.Replace(ctx, Table, []string{"nothing"}, bare("i001", "none")); err == nil {
		t.Error("Replace by a field the record does not have: no error")
	}
	third := bare("i003", "3")
	third.Rank = 3
	n, err := s.db.Replace(ctx, Table, []string{"title"}, []*Item{bare("i002", "one"), third})
	if failed, ok := errors.AsType[*database.BulkError](err); !ok || n != 1 || len(failed.Elements) != 1 ||
		failed.Elements[0].Index != 0 || failed.Error() == "" {
		t.Errorf("Replace, the first with an id that is taken = %d, %v; want 1, and the error of the first", n, err)
	}
	if err := s.items.Scope("alice").Replace(ctx, bare("i004", "four"), nil); err != nil {
		t.Errorf("Replace of the repository: %v", err)
	}

	var rows []*Item
	if err := s.db.Find(ctx, Table, database.C{{Key: "owner", Value: "alice"}}, []string{"id"}, 0, &rows); err != nil {
		t.Fatal(err)
	}
	want := []*Item{bare("i001", "one"), bare("i002", "two"), third, bare("i004", "four")}
	if len(rows) != len(want) {
		t.Fatalf("records = %v", itemIDs(rows))
	}
	for i, r := range rows {
		if r.ID != want[i].ID || r.Title != want[i].Title || r.Body != "" || len(r.Labels) != 0 || r.Rank != want[i].Rank || r.Etag != "" ||
			!r.CreateTime.Equal(s.base) || r.DueTime != nil {
			t.Errorf("record = %+v, want %+v", r, want[i])
		}
	}
}

// titled: these are the records, everything but the title as [suite.item] made it.
func (s *suite) titled(t *testing.T, want map[string]string) {
	t.Helper()
	var rows []*Item
	if err := s.db.Find(t.Context(), Table, database.C{{Key: "owner", Value: "alice"}}, []string{"id"}, 0, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(want) {
		t.Errorf("records = %v, want %v", itemIDs(rows), want)
	}
	for _, r := range rows {
		is := s.item(int(r.Rank), "alice")
		if r.Title != want[r.ID] || r.ID != is.ID || r.Body != is.Body || !slices.Equal(r.Labels, is.Labels) || r.Etag != is.Etag ||
			!r.CreateTime.Equal(is.CreateTime) {
			t.Errorf("record = %+v, want it with the title %q and otherwise as it was: %+v", r, want[r.ID], is)
		}
	}
}

func (s *suite) testScope(t *testing.T) {
	ctx := t.Context()
	alice, bob := s.items.Scope("alice"), s.items.Scope("bob")
	s.seed(t, "alice", 2)
	if err := bob.Create(ctx, s.item(9, "bob")); err != nil {
		t.Fatal(err)
	}
	// Another owner's record does not exist, for reads and for writes.
	_, err := bob.Get(ctx, "i001")
	wantCode(t, err, codes.NotFound, "Get foreign")
	stolen := s.item(1, "bob")
	stolen.Etag = "v2"
	wantCode(t, bob.Replace(ctx, stolen, "v1"), codes.NotFound, "Replace foreign")
	wantCode(t, bob.Replace(ctx, stolen, nil), codes.NotFound, "unconditional Replace foreign")
	wantCode(t, bob.Patch(ctx, "i001", nil, database.D{{Key: "title", Value: "x"}}), codes.NotFound, "Patch foreign")
	wantCode(t, bob.Delete(ctx, "i001", nil), codes.NotFound, "Delete foreign")
	wantCode(t, bob.Delete(ctx, "i001", "v1"), codes.NotFound, "conditional Delete foreign")
	if got, err := alice.Get(ctx, "i001"); err != nil || got.Title != "title 1" || got.Owner != "alice" {
		t.Fatalf("alice's record was touched: %+v, %v", got, err)
	}
	// A record cannot be created or moved into another scope.
	wantCode(t, bob.Create(ctx, s.item(7, "alice")), codes.InvalidArgument, "Create with a foreign owner")
	wantCode(t, alice.Patch(ctx, "i001", nil, database.D{{Key: "owner", Value: "bob"}}), codes.InvalidArgument, "Patch owner")
	// Lists and counts are per owner.
	page, err := bob.List(ctx, database.ListRequest{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "i009" {
		t.Fatalf("bob's list = %+v, %v", page, err)
	}
	if n, err := alice.Count(ctx, nil); err != nil || n != 2 {
		t.Fatalf("alice's count = %d, %v", n, err)
	}
	// Keys, owners and versions are case-sensitive on every engine (MySQL
	// needs a binary collation on those columns for it).
	_, err = alice.Get(ctx, "I001")
	wantCode(t, err, codes.NotFound, "Get with another case of the id")
	if n, err := s.items.Scope("Alice").Count(ctx, nil); err != nil || n != 0 {
		t.Fatalf("owner \"Alice\" sees %d of alice's records, %v", n, err)
	}
	wantCode(t, alice.Delete(ctx, "i001", "V1"), codes.Aborted, "Delete with another case of the version")
	// Only declared fields are accepted, compared exactly: a field name that
	// differs in case, or that carries statement text, is refused by the
	// repository before it reaches the engine.
	for _, key := range []string{"Owner", "OWNER", "Title", "title` = 'x', `owner", "$set", "title; DROP TABLE dbtest_items"} {
		wantCode(t, alice.Patch(ctx, "i001", nil, database.D{{Key: key, Value: "bob"}}), codes.InvalidArgument, "Patch "+key)
		_, err = alice.List(ctx, database.ListRequest{Filter: database.C{{Key: key, Value: "bob"}}})
		wantCode(t, err, codes.InvalidArgument, "List filter "+key)
	}
	if got, err := alice.Get(ctx, "i001"); err != nil || got.Owner != "alice" || got.Title != "title 1" {
		t.Fatalf("after rejected patches: %+v, %v", got, err)
	}
	// The condition of a failed repository matches nothing when it is handed
	// to the raw interface.
	for _, repo := range []*database.Repo[Item]{s.items.Scope(""), s.items.Scope(nil)} {
		if n, err := s.db.Count(ctx, Table, repo.Cond(nil)); err != nil || n != 0 {
			t.Fatalf("Count with the condition of an empty scope = %d, %v", n, err)
		}
		if n, err := s.db.Delete(ctx, Table, repo.Cond(nil)); err != nil || n != 0 {
			t.Fatalf("Delete with the condition of an empty scope removed %d, %v", n, err)
		}
	}
	if n, err := s.items.Unscoped().Count(ctx, nil); err != nil || n != 3 {
		t.Fatalf("records left = %d, %v (want 3)", n, err)
	}
	// An empty scope never widens to everything.
	_, err = s.items.Scope("").List(ctx, database.ListRequest{})
	wantCode(t, err, codes.InvalidArgument, "List with an empty scope")
	_, err = s.items.Scope("").Get(ctx, "i001")
	wantCode(t, err, codes.InvalidArgument, "Get with an empty scope")
	// Unscoped is the explicit way to see all owners.
	if n, err := s.items.Unscoped().Count(ctx, nil); err != nil || n != 3 {
		t.Fatalf("unscoped count = %d, %v", n, err)
	}
}

func (s *suite) testCompareAndSwap(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	s.seed(t, "alice", 2)

	next := s.item(1, "alice")
	next.Title, next.Body, next.Labels, next.Etag = "second", "", nil, "v2"
	if err := alice.Replace(ctx, next, "v1"); err != nil {
		t.Fatalf("Replace with the current version: %v", err)
	}
	got, err := alice.Get(ctx, "i001")
	if err != nil || got.Title != "second" || got.Etag != "v2" {
		t.Fatalf("after Replace: %+v, %v", got, err)
	}
	// Replace writes every field: empty values overwrite stored ones.
	if got.Body != "" || len(got.Labels) != 0 {
		t.Fatalf("Replace did not clear body/labels: %+v", got)
	}
	// The same expected version again is stale now.
	stale := s.item(1, "alice")
	stale.Title, stale.Etag = "lost update", "v3"
	err = alice.Replace(ctx, stale, "v1")
	wantCode(t, err, codes.Aborted, "Replace with a stale version")
	if !database.IsConflict(err) {
		t.Fatal("IsConflict is false for a stale version")
	}
	if got, _ := alice.Get(ctx, "i001"); got == nil || got.Title != "second" {
		t.Fatalf("a rejected Replace changed the record: %+v", got)
	}
	// A conditional write must change the version.
	same := s.item(1, "alice")
	same.Etag = "v2"
	wantCode(t, alice.Replace(ctx, same, "v2"), codes.InvalidArgument, "Replace keeping the version")
	// Missing record.
	ghost := s.item(77, "alice")
	ghost.Etag = "v2"
	wantCode(t, alice.Replace(ctx, ghost, "v1"), codes.NotFound, "Replace missing")
	wantCode(t, alice.Replace(ctx, ghost, nil), codes.NotFound, "unconditional Replace missing")
	// Unconditional replace, twice with the same content: both succeed.
	free := s.item(2, "alice")
	free.Title = "unconditional"
	for range 2 {
		if err := alice.Replace(ctx, free, nil); err != nil {
			t.Fatalf("unconditional Replace: %v", err)
		}
	}
	// Patch: only the named fields change.
	err = alice.Patch(ctx, "i002", "v1", database.D{{Key: "rank", Value: int64(42)}, {Key: "etag", Value: "v2"}})
	if err != nil {
		t.Fatalf("Patch: %v", err)
	}
	got, err = alice.Get(ctx, "i002")
	if err != nil || got.Rank != 42 || got.Title != "unconditional" || got.Etag != "v2" {
		t.Fatalf("after Patch: %+v, %v", got, err)
	}
	wantCode(t, alice.Patch(ctx, "i002", "v1", database.D{{Key: "rank", Value: int64(1)}, {Key: "etag", Value: "v3"}}),
		codes.Aborted, "Patch with a stale version")
	// Delete compares too.
	wantCode(t, alice.Delete(ctx, "i002", "v1"), codes.Aborted, "Delete with a stale version")
	if err := alice.Delete(ctx, "i002", "v2"); err != nil {
		t.Fatalf("Delete with the current version: %v", err)
	}
	wantCode(t, alice.Delete(ctx, "i002", "v2"), codes.NotFound, "Delete again")
	if err := alice.Delete(ctx, "i001", nil); err != nil {
		t.Fatalf("unconditional Delete: %v", err)
	}
	wantCode(t, alice.Delete(ctx, "i001", nil), codes.NotFound, "unconditional Delete missing")
}

// testConcurrentWriters proves that the comparison and the write are atomic:
// writers that read-modify-write the same record with retries must not lose
// an update.
func (s *suite) testConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	start := s.item(1, "alice")
	start.Rank = 0
	if err := alice.Create(ctx, start); err != nil {
		t.Fatal(err)
	}
	const writers, each = 8, 5
	var (
		wg        sync.WaitGroup
		conflicts atomic.Int64
		failed    atomic.Value
	)
	for range writers {
		wg.Go(func() {
			for range each {
				for {
					cur, err := alice.Get(ctx, "i001")
					if err != nil {
						failed.Store(err)
						return
					}
					err = alice.Patch(ctx, "i001", cur.Etag, database.D{
						{Key: "rank", Value: cur.Rank + 1}, {Key: "etag", Value: database.NewVersion()},
					})
					if database.IsConflict(err) {
						conflicts.Add(1)
						continue
					}
					if err != nil {
						failed.Store(err)
						return
					}
					break
				}
			}
		})
	}
	wg.Wait()
	if err, _ := failed.Load().(error); err != nil {
		t.Fatalf("writer failed: %v", err)
	}
	got, err := alice.Get(ctx, "i001")
	if err != nil || got.Rank != writers*each {
		t.Fatalf("rank = %d after %d increments (%d conflicts retried), %v", got.Rank, writers*each, conflicts.Load(), err)
	}
	t.Logf("%d increments, %d conflicts retried", writers*each, conflicts.Load())
}

func (s *suite) testList(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	s.seed(t, "alice", 25)
	for i := 31; i <= 33; i++ { // another owner's records never show up
		if err := s.items.Scope("bob").Create(ctx, s.item(i, "bob")); err != nil {
			t.Fatal(err)
		}
	}
	want := make([]string, 0, 25)
	for i := 25; i >= 1; i-- {
		want = append(want, fmt.Sprintf("i%03d", i))
	}
	var (
		got   []string
		token string
		sizes []int
	)
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging does not terminate")
		}
		page, err := alice.List(ctx, database.ListRequest{PageSize: 10, PageToken: token})
		if err != nil {
			t.Fatalf("List page %d: %v", pages, err)
		}
		sizes = append(sizes, len(page.Items))
		for _, it := range page.Items {
			got = append(got, it.ID)
		}
		if pages == 0 {
			// A record created while the client pages is newer than every
			// position: it must not shift or repeat the later pages.
			newer := s.item(60, "alice")
			newer.ID = "i900"
			if err := alice.Create(ctx, newer); err != nil {
				t.Fatal(err)
			}
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("list order:\n got %v\nwant %v", got, want)
	}
	if !slices.Equal(sizes, []int{10, 10, 5}) {
		t.Fatalf("page sizes = %v, want [10 10 5]", sizes)
	}
	// Filter and another order.
	page, err := alice.List(ctx, database.ListRequest{
		Filter:  database.C{{Key: "labels", Value: "mod0", C: database.Contains}, {Key: "rank", Value: int64(10), C: database.Lt}},
		OrderBy: []string{"rank"},
	})
	if err != nil {
		t.Fatalf("List filtered: %v", err)
	}
	if ids := itemIDs(page.Items); !slices.Equal(ids, []string{"i003", "i006", "i009"}) || page.NextPageToken != "" {
		t.Fatalf("filtered list = %v, token %q", ids, page.NextPageToken)
	}
	// Page size rules (AIP-158): 0 is the default, too large is lowered,
	// negative is an error; an exact fit has no next page.
	page, err = alice.List(ctx, database.ListRequest{})
	if err != nil || len(page.Items) != database.DefaultPageSize || page.NextPageToken == "" {
		t.Fatalf("default page: %d items, token %q, %v", len(page.Items), page.NextPageToken, err)
	}
	page, err = alice.List(ctx, database.ListRequest{PageSize: 100000})
	if err != nil || len(page.Items) != 26 || page.NextPageToken != "" {
		t.Fatalf("oversized page: %d items, token %q, %v", len(page.Items), page.NextPageToken, err)
	}
	page, err = alice.List(ctx, database.ListRequest{PageSize: 26})
	if err != nil || len(page.Items) != 26 || page.NextPageToken != "" {
		t.Fatalf("exact page: %d items, token %q, %v", len(page.Items), page.NextPageToken, err)
	}
	_, err = alice.List(ctx, database.ListRequest{PageSize: -1})
	wantCode(t, err, codes.InvalidArgument, "negative page size")
	// The raw keyset query, for services that own their token format.
	rows, err := alice.ListAfter(ctx, nil, nil, []any{s.base.Add(2 * time.Second), "i005"}, 3)
	if err != nil || !slices.Equal(itemIDs(rows), []string{"i004", "i003", "i002"}) {
		t.Fatalf("ListAfter = %v, %v", itemIDs(rows), err)
	}
}

func itemIDs(items []*Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func (s *suite) testPageTokens(t *testing.T) {
	ctx := t.Context()
	alice, bob := s.items.Scope("alice"), s.items.Scope("bob")
	s.seed(t, "alice", 7)
	for i := 11; i <= 17; i++ {
		if err := bob.Create(ctx, s.item(i, "bob")); err != nil {
			t.Fatal(err)
		}
	}
	first, err := alice.List(ctx, database.ListRequest{PageSize: 3})
	if err != nil || first.NextPageToken == "" {
		t.Fatalf("first page: %v, token %q", err, first.NextPageToken)
	}
	token := first.NextPageToken
	// The page size may change between pages.
	second, err := alice.List(ctx, database.ListRequest{PageSize: 2, PageToken: token})
	if err != nil || !slices.Equal(itemIDs(second.Items), []string{"i004", "i003"}) {
		t.Fatalf("second page with another size = %v, %v", itemIDs(second.Items), err)
	}
	// Everything else is bound to the token.
	invalid := func(what string, repo *database.Repo[Item], req database.ListRequest) {
		t.Helper()
		_, err := repo.List(ctx, req)
		wantCode(t, err, codes.InvalidArgument, what)
		if !database.IsInvalidPageToken(err) {
			t.Fatalf("%s: IsInvalidPageToken is false for %v", what, err)
		}
	}
	invalid("another owner", bob, database.ListRequest{PageSize: 3, PageToken: token})
	invalid("another filter", alice, database.ListRequest{PageSize: 3, PageToken: token,
		Filter: database.C{{Key: "labels", Value: "mod0", C: database.Contains}}})
	invalid("another order", alice, database.ListRequest{PageSize: 3, PageToken: token, OrderBy: []string{"rank"}})
	invalid("garbage", alice, database.ListRequest{PageToken: "not-a-token"})
	invalid("truncated", alice, database.ListRequest{PageToken: token[:len(token)-4]})
	flipped := []byte(token)
	if flipped[len(flipped)/2] == 'A' {
		flipped[len(flipped)/2] = 'B'
	} else {
		flipped[len(flipped)/2] = 'A'
	}
	invalid("altered", alice, database.ListRequest{PageToken: string(flipped)})
	// Tokens are opaque: the cursor values are not readable in them.
	if len(token) < 20 {
		t.Fatalf("token %q is suspiciously short", token)
	}
}

func (s *suite) testTransactions(t *testing.T) {
	if s.opts.NoTransactions {
		t.Skip("the engine under test has no transactions")
	}
	ctx := t.Context()
	boom := fmt.Errorf("boom")
	err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
		items := s.items.WithDB(tx).Scope("alice")
		if err := items.Create(ctx, s.item(1, "alice")); err != nil {
			return err
		}
		// Reads inside the transaction see its own writes.
		if _, err := items.Get(ctx, "i001"); err != nil {
			return fmt.Errorf("read own write: %w", err)
		}
		if err := items.Create(ctx, s.item(2, "alice")); err != nil {
			return err
		}
		return boom
	})
	if err == nil || err.Error() != boom.Error() {
		t.Fatalf("Transact error = %v, want boom", err)
	}
	if n, err := s.items.Unscoped().Count(ctx, nil); err != nil || n != 0 {
		t.Fatalf("after rollback: %d records, %v (want 0)", n, err)
	}
	err = database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
		items := s.items.WithDB(tx).Scope("alice")
		if err := items.Create(ctx, s.item(1, "alice")); err != nil {
			return err
		}
		return items.Patch(ctx, "i001", "v1", database.D{{Key: "title", Value: "in tx"}, {Key: "etag", Value: "v2"}})
	})
	if err != nil {
		t.Fatalf("Transact commit: %v", err)
	}
	got, err := s.items.Scope("alice").Get(ctx, "i001")
	if err != nil || got.Title != "in tx" {
		t.Fatalf("after commit: %+v, %v", got, err)
	}
	// A panic rolls back as well.
	func() {
		defer func() { _ = recover() }()
		_ = database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
			_ = s.items.WithDB(tx).Scope("alice").Create(ctx, s.item(3, "alice"))
			panic("panic inside the transaction")
		})
	}()
	if ok, err := s.items.Scope("alice").Exists(ctx, "i003"); err != nil || ok {
		t.Fatalf("after panic: exists = %v, %v (want false)", ok, err)
	}
}

// testCounters fixes the contract of IncrCounter, DecrCounter and GetCounter:
//
//   - a counter that does not exist reads 0;
//   - IncrCounter adds count; on a counter that does not exist the first
//     increment of 1 yields start, so the value becomes start+count-1
//     (start is the first number of a sequence: with start 1000 the calls
//     hand out 1000, 1001, ...). start is ignored once the counter exists;
//   - DecrCounter subtracts count and does nothing to a counter that does
//     not exist. A counter may reach zero and go below it; it is never
//     removed implicitly;
//   - concurrent increments are not lost, including the ones that race to
//     create the counter (which needs the unique key on project and key);
//   - counters take part in transactions.
func (s *suite) testCounters(t *testing.T) {
	ctx := t.Context()
	// Unique per (project, key): two callers creating the same counter must
	// not make two of them. SQL tables declare it as their primary key.
	if err := database.EnsureIndexes(ctx, s.db, CounterTable,
		database.Index{Fields: []string{"project", "key"}, Unique: true}); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}
	want := func(key string, want int64, what string) {
		t.Helper()
		got, err := s.db.GetCounter(ctx, CounterTable, key)
		if err != nil || got != want {
			t.Fatalf("%s: counter %q = %d, %v (want %d)", what, key, got, err, want)
		}
	}
	do := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	want("orders", 0, "a counter that does not exist")
	do("DecrCounter of a missing counter", s.db.DecrCounter(ctx, CounterTable, "orders", 3))
	want("orders", 0, "after DecrCounter of a missing counter")
	// The decrement above did not create the counter: it still starts at start.
	do("first IncrCounter", s.db.IncrCounter(ctx, CounterTable, "orders", 1000, 1))
	want("orders", 1000, "first increment of 1")
	do("IncrCounter", s.db.IncrCounter(ctx, CounterTable, "orders", 1000, 1))
	want("orders", 1001, "second increment of 1")
	do("IncrCounter by 5", s.db.IncrCounter(ctx, CounterTable, "orders", 7, 5))
	want("orders", 1006, "increment of 5 with another start")
	do("DecrCounter", s.db.DecrCounter(ctx, CounterTable, "orders", 6))
	want("orders", 1000, "decrement of 6")
	// A first increment of more than one.
	do("first IncrCounter by 10", s.db.IncrCounter(ctx, CounterTable, "batch", 1, 10))
	want("batch", 10, "first increment of 10 from start 1")
	want("orders", 1000, "another key")
	// Zero and below: the counter stays, and the next increment continues
	// from its value instead of starting over.
	do("DecrCounter to zero", s.db.DecrCounter(ctx, CounterTable, "batch", 10))
	want("batch", 0, "decrement to zero")
	do("IncrCounter from zero", s.db.IncrCounter(ctx, CounterTable, "batch", 500, 2))
	want("batch", 2, "increment after reaching zero")
	do("DecrCounter below zero", s.db.DecrCounter(ctx, CounterTable, "batch", 5))
	want("batch", -3, "decrement below zero")
	do("IncrCounter from below zero", s.db.IncrCounter(ctx, CounterTable, "batch", 500, 1))
	want("batch", -2, "increment from below zero")
	// A key is data, never statement text.
	const hostile = "k' OR '1'='1"
	do("IncrCounter with a hostile key", s.db.IncrCounter(ctx, CounterTable, hostile, 1, 1))
	want(hostile, 1, "hostile key")
	want("orders", 1000, "after the hostile key")

	// Concurrent callers, all racing to create the counter first.
	const writers, each = 8, 5
	var (
		wg     sync.WaitGroup
		failed atomic.Value
	)
	for range writers {
		wg.Go(func() {
			for range each {
				if err := s.db.IncrCounter(ctx, CounterTable, "tickets", 1, 1); err != nil {
					failed.Store(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if err, _ := failed.Load().(error); err != nil {
		t.Fatalf("concurrent IncrCounter: %v", err)
	}
	want("tickets", writers*each, "concurrent increments from start 1")

	if s.opts.NoTransactions {
		return
	}
	boom := fmt.Errorf("boom")
	err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
		if err := tx.IncrCounter(ctx, CounterTable, "orders", 1000, 50); err != nil {
			return err
		}
		if err := tx.IncrCounter(ctx, CounterTable, "in_tx", 1, 1); err != nil {
			return err
		}
		if got, err := tx.GetCounter(ctx, CounterTable, "orders"); err != nil || got != 1050 {
			return fmt.Errorf("read own write: %d, %w", got, err)
		}
		return boom
	})
	if err == nil || err.Error() != boom.Error() {
		t.Fatalf("Transact error = %v, want boom", err)
	}
	want("orders", 1000, "after rollback")
	want("in_tx", 0, "a counter created in a rolled back transaction")
	do("Transact commit", database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
		if err := tx.IncrCounter(ctx, CounterTable, "orders", 1000, 50); err != nil {
			return err
		}
		return tx.DecrCounter(ctx, CounterTable, "tickets", 40)
	}))
	want("orders", 1050, "after commit")
	want("tickets", 0, "after commit")
}

// testClose: Close comes while calls are under way, at a shutdown that waits no
// longer. Such a call ends with its result or with an error, and one that comes
// later with an error; none of them panics. To close what is closed is no error.
func (s *suite) testClose(t *testing.T) {
	if s.opts.Open == nil {
		t.Skip("Options.Open is not set")
	}
	ctx := t.Context()
	db := s.opts.Open(t)
	first := database.C{{Key: "id", Value: "i001"}}
	if err := db.InsertOne(ctx, Table, s.item(1, "alice")); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func() error{
		"HealthCheck": func() error { return database.HealthCheck(db)(ctx) },
		"Count":       func() error { _, err := db.Count(ctx, Table, first); return err },
		"Find":        func() error { return db.Find(ctx, Table, first, nil, 0, &[]*Item{}) },
		"InsertOne":   func() error { return db.InsertOne(ctx, Table, s.item(2, "alice")) },
		"UpdateOne": func() error {
			_, err := db.UpdateOne(ctx, Table, first, database.D{{Key: "title", Value: "t"}})
			return err
		},
		"IncrCounter": func() error { return db.IncrCounter(ctx, CounterTable, "closing", 1, 1) },
	}
	var began, callers sync.WaitGroup
	closed := make(chan struct{})
	for name, call := range calls {
		began.Add(1)
		callers.Go(func() {
			if err := call(); err != nil {
				t.Errorf("%s before Close: %v", name, err)
			}
			began.Done()
			for {
				select {
				case <-closed:
					return
				default:
					_ = call()
				}
			}
		})
	}
	began.Wait()
	for _, what := range []string{"Close", "a second Close"} {
		if err := db.Close(ctx); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	close(closed)
	callers.Wait()
	for name, call := range calls {
		if call() == nil {
			t.Errorf("%s after Close: no error", name)
		}
	}
}
