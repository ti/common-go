package mongo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// A value that MongoDB cannot hold is the fault of the caller, whichever way it is written.
// It used to be a panic in most of them.
func TestValueThatCannotBeWritten(t *testing.T) {
	const table = "dbtest_large"
	type large struct {
		ID string `json:"id"`
		N  uint64 `json:"n"`
	}
	m, id := connect(t, table), database.C{{Key: "id", Value: "a"}}
	bad := &large{ID: "a", N: 1 << 63}
	project, err := m.GetDatabase(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []database.Database{m, project} {
		_, insert := db.Insert(t.Context(), table, []*large{{ID: "b"}, bad})
		_, update := db.UpdateOne(t.Context(), table, id, bad)
		_, field := db.UpdateOne(t.Context(), table, id, database.D{{Key: "n", Value: bad.N}})
		_, replaceOne := db.ReplaceOne(t.Context(), table, id, bad)
		_, replace := db.Replace(t.Context(), table, []string{"id"}, bad)
		_, insertNew := database.InsertNew(t.Context(), db, table, []string{"id"}, bad)
		for name, err := range map[string]error{
			"InsertOne": db.InsertOne(t.Context(), table, bad), "Insert": insert, "UpdateOne": update, "UpdateOne with a D": field,
			"ReplaceOne": replaceOne, "Replace": replace, "InsertNew": insertNew,
			"Upsert": database.Upsert(t.Context(), db, table, []string{"id"}, bad, database.D{{Key: "n", Value: 1}}),
		} {
			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s: %v, want InvalidArgument", name, err)
			}
		}
	}
	if n, err := m.Count(t.Context(), table, nil); err != nil || n != 0 {
		t.Errorf("%d records are there, %v; want none", n, err)
	}
}

// connect opens the server that is configured, with an empty table.
func connect(t *testing.T, table string) *Mongo {
	t.Helper()
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	m, err := New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	clean := func() { _, _ = m.Delete(context.Background(), table, nil) }
	clean()
	t.Cleanup(func() {
		clean()
		_ = m.Close(context.Background())
	})
	return m
}

type numbered struct {
	N    int64  `json:"n"`
	Name string `json:"name"`
}

// A result that ends before its last record is an error, not a shorter result.
func TestResultThatBreaks(t *testing.T) {
	const table, records = "dbtest_broken", 300 // more than the server sends at first
	m := connect(t, table)
	rows := make([]*numbered, records)
	for i := range rows {
		rows[i] = &numbered{N: int64(i)}
	}
	if n, err := m.Insert(t.Context(), table, rows); err != nil || n != records {
		t.Fatalf("Insert = %d, %v", n, err)
	}
	broken := func() *monogRow {
		t.Helper()
		found, err := m.FindRows(t.Context(), table, nil, []string{"n"}, 0, &numbered{})
		if err != nil {
			t.Fatal(err)
		}
		cur := found.(*monogRow).cur
		if err := m.DefaultDatabase().RunCommand(t.Context(), bson.D{{Key: "killCursors", Value: table}, {Key: "cursors", Value: bson.A{cur.ID()}}}).Err(); err != nil {
			t.Fatal(err)
		}
		return found.(*monogRow)
	}
	found, n := broken(), 0
	for found.Next() {
		n++
	}
	if err := found.Close(); err == nil || n == 0 || n >= records {
		t.Errorf("FindRows: Close = %v after %d records, want what has ended them", err, n)
	}
	var list []*numbered
	if err := collectRows(table, broken(), &list); err == nil || len(list) != 0 {
		t.Errorf("Find: %d records and the error %v, want an error alone", len(list), err)
	}
}

// What the server says, by the reason.
func TestCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want codes.Code
	}{
		{mongo.CommandError{Code: 112}, codes.Aborted},
		{mongo.CommandError{Code: 251, Labels: []string{"TransientTransactionError"}}, codes.Aborted},
		{mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}, codes.AlreadyExists},
		{mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{Code: 11000}}}, codes.AlreadyExists},
		{mongo.CommandError{Code: 50, Name: "MaxTimeMSExpired"}, codes.DeadlineExceeded},
		{mongo.CommandError{Code: 11600}, codes.Unavailable},
		{mongo.CommandError{Code: 10107}, codes.Unavailable},
		{mongo.CommandError{Labels: []string{"NetworkError"}}, codes.Unavailable},
		{topology.ServerSelectionError{Wrapped: errors.New("server selection timeout")}, codes.Unavailable},
		{context.Canceled, codes.Canceled},
		{mongo.ErrNoDocuments, codes.NotFound},
		{errors.New("anything else"), codes.Internal},
	} {
		if err := convertToStatusError("t", tc.err); status.Code(err) != tc.want {
			t.Errorf("%v: %v, want %s", tc.err, err, tc.want)
		}
	}
	if err := convertToStatusError("t", nil); err != nil {
		t.Errorf("no error: %v", err)
	}
}

// The key "-list[*].field" removes objects from a list, beside what else is changed.
func TestRemoveFromAListOfObjects(t *testing.T) {
	const table = "dbtest_groups"
	m := connect(t, table)
	col := m.Collection(table)
	if _, err := col.InsertOne(t.Context(), bson.D{{Key: "_id", Value: 1}, {Key: "n", Value: 1},
		{Key: "groups", Value: bson.A{bson.D{{Key: "id", Value: "a"}}, bson.D{{Key: "id", Value: "b"}}}}}); err != nil {
		t.Fatal(err)
	}
	one := database.C{{Key: "_id", Value: 1}}
	for _, step := range []struct {
		set  database.D
		want string
	}{
		{database.D{{Key: "-groups[*].id", Value: "a"}}, `{"_id":1,"n":1,"groups":[{"id":"b"}]}`},
		{database.D{{Key: "-groups[*].id", Value: "b"}, {Key: "n", Value: 2}}, `{"_id":1,"n":2,"groups":[]}`},
	} {
		if n, err := m.UpdateOne(t.Context(), table, one, step.set); err != nil || n != 1 {
			t.Fatalf("%v: %d, %v", step.set, n, err)
		}
		record, err := col.FindOne(t.Context(), bson.D{{Key: "_id", Value: 1}}).Raw()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := bson.MarshalExtJSON(record, false, false); err != nil || string(got) != step.want {
			t.Errorf("after %v: %s, %v; want %s", step.set, got, err, step.want)
		}
	}
	for _, key := range []string{"-groups", "-groups.id", "-groups[*]", "-groups[2].id"} {
		_, err := m.UpdateOne(t.Context(), table, one, database.D{{Key: key, Value: "a"}})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("update key %q: %v, want InvalidArgument", key, err)
		}
	}
}

// The different values of a field are those of the project and of the filter. They
// used to be the ones of all records, of other projects as well.
func TestDistinctOfAProject(t *testing.T) {
	const table = "dbtest_distinct"
	m := connect(t, table)
	for project, names := range map[string][]string{"a": {"x", "x", "y", "z"}, "b": {"secret"}} {
		view, _ := m.GetDatabase(t.Context(), project)
		for i, name := range names {
			if err := view.InsertOne(t.Context(), table, &numbered{N: int64(i), Name: name}); err != nil {
				t.Fatal(err)
			}
		}
	}
	view, _ := m.GetDatabase(t.Context(), "a")
	page, err := PageQuery[numbered](t.Context(), view.(*Mongo), table, &database.PageQueryRequest{
		Select: []string{"$name"}, Filters: database.C{{Key: "n", Value: 3, C: database.Lt}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range page.Data {
		names = append(names, r.Name)
	}
	if slices.Sort(names); fmt.Sprint(names) != "[x y]" {
		t.Errorf("the names of project a are %q, want x and y", names)
	}
}
