package mongo_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/database/dbtest"
	"github.com/ti/common-go/dependencies/mongo"
)

// The conformance suite against a real MongoDB. Set the URI to run it; the
// transaction tests need a replica set (TEST_MONGODB_STANDALONE=1 skips them):
//
//	TEST_MONGODB_URI='mongodb://host:27017/dbtest?directConnection=true'
func TestConformanceMongo(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	open := func(t *testing.T) database.Database {
		t.Helper()
		db, err := database.New(t.Context(), uri)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close(t.Context()) })
		return db
	}
	dbtest.Run(t, open(t), dbtest.Options{
		TimePrecision:  time.Millisecond, // BSON dates are milliseconds
		NoTransactions: os.Getenv("TEST_MONGODB_STANDALONE") != "",
		NoLocks:        true,
		Open:           open,
	})
}

// The client itself, which a service uses for what the interface does not have,
// answers after Close as well: with the driver's error.
func TestClosedClient(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	m, err := mongo.New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"a collection": func() error { return m.Collection(dbtest.Table).FindOne(t.Context(), bson.D{}).Err() },
		"the database": func() error {
			return m.DefaultDatabase().RunCommand(t.Context(), bson.D{{Key: "ping", Value: 1}}).Err()
		},
	} {
		if err := call(); !errors.Is(err, driver.ErrClientDisconnected) {
			t.Errorf("%s after Close: %v, want %v", name, err, driver.ErrClientDisconnected)
		}
	}
}

// A record that has its _id is, written again, the same for MongoDB: it answers
// that it modified none. The count of Replace is how many were there.
func TestReplaceTheSame(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	ctx := t.Context()
	db, err := database.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	const table = "dbtest_replace_same"
	type row struct {
		ID string `json:"_id"`
		N  int64  `json:"n"`
	}
	_, _ = db.Delete(ctx, table, nil)
	a, b := &row{ID: "a", N: 1}, &row{ID: "b", N: 1}
	if _, err := db.Insert(ctx, table, []*row{a, b}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Replace(ctx, table, nil, a); err != nil || n != 1 {
		t.Errorf("Replace one by the same = %d, %v; want 1", n, err)
	}
	if n, err := db.Replace(ctx, table, nil, []*row{a, {ID: "c"}, {ID: "b", N: 2}}); err != nil || n != 2 {
		t.Errorf("Replace three: the same, one that is not there, another = %d, %v; want 2", n, err)
	}
	_, _ = db.Delete(ctx, table, nil)
}

// Two transactions writing the same document: MongoDB aborts the second one
// with a write conflict, which must surface as database.IsConflict so that
// callers can retry.
func TestTransactionWriteConflict(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" || os.Getenv("TEST_MONGODB_STANDALONE") != "" {
		t.Skip("needs TEST_MONGODB_URI on a replica set")
	}
	ctx := t.Context()
	db, err := database.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(t.Context()) })
	const table = "dbtest_conflict"
	type row struct {
		ID string `json:"id"`
		N  int64  `json:"n"`
	}
	_, _ = db.Delete(ctx, table, nil)
	if err := db.InsertOne(ctx, table, &row{ID: "a"}); err != nil {
		t.Fatal(err)
	}
	cond := database.C{{Key: "id", Value: "a"}}
	tx1, err := db.StartTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx2, err := db.StartTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WithTransaction(ctx, tx1).UpdateOne(ctx, table, cond, database.D{{Key: "n", Value: int64(1)}}); err != nil {
		t.Fatalf("first writer: %v", err)
	}
	_, err = db.WithTransaction(ctx, tx2).UpdateOne(ctx, table, cond, database.D{{Key: "n", Value: int64(2)}})
	if !database.IsConflict(err) {
		t.Fatalf("second writer: got %v, want a conflict (Aborted)", err)
	}
	_ = tx2.Rollback()
	if err := tx1.Commit(); err != nil {
		t.Fatalf("commit of the first writer: %v", err)
	}
	var got row
	if err := db.FindOne(ctx, table, cond, &got); err != nil || got.N != 1 {
		t.Fatalf("after commit: %+v, %v", got, err)
	}
	_, _ = db.Delete(ctx, table, nil)
}

// A transaction is usually rolled back because its request was cancelled.
// The abort must still reach the server: it used the cancelled request
// context and failed, leaving the transaction open until the server timed
// it out.
func TestRollbackAfterCancelledRequest(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" || os.Getenv("TEST_MONGODB_STANDALONE") != "" {
		t.Skip("needs TEST_MONGODB_URI on a replica set")
	}
	db, err := database.New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	const table = "dbtest_cancel"
	type row struct {
		ID string `json:"id"`
	}
	_, _ = db.Delete(t.Context(), table, nil)
	if err := db.InsertOne(t.Context(), table, &row{ID: "seed"}); err != nil { // creates the collection
		t.Fatal(err)
	}
	reqCtx, cancel := context.WithCancel(t.Context())
	tx, err := db.StartTransaction(reqCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithTransaction(reqCtx, tx).InsertOne(reqCtx, table, &row{ID: "in-tx"}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback after the request was cancelled: %v", err)
	}
	// The document lock of the aborted transaction is gone: a write to the
	// same id succeeds at once instead of conflicting.
	if n, err := db.Count(t.Context(), table, database.C{{Key: "id", Value: "in-tx"}}); err != nil || n != 0 {
		t.Fatalf("after rollback: %d records, %v", n, err)
	}
	_, _ = db.Delete(t.Context(), table, nil)
}

// What only a document can hold: a list with a null in it, which is a list and
// not null, and a number inside another value.
func TestChangesInDocuments(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	ctx := t.Context()
	m, err := mongo.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	const table = "dbtest_documents"
	col := m.Collection(table)
	_, _ = m.Delete(ctx, table, nil)
	null := bson.D{{Key: "n", Value: nil}}
	for _, tc := range []struct {
		name string
		have bson.D
		set  database.D
		want bson.D
	}{
		{"a member beside a null", bson.D{{Key: "l", Value: bson.A{nil, "a"}}}, database.D{{Key: "l", Value: database.AddToSet("b")}},
			bson.D{{Key: "l", Value: bson.A{nil, "a", "b"}}}},
		{"a member less beside a null", bson.D{{Key: "l", Value: bson.A{nil, "a"}}}, database.D{{Key: "l", Value: database.Pull("a")}},
			bson.D{{Key: "l", Value: bson.A{nil}}}},
		{"a number inside", bson.D{{Key: "v", Value: bson.D{{Key: "n", Value: int64(1)}}}}, database.D{{Key: "v.n", Value: database.Inc(int64(2))}},
			bson.D{{Key: "v", Value: bson.D{{Key: "n", Value: int64(3)}}}}},
		{"a null inside", bson.D{{Key: "v", Value: null}}, database.D{{Key: "v.n", Value: database.Inc(int64(2))}},
			bson.D{{Key: "v", Value: bson.D{{Key: "n", Value: int64(2)}}}}},
		{"a null inside a list", bson.D{{Key: "v", Value: bson.A{null}}}, database.D{{Key: "v.0.n", Value: database.Inc(int64(2))}},
			bson.D{{Key: "v", Value: bson.A{bson.D{{Key: "n", Value: int64(2)}}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := bson.E{Key: "_id", Value: tc.name}
			if _, err := col.InsertOne(ctx, append(bson.D{id}, tc.have...)); err != nil {
				t.Fatal(err)
			}
			if n, err := m.UpdateOne(ctx, table, database.C{{Key: "_id", Value: tc.name}}, tc.set); err != nil || n != 1 {
				t.Fatalf("UpdateOne = %d, %v", n, err)
			}
			var got bson.D
			if err := col.FindOne(ctx, bson.D{id}).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if want := append(bson.D{id}, tc.want...); !reflect.DeepEqual(got, want) {
				t.Errorf("record = %v, want %v", got, want)
			}
		})
	}
	// Nothing of a change is stored where it is no change.
	if _, err := m.UpdateOne(ctx, table, nil, database.D{{Key: "v", Value: bson.M{"n": database.Inc(1)}}}); err == nil {
		t.Error("a change inside another value: no error")
	}
	_, _ = m.Delete(ctx, table, nil)
}

// Records of which one has no value are changed one by one, and each once: also
// when the change moves them in the index by which they were found.
func TestChangesMoveInAnIndex(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	db, err := database.New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	const table, records = "dbtest_moving", 300 // more than the server sends at first
	type row struct {
		N     int64    `json:"n"`
		Score *float64 `json:"score"`
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _ = db.Delete(ctx, table, nil)
	if err := database.EnsureIndexes(ctx, db, table, database.Index{Fields: []string{"n"}}); err != nil {
		t.Fatal(err)
	}
	rows := make([]*row, records)
	for i := range rows {
		rows[i] = &row{N: int64(i)}
	}
	if _, err := db.Insert(ctx, table, rows); err != nil {
		t.Fatal(err)
	}
	n, err := db.Update(ctx, table, database.C{{Key: "n", Value: 0, C: database.Gte}},
		database.D{{Key: "n", Value: database.Inc(records)}, {Key: "score", Value: database.Inc(0.5)}})
	if err != nil || n != records {
		t.Fatalf("Update = %d, %v; want %d", n, err, records)
	}
	rows = nil
	if err := db.Find(ctx, table, nil, []string{"n"}, 0, &rows); err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		if r.N != int64(records+i) || r.Score == nil || *r.Score != 0.5 {
			t.Fatalf("record %d = %+v, want it changed once", i, r)
		}
	}
	_, _ = db.Delete(context.Background(), table, nil)
}

// The views of GetDatabase have counters of their own under the same key.
// (The contract of the counters is in the conformance suite.)
func TestCounterProjects(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	ctx := t.Context()
	db, err := database.New(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	const table = "dbtest_project_counters"
	// Also runs as cleanup, when t.Context() is already cancelled.
	clean := func() {
		_, _ = db.Delete(context.Background(), table, database.C{{Key: "key", Value: "", C: database.Ne}})
	}
	clean()
	t.Cleanup(func() {
		clean()
		_ = db.Close(context.Background())
	})
	if err := database.EnsureIndexes(ctx, db, table, database.Index{Fields: []string{"project", "key"}, Unique: true}); err != nil {
		t.Fatal(err)
	}
	a, _ := db.GetDatabase(ctx, "tenant-a")
	b, _ := db.GetDatabase(ctx, "tenant-b")
	for _, step := range []struct {
		view  database.Database
		delta int64
	}{{a, 1}, {b, 10}, {a, 1}, {b, -4}, {a, 1}, {a, -3}, {a, 2}} {
		if step.delta > 0 {
			err = step.view.IncrCounter(ctx, table, "orders", 1, step.delta)
		} else {
			err = step.view.DecrCounter(ctx, table, "orders", -step.delta)
		}
		if err != nil {
			t.Fatalf("step %+d: %v", step.delta, err)
		}
	}
	for what, tc := range map[string]struct {
		view database.Database
		key  string
		want int64
	}{
		// a: 1, 2, 3, down to 0 (the counter stays), then 2.
		"tenant-a":        {a, "orders", 2},
		"tenant-b":        {b, "orders", 6},
		"a missing key":   {a, "missing", 0},
		"a key of nobody": {b, "missing", 0},
	} {
		if got, err := tc.view.GetCounter(ctx, table, tc.key); err != nil || got != tc.want {
			t.Errorf("%s: counter = %d, %v (want %d)", what, got, err, tc.want)
		}
	}
	if n, err := db.Count(ctx, table, nil); err != nil || n != 2 {
		t.Errorf("documents in the counter collection = %d, %v (want one per project)", n, err)
	}
}
