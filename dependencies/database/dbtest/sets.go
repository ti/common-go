package dbtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

// MemberTable is the table of the records whose key has two fields. SQL backends
// must create it first with Migrations; on PostgreSQL it is partitioned by hash.
const MemberTable = "dbtest_members"

// Member is a record of MemberTable. Another unique index is on the group and the
// seat. The column role has a default.
type Member struct {
	GroupID  string     `json:"group_id"`
	UserID   int64      `json:"user_id"`
	Role     string     `json:"role,omitempty"`
	Visits   int64      `json:"visits"`
	Tags     []string   `json:"tags"`
	SeenTime *time.Time `json:"seen_time"`
	Seat     string     `json:"seat"`
}

func (m *Member) String() string {
	seen := "never"
	if m.SeenTime != nil {
		seen = m.SeenTime.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s/%d %q visits=%d tags=%q seen=%s seat=%s", m.GroupID, m.UserID, m.Role, m.Visits, m.Tags, seen, m.Seat)
}

// memberKey is the primary key of MemberTable.
var memberKey = []string{"group_id", "user_id"}

func member(group string, user int64) *Member {
	return &Member{GroupID: group, UserID: user, Role: "writer", Visits: 1, Seat: fmt.Sprintf("s%d", user)}
}

// members makes the indexes of MemberTable, for a store that has no migrations.
func (s *suite) members(t *testing.T) {
	t.Helper()
	if err := database.EnsureIndexes(t.Context(), s.db, MemberTable, database.Index{Fields: memberKey, Unique: true},
		database.Index{Fields: []string{"group_id", "seat"}, Unique: true}); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}
}

// are: these and no others are the members of the group, in the order of their ids.
func (s *suite) are(t *testing.T, what, group string, want ...*Member) {
	t.Helper()
	var got []*Member
	if err := s.db.Find(t.Context(), MemberTable, database.C{{Key: "group_id", Value: group}}, []string{"user_id"}, 0, &got); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if g, w := fmt.Sprint(got), fmt.Sprint(want); g != w {
		t.Errorf("%s:\n got %s\nwant %s", what, g, w)
	}
}

// atOnce runs fn n times at the same time and returns what went wrong.
func atOnce(n int, fn func(i int) error) error {
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = fn(i) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// testInsertNew: a record whose key is taken is not inserted, and that is no error.
func (s *suite) testInsertNew(t *testing.T) {
	ctx := t.Context()
	s.members(t)
	insertNew := func(what string, db database.Database, m *Member, keys []string, want bool) {
		t.Helper()
		if inserted, err := database.InsertNew(ctx, db, MemberTable, keys, m); err != nil || inserted != want {
			t.Errorf("%s: inserted = %v, %v; want %v", what, inserted, err, want)
		}
	}
	first, again := member("g", 1), member("g", 1)
	again.Role, again.Visits, again.Seat = "owner", 9, "other"
	insertNew("the first", s.db, first, memberKey, true)
	insertNew("the same key", s.db, again, memberKey, false)
	insertNew("the keys in another order", s.db, again, []string{"user_id", "group_id"}, false)
	insertNew("another user", s.db, member("g", 2), memberKey, true)
	insertNew("another group", s.db, member("h", 1), memberKey, true)
	s.are(t, "after the inserts", "g", first, member("g", 2))

	// 0 and an empty text are values.
	empty := member("", 0)
	insertNew("a key of empty values", s.db, empty, memberKey, true)
	insertNew("a key of empty values again", s.db, empty, memberKey, false)
	s.are(t, "a key of empty values", "", empty)

	// The seat is taken: that is another index than the one that was asked about.
	seated := member("g", 3)
	seated.Seat = "s1"
	_, err := database.InsertNew(ctx, s.db, MemberTable, memberKey, seated)
	wantCode(t, err, codes.AlreadyExists, "InsertNew with a seat that is taken")
	for name, keys := range map[string][]string{
		"no keys": nil, "a key that is no field": {"group_id", "nothing"}, "a key without a value": {"group_id", "seen_time"},
	} {
		_, err := database.InsertNew(ctx, s.db, MemberTable, keys, member("g", 4))
		wantCode(t, err, codes.InvalidArgument, "InsertNew with "+name)
	}
	s.are(t, "after what was refused", "g", first, member("g", 2))

	var inserted atomic.Int64
	if err := atOnce(20, func(i int) error {
		m := member("crowd", 1)
		m.Visits = int64(i)
		ok, err := database.InsertNew(ctx, s.db, MemberTable, memberKey, m)
		if ok {
			inserted.Add(1)
		}
		return err
	}); err != nil || inserted.Load() != 1 {
		t.Errorf("of 20 at once %d inserted, %v; want 1", inserted.Load(), err)
	}

	if s.opts.NoTransactions {
		return
	}
	if err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
		insertNew("in a transaction, the same key", tx, again, memberKey, false)
		insertNew("in a transaction, a new one", tx, member("g", 5), memberKey, true)
		insertNew("in a transaction, its own", tx, member("g", 5), memberKey, false)
		return tx.InsertOne(ctx, MemberTable, member("g", 6))
	}); err != nil {
		t.Errorf("the transaction ended with %v", err)
	}
	s.are(t, "after the transaction", "g", first, member("g", 2), member("g", 5), member("g", 6))
}

// testUpsert: a record is inserted, or the one that is there is changed, and a
// change counts from what is stored.
func (s *suite) testUpsert(t *testing.T) {
	ctx := t.Context()
	s.members(t)
	seen := s.base.Add(time.Minute)
	upsert := func(m *Member, set database.D) {
		t.Helper()
		if err := database.Upsert(ctx, s.db, MemberTable, memberKey, m, set); err != nil {
			t.Fatalf("Upsert %s with %v: %v", m, set, err)
		}
	}
	doc := func() *Member { return member("g", 1) }
	want := member("g", 1)
	for _, step := range []struct {
		name string
		set  database.D
		then func()
	}{
		{"inserted, and nothing set", database.D{{Key: "visits", Value: database.Inc(5)}}, func() {}},
		{"a number more", database.D{{Key: "visits", Value: database.Inc(5)}}, func() { want.Visits = 6 }},
		{"a value", database.D{{Key: "role", Value: "owner"}, {Key: "seen_time", Value: seen}},
			func() { want.Role, want.SeenTime = "owner", &seen }},
		{"the same value", database.D{{Key: "role", Value: "owner"}}, func() {}},
		{"the first member of a list", database.D{{Key: "tags", Value: database.AddToSet("a")}}, func() { want.Tags = []string{"a"} }},
		{"one that is there", database.D{{Key: "tags", Value: database.AddToSet("a")}}, func() {}},
		{"another, beside other changes", database.D{{Key: "role", Value: "reader"}, {Key: "tags", Value: database.AddToSet("b")},
			{Key: "visits", Value: database.Inc(-2)}},
			func() { want.Role, want.Tags, want.Visits = "reader", []string{"a", "b"}, 4 }},
		{"a member less", database.D{{Key: "tags", Value: database.Pull("a")}}, func() { want.Tags = []string{"b"} }},
		{"no value", database.D{{Key: "seen_time"}}, func() { want.SeenTime = nil }},
		{"a list", database.D{{Key: "tags", Value: []string{"x", "y"}}}, func() { want.Tags = []string{"x", "y"} }},
	} {
		upsert(doc(), step.set)
		step.then()
		s.are(t, step.name, "g", want)
	}

	seated := member("g", 2)
	seated.Seat = "s1"
	more := database.D{{Key: "visits", Value: database.Inc(1)}}
	wantCode(t, database.Upsert(ctx, s.db, MemberTable, memberKey, seated, more), codes.AlreadyExists, "Upsert with a seat that is taken")
	wantCode(t, database.Upsert(ctx, s.db, MemberTable, memberKey, doc(), nil), codes.InvalidArgument, "Upsert that sets nothing")
	wantCode(t, database.Upsert(ctx, s.db, MemberTable, nil, doc(), more), codes.InvalidArgument, "Upsert without keys")
	wantCode(t, database.Upsert(ctx, s.db, MemberTable, memberKey, doc(), append(more, more...)), codes.InvalidArgument,
		"Upsert that changes one field twice")
	s.are(t, "after what was refused", "g", want)

	const callers = 20
	if err := atOnce(callers, func(i int) error {
		m := member("crowd", 1)
		m.Tags = []string{fmt.Sprintf("t%02d", i)}
		return database.Upsert(ctx, s.db, MemberTable, memberKey, m,
			database.D{{Key: "visits", Value: database.Inc(1)}, {Key: "tags", Value: database.AddToSet(m.Tags[0])}})
	}); err != nil {
		t.Errorf("%d at once: %v", callers, err)
	}
	var crowd []*Member
	if err := s.db.Find(ctx, MemberTable, database.C{{Key: "group_id", Value: "crowd"}}, nil, 0, &crowd); err != nil || len(crowd) != 1 {
		t.Fatalf("after %d at once: %v, %v; want one record", callers, crowd, err)
	}
	if slices.Sort(crowd[0].Tags); crowd[0].Visits != callers || len(slices.Compact(crowd[0].Tags)) != callers {
		t.Errorf("after %d at once: %v; want each of them counted, and its tag", callers, crowd[0])
	}

	if s.opts.NoTransactions {
		return
	}
	undone := errors.New("undone")
	for _, end := range []error{undone, nil} {
		if err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
			return errors.Join(database.Upsert(ctx, tx, MemberTable, memberKey, doc(), more),
				database.Upsert(ctx, tx, MemberTable, memberKey, member("g", 3), more),
				database.Upsert(ctx, tx, MemberTable, memberKey, member("g", 3), more), end)
		}); !errors.Is(err, end) {
			t.Fatalf("Transact: %v, want %v", err, end)
		}
	}
	third := member("g", 3)
	want.Visits++
	third.Visits++
	s.are(t, "after the transaction", "g", want, third)
}

// testInsertMany: each record of a slice is written as InsertOne writes it, also
// where the fields that are empty differ, and all of them or none.
func (s *suite) testInsertMany(t *testing.T) {
	ctx := t.Context()
	s.members(t)
	seen := s.base.Add(time.Minute)
	of := func(group string) []*Member {
		return []*Member{
			{GroupID: group, UserID: 1, Seat: "a"},
			{GroupID: group, UserID: 2, Seat: "b", Role: "owner", Visits: 2},
			{GroupID: group, UserID: 3, Seat: "c", Tags: []string{"x"}, SeenTime: &seen},
			{GroupID: group, UserID: 4, Seat: "d"},
			{GroupID: group, UserID: 5, Seat: "e", Visits: 5, Tags: []string{"y", "z"}},
		}
	}
	for _, m := range of("one") {
		if err := s.db.InsertOne(ctx, MemberTable, m); err != nil {
			t.Fatal(err)
		}
	}
	var want []*Member
	if err := s.db.Find(ctx, MemberTable, database.C{{Key: "group_id", Value: "one"}}, []string{"user_id"}, 0, &want); err != nil {
		t.Fatal(err)
	}
	as := func(group string) []*Member {
		out := make([]*Member, len(want))
		for i, m := range want {
			c := *m
			c.GroupID, out[i] = group, &c
		}
		return out
	}
	if n, err := s.db.Insert(ctx, MemberTable, of("many")); err != nil || n != len(want) {
		t.Fatalf("Insert = %d, %v; want %d", n, err, len(want))
	}
	s.are(t, "a slice of pointers", "many", as("many")...)
	var values []Member
	for _, m := range of("values") {
		values = append(values, *m)
	}
	if n, err := s.db.Insert(ctx, MemberTable, values); err != nil || n != len(want) {
		t.Fatalf("Insert of values = %d, %v; want %d", n, err, len(want))
	}
	s.are(t, "a slice of values", "values", as("values")...)
	if n, err := s.db.Insert(ctx, MemberTable, []*Member{}); err == nil || n != 0 {
		t.Errorf("Insert of an empty slice = %d, %v; want an error", n, err)
	}

	if !s.opts.NoTransactions {
		refused := of("refused")
		refused[3].UserID = 2
		n, err := s.db.Insert(ctx, MemberTable, refused)
		if wantCode(t, err, codes.AlreadyExists, "Insert of a slice with one key twice"); n != 0 {
			t.Errorf("Insert of a slice with one key twice = %d, want 0", n)
		}
		s.are(t, "a slice with one key twice", "refused")
		if err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
			_, err := tx.Insert(ctx, MemberTable, of("tx"))
			return err
		}); err != nil {
			t.Errorf("Insert in a transaction: %v", err)
		}
		s.are(t, "in a transaction", "tx", as("tx")...)
	}

	lots := make([]*Member, 1000)
	for i := range lots {
		lots[i] = member("lots", int64(i+1))
	}
	if n, err := s.db.Insert(ctx, MemberTable, lots); err != nil || n != len(lots) {
		t.Errorf("Insert = %d, %v; want %d", n, err, len(lots))
	}
	if n, err := s.db.Count(ctx, MemberTable, database.C{{Key: "group_id", Value: "lots"}, {Key: "role", Value: "writer"}}); err != nil || n != int64(len(lots)) {
		t.Errorf("Count = %d, %v; want %d", n, err, len(lots))
	}
}

// testLists: conditions on what an array holds.
func (s *suite) testLists(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	type role string
	for i, labels := range [][]string{{"a", "b", "c"}, {"a", "b"}, {"b", "a", "a"}, {"c", `d"e\f`}, {}, nil} {
		item := s.item(i, "alice")
		item.Labels, item.Numbers = labels, nil
		for j := range labels {
			item.Numbers = append(item.Numbers, int64(i+j))
		}
		if err := alice.Create(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	const all, some, has = database.ContainsAll, database.ContainsAny, database.Contains
	everyone := []string{"i000", "i001", "i002", "i003", "i004", "i005"}
	for _, tc := range []struct {
		name  string
		key   string
		c     database.Condition
		value any
		want  []string
	}{
		{"has", "labels", has, "a", []string{"i000", "i001", "i002"}},
		{"has a number", "numbers", has, 3, []string{"i002", "i003"}}, // {0,1,2} {1,2} {2,3,4} {3,4}
		{"has no such number", "numbers", has, int64(9), nil},
		{"has nil", "labels", has, nil, nil},
		{"all of two", "labels", all, []string{"b", "a"}, []string{"i000", "i001", "i002"}},
		{"all of one twice", "labels", all, []string{"c", "c"}, []string{"i000", "i003"}},
		{"all of three", "labels", all, []string{"a", "b", "c"}, []string{"i000"}},
		{"all, but one is nowhere", "labels", all, []string{"a", "x"}, nil},
		{"all of the type of the program", "labels", all, []role{"a", "c"}, []string{"i000"}},
		{"all of any", "labels", all, []any{"a", "c"}, []string{"i000"}},
		{"all numbers", "numbers", all, []int64{3, 4}, []string{"i002", "i003"}},
		{"all numbers of another type", "numbers", all, []int{1, 2}, []string{"i000", "i001"}},
		{"all with signs", "labels", all, []string{`d"e\f`}, []string{"i003"}},
		{"all of nothing", "labels", all, []string{}, everyone},
		{"all of no slice", "labels", all, []string(nil), everyone},
		{"one of one", "labels", some, []string{"c"}, []string{"i000", "i003"}},
		{"one of two", "labels", some, []string{"x", "c"}, []string{"i000", "i003"}},
		{"one of many", "labels", some, []string{"a", "c", "x"}, []string{"i000", "i001", "i002", "i003"}},
		{"one with signs", "labels", some, []string{"x", `d"e\f`}, []string{"i003"}},
		{"none of them", "labels", some, []string{"x", "A", "ab"}, nil},
		{"one of the numbers", "numbers", some, []int64{0, 4}, []string{"i000", "i002", "i003"}},
		{"one of nothing", "labels", some, []string{}, nil},
		{"one of no slice", "labels", some, []string(nil), nil},
	} {
		cond := database.C{{Key: tc.key, Value: tc.value, C: tc.c}}
		rows, err := alice.ListAfter(ctx, cond, []string{"id"}, nil, 0)
		if err != nil || !slices.Equal(itemIDs(rows), tc.want) {
			t.Errorf("%s: %v, %v; want %v", tc.name, itemIDs(rows), err, tc.want)
		}
	}
	// Beside other conditions, and in an alternative.
	cond := database.C{{Key: "id", Value: "i000", C: database.Ne}, {Key: "labels", Value: []string{"a", "b"}, C: all},
		database.AnyOf(database.C{{Key: "labels", Value: []string{"c"}, C: some}}, database.C{{Key: "numbers", Value: []int{4, 5}, C: some}})}
	if rows, err := alice.ListAfter(ctx, cond, []string{"id"}, nil, 0); err != nil || !slices.Equal(itemIDs(rows), []string{"i002"}) {
		t.Errorf("beside others: %v, %v; want i002", itemIDs(rows), err)
	}
	for _, c := range []database.Condition{all, some} {
		for _, value := range []any{"a", nil} {
			_, err := s.db.Count(ctx, Table, database.C{{Key: "labels", Value: value, C: c}})
			wantCode(t, err, codes.InvalidArgument, fmt.Sprintf("a list condition with %v", value))
		}
	}
}

// testNil: a field that has no value is found with nil, and one that has a value
// with Ne and nil. A list is no such field: what the engines store for an empty one
// is not the same.
func (s *suite) testNil(t *testing.T) {
	ctx := t.Context()
	alice := s.items.Scope("alice")
	with, without := s.item(1, "alice"), s.item(2, "alice")
	with.DueTime, with.Score = timestamppb.New(s.base), new(0.0)
	if err := errors.Join(alice.Create(ctx, with), alice.Create(ctx, without)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"due_time", "score"} {
		for _, none := range []any{nil, (*time.Time)(nil), (*string)(nil)} {
			for c, want := range map[database.Condition]string{database.Eq: "i002", database.Ne: "i001"} {
				rows, err := alice.ListAfter(ctx, database.C{{Key: key, Value: none, C: c}, {Key: "rank", Value: 0, C: database.Gt}}, []string{"id"}, nil, 0)
				if err != nil || !slices.Equal(itemIDs(rows), []string{want}) {
					t.Errorf("%s, condition %d with %T(nil): %v, %v; want %s", key, c, none, itemIDs(rows), err, want)
				}
			}
		}
	}
	// Among other values nil is one of them.
	for _, tc := range []struct {
		c      database.Condition
		values any
		want   []string
	}{
		{database.In, []any{nil, 7.0}, []string{"i002"}},
		{database.In, []*float64{nil, new(0.0)}, []string{"i001", "i002"}},
		{database.In, []any{nil}, []string{"i002"}},
		{database.Nin, []any{nil, 7.0}, []string{"i001"}},
		{database.Nin, []*float64{nil, new(0.0)}, nil},
		{database.Nin, []any{nil}, []string{"i001"}},
	} {
		rows, err := alice.ListAfter(ctx, database.C{{Key: "score", Value: tc.values, C: tc.c}}, []string{"id"}, nil, 0)
		if err != nil || !slices.Equal(itemIDs(rows), tc.want) {
			t.Errorf("score, condition %d with %v: %v, %v; want %v", tc.c, tc.values, itemIDs(rows), err, tc.want)
		}
	}
	// A record is not replaced by a field in which it has no value: many have none.
	_, err := s.db.Replace(ctx, Table, []string{"due_time"}, s.item(3, "alice"))
	wantCode(t, err, codes.InvalidArgument, "Replace by a field without a value")
	// A write to one is a write of no value.
	for _, none := range []any{nil, (*time.Time)(nil), (*timestamppb.Timestamp)(nil)} {
		if err := alice.Patch(ctx, "i001", nil, database.D{{Key: "due_time", Value: timestamppb.New(s.base)}}); err != nil {
			t.Fatal(err)
		}
		if err := alice.Patch(ctx, "i001", nil, database.D{{Key: "due_time", Value: none}}); err != nil {
			t.Fatal(err)
		}
		if n, err := alice.Count(ctx, database.C{{Key: "due_time", Value: nil}}); err != nil || n != 2 {
			t.Errorf("after a write of %T(nil) %d records have no time, %v; want 2", none, n, err)
		}
	}
	if n, err := alice.Count(ctx, nil); err != nil || n != 2 {
		t.Errorf("there are %d records, %v; want the two", n, err)
	}
	if n, err := s.db.Delete(ctx, Table, database.C{{Key: "score", Value: nil}}); err != nil || n != 1 {
		t.Errorf("Delete of what has no score removed %d, %v; want 1", n, err)
	}
}

// testTimePointers: a *time.Time is a time, or no value.
func (s *suite) testTimePointers(t *testing.T) {
	ctx := t.Context()
	s.members(t)
	seen, later := s.base, s.base.Add(time.Hour)
	never, once := member("g", 1), member("g", 2)
	once.SeenTime = &seen
	if err := errors.Join(s.db.InsertOne(ctx, MemberTable, never), s.db.InsertOne(ctx, MemberTable, once)); err != nil {
		t.Fatal(err)
	}
	s.are(t, "inserted", "g", never, once)

	for _, tc := range []struct {
		c     database.Condition
		value any
		want  int64
	}{
		{database.Eq, seen, 1}, {database.Eq, &seen, 1}, {database.Lt, &later, 1}, {database.Lt, later, 1}, {database.Gt, &seen, 0},
		{database.In, []time.Time{later, seen}, 1}, {database.In, []*time.Time{&later, &seen}, 1},
	} {
		if n, err := s.db.Count(ctx, MemberTable, database.C{{Key: "seen_time", Value: tc.value, C: tc.c}}); err != nil || n != tc.want {
			t.Errorf("seen_time, condition %d with %T: %d, %v; want %d", tc.c, tc.value, n, err, tc.want)
		}
	}

	first := database.C{{Key: "group_id", Value: "g"}, {Key: "user_id", Value: int64(1)}}
	for name, doc := range map[string]any{
		"fields": database.D{{Key: "seen_time", Value: &later}}, "map": map[string]any{"seen_time": &later},
		"struct": &struct {
			SeenTime *time.Time `json:"seen_time"`
		}{&later},
	} {
		if _, err := s.db.UpdateOne(ctx, MemberTable, first, database.D{{Key: "seen_time", Value: nil}}); err != nil && !database.IsNotFound(err) {
			t.Fatal(err)
		}
		if _, err := s.db.UpdateOne(ctx, MemberTable, first, doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		never.SeenTime = &later
		s.are(t, "updated with "+name, "g", never, once)
	}
	// Written over by a record that has none.
	never.SeenTime = nil
	if n, err := s.db.Replace(ctx, MemberTable, memberKey, never); err != nil || n != 1 {
		t.Fatalf("Replace = %d, %v", n, err)
	}
	s.are(t, "replaced", "g", never, once)

	// The same column as a time.Time, which a program may have declared.
	type plain struct {
		SeenTime time.Time `json:"seen_time"`
	}
	var as plain
	if err := s.db.FindOne(ctx, MemberTable, database.C{{Key: "user_id", Value: int64(2)}}, &as); err != nil || !as.SeenTime.Equal(seen) {
		t.Errorf("read as a time.Time: %v, %v; want %v", as.SeenTime, err, seen)
	}
	if err := s.db.FindOne(ctx, MemberTable, first, &as); err != nil {
		t.Errorf("no value read as a time.Time: %v", err)
	}
}

// testLocks: what one transaction has read to change it, no other one changes.
func (s *suite) testLocks(t *testing.T) {
	ctx := t.Context()
	s.seed(t, "alice", 4)
	_, err := database.WithLock(s.db, database.ForUpdate)
	if s.opts.NoLocks {
		wantCode(t, err, codes.Unimplemented, "WithLock")
		return
	}
	wantCode(t, err, codes.FailedPrecondition, "WithLock outside of a transaction")
	if s.opts.NoTransactions {
		return
	}
	if err := database.Transact(ctx, s.db, func(_ context.Context, tx database.Database) error {
		_, err := database.WithLock(tx, 0)
		wantCode(t, err, codes.InvalidArgument, "WithLock without a lock")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Each one reads a number, and writes one more: none of them is lost. Every way
	// to read takes the lock.
	id := database.C{{Key: "id", Value: "i001"}}
	reads := []func(tx database.Database) (int64, error){
		func(tx database.Database) (int64, error) {
			var item Item
			err := tx.FindOne(ctx, Table, id, &item)
			return item.Rank, err
		},
		func(tx database.Database) (int64, error) {
			var rows []*Item
			err := tx.Find(ctx, Table, id, []string{"id"}, 1, &rows)
			return oneRank(rows, err)
		},
		func(tx database.Database) (int64, error) {
			var rows []*Item
			err := database.FindAfter(ctx, tx, Table, id, []string{"id"}, nil, 1, &rows)
			return oneRank(rows, err)
		},
		func(tx database.Database) (int64, error) {
			rows, err := tx.FindRows(ctx, Table, id, []string{"id"}, 1, &Item{})
			if err != nil {
				return 0, err
			}
			defer func() { _ = rows.Close() }()
			if !rows.Next() {
				return 0, errors.New("no record")
			}
			item, err := rows.Decode()
			if err != nil {
				return 0, err
			}
			return item.(*Item).Rank, nil
		},
		func(tx database.Database) (int64, error) {
			item, err := s.items.WithDB(tx).Scope("alice").Get(ctx, "i001")
			if err != nil {
				return 0, err
			}
			return item.Rank, nil
		},
	}
	const callers = 12
	if err := atOnce(callers, func(i int) error {
		return database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
			locked, err := database.WithLock(tx, database.ForUpdate)
			if err != nil {
				return err
			}
			rank, err := reads[i%len(reads)](locked)
			if err != nil {
				return err
			}
			_, err = tx.UpdateOne(ctx, Table, id, database.D{{Key: "rank", Value: rank + 1}})
			return err
		})
	}); err != nil {
		t.Errorf("%d transactions at once: %v", callers, err)
	}
	if item, err := s.items.Scope("alice").Get(ctx, "i001"); err != nil || item.Rank != 1+callers {
		t.Errorf("after %d transactions, each of which counts one more: %+v, %v; want rank %d", callers, item, err, 1+callers)
	}

	// Several workers take from one queue, and nothing twice. The order is the one of
	// an index: MySQL locks every record that it looks at, and without the index it
	// looks at all of them to sort them.
	queue := database.C{{Key: "owner", Value: "alice"}, {Key: "body", Value: "body"}}
	if err := atOnce(6, func(i int) error {
		for range 20 {
			taken := 0
			err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
				locked, err := database.WithLock(tx, database.SkipLocked)
				if err != nil {
					return err
				}
				var rows []*Item
				if err := locked.Find(ctx, Table, queue, Schema.OrderBy, 1, &rows); err != nil {
					return err
				}
				for _, r := range rows {
					taken++
					if _, err := tx.UpdateOne(ctx, Table, database.C{{Key: "id", Value: r.ID}},
						database.D{{Key: "body", Value: "taken"}, {Key: "etag", Value: r.Etag + fmt.Sprintf(" w%d", i)}}); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			if taken == 0 {
				time.Sleep(time.Millisecond)
			}
		}
		return nil
	}); err != nil {
		t.Errorf("workers: %v", err)
	}
	var rows []*Item
	if err := s.db.Find(ctx, Table, database.C{{Key: "owner", Value: "alice"}}, []string{"id"}, 0, &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Body != "taken" || len(r.Etag) != len("v1 w0") {
			t.Errorf("%s: %q, taken by %q; want it taken once", r.ID, r.Body, r.Etag)
		}
	}
	if !s.opts.OneWriter {
		s.testTwoTransactions(t)
	}
}

func oneRank(rows []*Item, err error) (int64, error) {
	if err != nil || len(rows) != 1 {
		return 0, errors.Join(err, fmt.Errorf("%d records", len(rows)))
	}
	return rows[0].Rank, nil
}

// testTwoTransactions: while one transaction holds some records, others see what
// is stored, leave them out, or wait for them.
func (s *suite) testTwoTransactions(t *testing.T) {
	ctx := t.Context()
	all := database.C{{Key: "owner", Value: "alice"}}
	begin := func(lock database.Lock) (tx database.Transaction, plain, locked database.Database) {
		t.Helper()
		tx, err := s.db.StartTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		plain = s.db.WithTransaction(ctx, tx)
		if locked, err = database.WithLock(plain, lock); err != nil {
			t.Fatal(err)
		}
		return tx, plain, locked
	}
	ids := func(db database.Database, limit int) []string {
		t.Helper()
		var rows []*Item
		if err := db.Find(ctx, Table, all, Schema.OrderBy, limit, &rows); err != nil {
			t.Fatal(err)
		}
		return itemIDs(rows)
	}
	first, plain, locked := begin(database.ForUpdate)
	defer func() { _ = first.Rollback() }()
	if got := ids(locked, 2); !slices.Equal(got, []string{"i004", "i003"}) {
		t.Fatalf("the first transaction locks %v", got)
	}
	if _, err := plain.UpdateOne(ctx, Table, database.C{{Key: "id", Value: "i003"}}, database.D{{Key: "title", Value: "changed"}}); err != nil {
		t.Fatal(err)
	}
	if got := ids(s.db, 0); len(got) != 4 {
		t.Errorf("outside of a transaction there is %v, want all four", got)
	}
	second, _, skipping := begin(database.SkipLocked)
	if got := ids(skipping, 0); !slices.Equal(got, []string{"i002", "i001"}) {
		t.Errorf("the second transaction finds %v, want what is not locked", got)
	}
	var one Item
	wantCode(t, skipping.FindOne(ctx, Table, database.C{{Key: "id", Value: "i004"}}, &one), codes.NotFound, "FindOne of what is locked")
	if err := second.Commit(); err != nil {
		t.Fatal(err)
	}

	waited := make(chan string, 1)
	go func() {
		var item Item
		err := database.Transact(ctx, s.db, func(ctx context.Context, tx database.Database) error {
			locked, err := database.WithLock(tx, database.ForUpdate)
			if err != nil {
				return err
			}
			return locked.FindOne(ctx, Table, database.C{{Key: "id", Value: "i003"}}, &item)
		})
		waited <- fmt.Sprint(item.Title, " ", err)
	}()
	select {
	case got := <-waited:
		t.Errorf("a transaction reads what is locked, without waiting: %s", got)
		return
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-waited; got != "changed <nil>" {
		t.Errorf("after it has waited it reads %q, want what the first transaction has written", got)
	}
}
