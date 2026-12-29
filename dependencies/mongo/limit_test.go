package mongo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// way leads to the server of the tests, until it falls silent: what is said then
// reaches nobody, and nobody is told. So it is with a machine that is gone.
type way struct {
	server string
	silent atomic.Bool
	upTo   atomic.Value // a string: it falls silent when something with this in it is said
	open   atomic.Int64 // so many connections of the driver
}

// layWay lays a way to the server, and returns the URI that takes it.
func layWay(t *testing.T) (w *way, uri string) {
	t.Helper()
	if uri = os.Getenv("TEST_MONGODB_URI"); uri == "" {
		t.Skip("TEST_MONGODB_URI is not set")
	}
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(u.Host, ",") {
		t.Skip("the way leads to one server")
	}
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	w = &way{server: u.Host}
	go w.accept(listener)
	query := u.Query()
	query.Set("directConnection", "true") // else the driver goes on to the address that the server says
	query.Del("timeoutMS")                // the driver has a limit of its own then
	u.Host, u.RawQuery = listener.Addr().String(), query.Encode()
	return w, u.String()
}

// openThrough opens the server through a way of its own.
func openThrough(t *testing.T) (*Mongo, *way) {
	t.Helper()
	w, uri := layWay(t)
	m, err := New(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = m.Close(ctx)
	})
	if m.timeout != defaultTimeout {
		t.Fatalf("a call may take %v where the URI does not say it, want %v", m.timeout, defaultTimeout)
	}
	return m, w
}

// fallsSilent: nothing arrives from now on, and a call may take a moment only.
func (w *way) fallsSilent(m *Mongo) {
	m.timeout = 300 * time.Millisecond
	w.silent.Store(true)
}

func (w *way) accept(listener net.Listener) {
	for {
		near, err := listener.Accept()
		if err != nil {
			return
		}
		far, err := new(net.Dialer).DialContext(context.Background(), "tcp", w.server)
		if err != nil {
			_ = near.Close()
			continue
		}
		w.open.Add(1)
		go func() {
			defer w.open.Add(-1)
			w.carry(far, near)
		}()
		go w.carry(near, far)
	}
}

func (w *way) carry(to, from net.Conn) {
	defer func() { _ = to.Close() }()
	some := make([]byte, 32<<10)
	for {
		n, err := from.Read(some)
		if err != nil {
			return
		}
		if word, _ := w.upTo.Load().(string); word != "" && bytes.Contains(some[:n], []byte(word)) {
			w.silent.Store(true)
		}
		if w.silent.Load() {
			continue
		}
		if _, err := to.Write(some[:n]); err != nil {
			return
		}
	}
}

// within runs a call, and fails when it is not back soon. It returns what the call said.
func within(t *testing.T, limit time.Duration, call func() error) error {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- call() }()
	select {
	case err := <-ended:
		return err
	case <-time.After(limit):
		t.Fatalf("it waits still, after %s", limit)
		return nil
	}
}

type limited struct {
	ID   string  `json:"id"`
	N    int64   `json:"n"`
	Note *string `json:"note"`
}

// The server is gone, and the connection says nothing of it. No call waits longer than
// one may take: not in a context without an end, and not in one that ends in an hour.
func TestNoCallWaitsForGood(t *testing.T) {
	const table, counters = "dbtest_limits", "dbtest_limit_counters"
	id := database.C{{Key: "id", Value: "a"}}
	calls := map[string]func(ctx context.Context, db *Mongo) error{
		"InsertOne": func(ctx context.Context, db *Mongo) error { return db.InsertOne(ctx, table, &limited{ID: "b"}) },
		"Insert": func(ctx context.Context, db *Mongo) error {
			return second(db.Insert(ctx, table, []*limited{{ID: "b"}, {ID: "c"}}))
		},
		"Update": func(ctx context.Context, db *Mongo) error {
			return second(db.Update(ctx, table, id, database.D{{Key: "n", Value: 1}}))
		},
		"Update in one step": func(ctx context.Context, db *Mongo) error {
			return second(db.Update(ctx, table, id, database.D{{Key: "n", Value: database.Inc(1)}}))
		},
		"UpdateOne": func(ctx context.Context, db *Mongo) error {
			return second(db.UpdateOne(ctx, table, id, database.D{{Key: "n", Value: 1}}))
		},
		"ReplaceOne": func(ctx context.Context, db *Mongo) error {
			return second(db.ReplaceOne(ctx, table, id, &limited{ID: "a"}))
		},
		"Replace": func(ctx context.Context, db *Mongo) error {
			return second(db.Replace(ctx, table, []string{"id"}, &limited{ID: "a"}))
		},
		"Replace, several": func(ctx context.Context, db *Mongo) error {
			return second(db.Replace(ctx, table, []string{"id"}, []*limited{{ID: "a"}, {ID: "b"}}))
		},
		"Delete":    func(ctx context.Context, db *Mongo) error { return second(db.Delete(ctx, table, id)) },
		"DeleteOne": func(ctx context.Context, db *Mongo) error { return second(db.DeleteOne(ctx, table, id)) },
		"FindOne":   func(ctx context.Context, db *Mongo) error { return db.FindOne(ctx, table, id, &limited{}) },
		"Find": func(ctx context.Context, db *Mongo) error {
			var all []*limited
			return db.Find(ctx, table, id, nil, 0, &all)
		},
		"FindAfter": func(ctx context.Context, db *Mongo) error {
			var all []*limited
			return db.FindAfter(ctx, table, nil, []string{"id"}, []any{"a"}, 1, &all)
		},
		"FindRows": func(ctx context.Context, db *Mongo) error {
			return second(db.FindRows(ctx, table, id, nil, 0, &limited{}))
		},
		"PageQuery": func(ctx context.Context, db *Mongo) error {
			return second(PageQuery[limited](ctx, db, table, &database.PageQueryRequest{Limit: 1}))
		},
		"PageQuery, one by one": func(ctx context.Context, db *Mongo) error {
			return second(PageQuery[limited](ctx, db, table, &database.PageQueryRequest{Limit: 1, NoCount: true, Select: []string{"$id"}}))
		},
		"StreamQuery": func(ctx context.Context, db *Mongo) error {
			return second(StreamQuery[limited](ctx, db, table, &database.StreamQueryRequest{Limit: 1}))
		},
		"Exist":       func(ctx context.Context, db *Mongo) error { return second(db.Exist(ctx, table, id)) },
		"Count":       func(ctx context.Context, db *Mongo) error { return second(db.Count(ctx, table, id)) },
		"IncrCounter": func(ctx context.Context, db *Mongo) error { return db.IncrCounter(ctx, counters, "a", 1, 1) },
		"DecrCounter": func(ctx context.Context, db *Mongo) error { return db.DecrCounter(ctx, counters, "a", 1) },
		"GetCounter":  func(ctx context.Context, db *Mongo) error { return second(db.GetCounter(ctx, counters, "a")) },
		"InsertNew": func(ctx context.Context, db *Mongo) error {
			return second(db.InsertNew(ctx, table, []string{"id"}, &limited{ID: "b"}))
		},
		"Upsert": func(ctx context.Context, db *Mongo) error {
			return db.Upsert(ctx, table, []string{"id"}, &limited{ID: "b"}, database.D{{Key: "n", Value: 1}})
		},
		"HealthCheck": func(ctx context.Context, db *Mongo) error { return db.HealthCheck(ctx) },
		"a call in a transaction": func(ctx context.Context, db *Mongo) error {
			return database.Transact(ctx, db, func(ctx context.Context, tx database.Database) error {
				return tx.InsertOne(ctx, table, &limited{ID: "b"})
			})
		},
		"a call in a project": func(ctx context.Context, db *Mongo) error {
			project, err := db.GetDatabase(ctx, "p")
			if err != nil {
				return err
			}
			return project.InsertOne(ctx, table, &limited{ID: "b"})
		},
	}
	hour, cancel := context.WithTimeout(context.Background(), time.Hour)
	t.Cleanup(cancel)
	for name, call := range calls {
		for end, ctx := range map[string]context.Context{"no end": context.Background(), "an hour": hour} {
			t.Run(name+", "+end, func(t *testing.T) {
				t.Parallel()
				m, w := openThrough(t)
				if _, err := m.Count(t.Context(), table, nil); err != nil { // there is a connection that has worked
					t.Fatal(err)
				}
				w.fallsSilent(m)
				err := within(t, 5*time.Second, func() error { return call(ctx, m) })
				if status.Code(err) != codes.DeadlineExceeded && !mongo.IsTimeout(err) {
					t.Errorf("it says %v, want DeadlineExceeded", err)
				}
			})
		}
	}
}

func second[T any](_ T, err error) error { return err }

// The first question is whether the server is there. It answers whoever comes, and that
// not. What was opened for the question is closed.
func TestInitHasALimit(t *testing.T) {
	w, uri := layWay(t)
	w.upTo.Store("\x10ping\x00")
	hour, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	err := within(t, 5*time.Second, func() error { return second(New(hour, uri+"&timeoutMS=300")) })
	if err == nil || !w.silent.Load() {
		t.Errorf("it says %v, want an error; it was asked: %v", err, w.silent.Load())
	}
	for begun := time.Now(); w.open.Load() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(begun) > 5*time.Second {
			t.Fatalf("%d connections are open still", w.open.Load())
		}
	}
}

// A transaction is ended, and the server is gone.
func TestTheEndOfATransactionHasALimit(t *testing.T) {
	if os.Getenv("TEST_MONGODB_STANDALONE") != "" {
		t.Skip("needs a replica set")
	}
	const table = "dbtest_limit_end"
	for name, end := range map[string]func(tx database.Transaction) error{
		"Commit": database.Transaction.Commit, "Rollback": database.Transaction.Rollback,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, w := openThrough(t)
			// The server does not hear of the end, so it keeps the record for a minute:
			// the next run needs another one.
			one := &limited{ID: name + time.Now().Format(time.RFC3339Nano)}
			if err := m.InsertOne(t.Context(), table, one); err != nil {
				t.Fatal(err)
			}
			tx, err := m.StartTransaction(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.WithTransaction(t.Context(), tx).UpdateOne(t.Context(), table, database.C{{Key: "id", Value: one.ID}}, database.D{{Key: "n", Value: 7}}); err != nil {
				t.Fatal(err)
			}
			w.fallsSilent(m)
			_ = within(t, 5*time.Second, func() error { return end(tx) }) // an abort says nothing of it: the server ends it by itself
		})
	}
}

// Reading many records may take longer than a call: each time that the server is
// asked for more has a limit of its own.
func TestReadingMayTakeLonger(t *testing.T) {
	const table, records = "dbtest_limit_rows", 350 // the server sends 101 of them first
	m, w := openThrough(t)
	_, _ = m.Delete(t.Context(), table, nil)
	rows := make([]*limited, records)
	for i := range rows {
		rows[i] = &limited{ID: fmt.Sprint(i), N: int64(i)}
	}
	if n, err := m.Insert(t.Context(), table, rows); err != nil || n != records {
		t.Fatalf("Insert = %d, %v", n, err)
	}
	hour, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	read := func(at int, then func()) (n int, err error) {
		found, err := m.FindRows(hour, table, nil, []string{"n"}, 0, &limited{})
		if err != nil {
			t.Fatal(err)
		}
		for found.Next() {
			if n++; n == at {
				then()
			}
		}
		return n, found.Close()
	}
	m.timeout = time.Second
	if n, err := read(50, func() { time.Sleep(3 * m.timeout / 2) }); err != nil || n != records {
		t.Errorf("%d records, %v; want all of them, however long it takes", n, err)
	}
	var n int
	err := within(t, 5*time.Second, func() (err error) {
		n, err = read(50, func() { w.fallsSilent(m) })
		return err
	})
	if status.Code(err) != codes.DeadlineExceeded || n >= records {
		t.Errorf("%d records, and then %v, want DeadlineExceeded", n, err)
	}
}

// Where a field that the server works out is empty in some of the records, Update changes
// one after the other, and each of them is a call.
func TestUpdateOneByOneHasALimit(t *testing.T) {
	const table = "dbtest_limit_each"
	m, w := openThrough(t)
	_, _ = m.Delete(t.Context(), table, nil)
	for range 3 {
		if _, err := m.Collection(table).InsertOne(t.Context(), bson.M{"id": "a", "n": nil}); err != nil {
			t.Fatal(err)
		}
	}
	m.timeout = 300 * time.Millisecond
	w.upTo.Store("\x02update\x00") // the command that changes the first one
	err := within(t, 5*time.Second, func() error {
		return second(m.Update(context.Background(), table, database.C{{Key: "id", Value: "a"}}, database.D{{Key: "n", Value: database.Inc(1)}}))
	})
	if !w.silent.Load() || status.Code(err) != codes.DeadlineExceeded {
		t.Errorf("it says %v, want DeadlineExceeded; it got as far as the first one: %v", err, w.silent.Load())
	}
}

// An index is not given up because building it takes longer than a call. The server
// takes such a one back, and would do so each time.
func TestAnIndexMayTakeLonger(t *testing.T) {
	const table, records, atOnce = "dbtest_limit_index", 200_000, 20_000
	m := connect(t, table)
	if err := m.Collection(table).Drop(t.Context()); err != nil { // else it has the indexes of the last run
		t.Fatal(err)
	}
	rows := make([]*limited, atOnce)
	for at := 0; at < records; at += atOnce {
		for i := range rows {
			rows[i] = &limited{ID: fmt.Sprintf("%x", (at+i)*7919%records), N: int64(i)}
		}
		if _, err := m.Insert(t.Context(), table, rows); err != nil {
			t.Fatal(err)
		}
	}
	const moment = 40 * time.Millisecond
	m.timeout = moment
	err := m.EnsureIndexes(context.Background(), table, database.Index{Fields: []string{"id"}})
	m.timeout = defaultTimeout
	if err != nil {
		t.Errorf("EnsureIndexes: %v", err)
	}
	// So it is where the driver has the limit: timeoutMS in the URI.
	client, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("TEST_MONGODB_URI")).SetTimeout(moment))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	same := client.Database(m.Collection(table).Database().Name()).Collection(table)
	if err := EnsureIndex(context.Background(), same, &Index{Field: "id,n"}); err != nil {
		t.Errorf("EnsureIndex: %v", err)
	}
}

// Several records are one transaction. When another one is in its way it waits for how
// that ends, and does not say that somebody was quicker.
func TestInsertWaitsForAnotherTransaction(t *testing.T) {
	if os.Getenv("TEST_MONGODB_STANDALONE") != "" {
		t.Skip("needs a replica set")
	}
	const table = "dbtest_limit_insert"
	m := connect(t, table)
	if err := m.EnsureIndexes(t.Context(), table, database.Index{Fields: []string{"id"}, Unique: true}); err != nil {
		t.Fatal(err)
	}
	tx, err := m.StartTransaction(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.WithTransaction(t.Context(), tx).InsertOne(t.Context(), table, &limited{ID: "a"}); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	time.AfterFunc(300*time.Millisecond, func() { ended <- tx.Commit() })
	_, err = m.Insert(t.Context(), table, []*limited{{ID: "b"}, {ID: "a"}})
	if errCommit := <-ended; errCommit != nil {
		t.Fatal(errCommit)
	}
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("Insert = %v, want AlreadyExists", err)
	}
	if n, err := m.Count(t.Context(), table, nil); err != nil || n != 1 {
		t.Errorf("%d records, %v; want the one of the other transaction", n, err)
	}
}

// The URI says that a call has no limit, and the context has no end. Each try meets
// another transaction, or no server, and that ends too.
func TestInsertIsNotTriedForGood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1/?loadBalanced=true")) // it asks for no server by itself
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = client.Disconnect(context.Background()) }()
		begun, tries := time.Now(), 0
		err = (&Mongo{Client: client}).inTransaction(context.Background(), func(context.Context) error {
			tries++
			return mongo.CommandError{Labels: []string{"TransientTransactionError"}}
		})
		if took := time.Since(begun); !isTransientTransactionError(err) || tries < 100 || took < time.Minute || took > 3*time.Minute {
			t.Errorf("%v after %v and %d tries, want what was in its way after two minutes", err, took, tries)
		}
	})
}

func TestTimeoutOfTheURI(t *testing.T) {
	for query, want := range map[string]time.Duration{"": 30 * time.Second, "?timeoutMS=5000": 5 * time.Second, "?timeoutMS=0": 0} {
		if got := timeoutOf(options.Client().ApplyURI("mongodb://localhost:27017/app" + query)); got != want {
			t.Errorf("%q: a call may take %v, want %v", query, got, want)
		}
	}
	m := &Mongo{}
	ctx, cancel := m.limit(t.Context())
	defer cancel()
	if _, ends := ctx.Deadline(); ends {
		t.Error("a call without a limit has one")
	}
	if ctx, cancel = m.end(t.Context()); ctx.Err() != nil {
		t.Error(errors.New("the end of something has no time"))
	}
	defer cancel()
	if at, ends := ctx.Deadline(); !ends || time.Until(at) > endTimeout {
		t.Errorf("the end of something may take until %v", at)
	}
}
