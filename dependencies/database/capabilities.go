package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Optional capabilities. They are separate interfaces rather than methods of
// Database so that existing implementations keep compiling; the SQL, Mongo
// and mock backends of this module implement all of them, but for Locker, which
// only SQL has. Use the package functions (FindAfter, InsertNew, Upsert, WithLock,
// EnsureIndexes, HealthCheck, Transact), which report codes.Unimplemented for a
// backend without the capability.

// KeysetFinder is implemented by backends that can continue a sorted query
// after a given position ("keyset" or "seek" pagination).
type KeysetFinder interface {
	// FindAfter is Find restricted to the records that come strictly after
	// the position `after` in the order `orderBy`. orderBy uses the Find
	// syntax ("field" ascending, "-field" descending) and must end in a
	// field that makes the order total (a unique id). after holds one value
	// per orderBy field; nil or empty means "from the start".
	FindAfter(ctx context.Context, table string, condition C, orderBy []string, after []any,
		limit int, arrayPtr any) error
}

// Upserter is implemented by backends that can insert a record, or see that it is
// there, in one step.
type Upserter interface {
	// InsertNew is the package function InsertNew.
	InsertNew(ctx context.Context, table string, keys []string, doc any) (inserted bool, err error)
	// Upsert is the package function Upsert.
	Upsert(ctx context.Context, table string, keys []string, doc any, set D) error
}

// Locker is implemented by backends whose transactions can lock records that they
// only read.
type Locker interface {
	// WithLock is the package function WithLock, for the transaction of the handle.
	WithLock(lock Lock) (Database, error)
}

// Lock is how a transaction reads records that nobody else may change meanwhile.
type Lock uint8

const (
	// ForUpdate waits until the other transaction that has locked a record ends,
	// and reads what that one has made of it.
	ForUpdate Lock = iota + 1
	// SkipLocked leaves out the records that another transaction has locked, so
	// that several workers take from one queue without waiting for each other.
	SkipLocked
)

// Indexer is implemented by backends that can create indexes.
type Indexer interface {
	// EnsureIndexes creates the indexes that do not exist yet, on a document
	// store with their collection. It is idempotent and safe to call from
	// several replicas starting at once.
	EnsureIndexes(ctx context.Context, table string, indexes ...Index) error
}

// HealthChecker is implemented by backends that can verify their connection.
type HealthChecker interface {
	HealthCheck(ctx context.Context) error
}

// SystemNamer is implemented by backends to name their engine with the
// OpenTelemetry `db.system.name` value ("postgresql", "mysql", "sqlite",
// "mongodb").
type SystemNamer interface {
	DBSystem() string
}

// Index describes one index for EnsureIndexes.
type Index struct {
	// Fields in index order; a "-" prefix means descending.
	Fields []string
	// Unique makes inserting a second record with the same field values
	// fail with AlreadyExists.
	Unique bool
	// Sparse leaves out the records in which one of the Fields is not stored, so
	// that with Unique any number of them can be without it. An empty field is not
	// stored when its tag has the option omitempty; without that it is a value like
	// others. On SQL it says nothing new: a NULL is never the same as another one.
	Sparse bool
	// Name of the index. Empty derives one from the fields.
	Name string
}

// IndexName returns Name, or a name derived from the table and the fields.
func (i Index) IndexName(table string) string {
	if i.Name != "" {
		return i.Name
	}
	var b strings.Builder
	b.WriteString("idx_" + table)
	for _, f := range i.Fields {
		b.WriteString("_" + strings.TrimPrefix(f, "-"))
	}
	if i.Unique {
		b.WriteString("_uniq")
	}
	return b.String()
}

// Unwrap returns the backend behind a *DB dependency wrapper, or db itself.
func Unwrap(db Database) Database {
	for {
		w, ok := db.(*DB)
		if !ok || w == nil || w.Database == nil {
			return db
		}
		db = w.Database
	}
}

// FindAfter runs a keyset query; see KeysetFinder.
func FindAfter(ctx context.Context, db Database, table string, condition C, orderBy []string,
	after []any, limit int, arrayPtr any,
) error {
	f, ok := Unwrap(db).(KeysetFinder)
	if !ok {
		return unimplemented("FindAfter", db)
	}
	return f.FindAfter(ctx, table, condition, orderBy, after, limit, arrayPtr)
}

// InsertNew inserts doc as InsertOne does, unless a record has the same values in
// the fields keys: then nothing happens, and inserted is false. Of several callers
// at once one inserts. It does not end a transaction on PostgreSQL, as the
// AlreadyExists of InsertOne does.
//
//	first, err := database.InsertNew(ctx, db, "members", []string{"group_id", "user_id"}, member)
//
// The table needs a unique index on exactly these fields, in any order, and doc a
// value in each of them, which may be 0 or an empty text. Another unique index that
// refuses doc is AlreadyExists.
func InsertNew(ctx context.Context, db Database, table string, keys []string, doc any) (inserted bool, err error) {
	u, ok := Unwrap(db).(Upserter)
	if !ok {
		return false, unimplemented("InsertNew", db)
	}
	return u.InsertNew(ctx, table, keys, doc)
}

// Upsert inserts doc, or applies set, as UpdateOne does, to the record that has the
// same values in the fields keys. A Change in set counts from the value that is
// stored, never from the one in doc, so of several callers at once each one counts:
//
//	err := database.Upsert(ctx, db, "visits", []string{"page", "day"}, &Visit{Page: page, Day: day, Count: 1},
//		database.D{{Key: "count", Value: database.Inc(1)}})
//
// For the index and the values see InsertNew.
func Upsert(ctx context.Context, db Database, table string, keys []string, doc any, set D) error {
	u, ok := Unwrap(db).(Upserter)
	if !ok {
		return unimplemented("Upsert", db)
	}
	return u.Upsert(ctx, table, keys, doc, set)
}

// WithLock returns a handle of the transaction tx whose reads lock the records they
// return until the transaction ends: Find, FindOne, FindAfter, FindRows and the page
// and stream queries, and with them Get and List of a Repo. Others can read these
// records, but not change, delete or lock them. Count and Exist lock nothing.
//
//	err := database.Transact(ctx, db, func(ctx context.Context, tx database.Database) error {
//		queue, err := database.WithLock(tx, database.SkipLocked)
//		if err != nil {
//			return err
//		}
//		var jobs []*Job
//		if err := queue.Find(ctx, "jobs", open, []string{"create_time"}, 10, &jobs); err != nil {
//			return err
//		}
//		...
//	})
//
// Outside of a transaction it is FailedPrecondition: the lock would be gone at once.
// MySQL locks every record that it looks at, so a queue needs an index on the fields
// of its conditions and then of its order. Without it one worker locks them all.
// On SQLite there is nothing to lock, since a transaction that may write is alone.
// A transaction of MongoDB locks what it writes and nothing that it only reads, so
// there it is Unimplemented, and so it is in the mock.
func WithLock(tx Database, lock Lock) (Database, error) {
	l, ok := Unwrap(tx).(Locker)
	if !ok {
		return nil, unimplemented("WithLock", tx)
	}
	if lock != ForUpdate && lock != SkipLocked {
		return nil, status.Errorf(codes.InvalidArgument, "%d is no lock: want ForUpdate or SkipLocked", lock)
	}
	return l.WithLock(lock)
}

// EnsureIndexes creates missing indexes; see Indexer. Call it at startup for
// document stores (MongoDB, the mock). For SQL prefer migrations
// (dependencies/sql/migrate); EnsureIndexes works there too but the table
// must already exist.
func EnsureIndexes(ctx context.Context, db Database, table string, indexes ...Index) error {
	i, ok := Unwrap(db).(Indexer)
	if !ok {
		return unimplemented("EnsureIndexes", db)
	}
	return i.EnsureIndexes(ctx, table, indexes...)
}

// healthCheckTimeout bounds one readiness probe of the database.
const healthCheckTimeout = 3 * time.Second

// HealthCheck returns a readiness check for db. Its type matches
// grpcmux.HealthChecker:
//
//	gs.AddHealthChecker(database.HealthCheck(db))
//
// The check pings the engine with a short timeout. A backend without the
// HealthChecker capability is always reported healthy.
func HealthCheck(db Database) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		h, ok := Unwrap(db).(HealthChecker)
		if !ok {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, healthCheckTimeout)
		defer cancel()
		if err := h.HealthCheck(ctx); err != nil {
			return fmt.Errorf("database: %w", err)
		}
		return nil
	}
}

// SystemName returns the OpenTelemetry `db.system.name` of db, or "unknown".
func SystemName(db Database) string {
	if n, ok := Unwrap(db).(SystemNamer); ok {
		return n.DBSystem()
	}
	return "unknown"
}

// Transact runs fn inside a transaction. It commits when fn returns nil and
// rolls back when fn returns an error or panics. tx is the handle whose
// operations belong to the transaction; ctx is passed through unchanged.
//
// Transactions need engine support: MySQL/PostgreSQL/SQLite always, MongoDB only on
// a replica set or mongos. An engine may abort a transaction that conflicts
// with another one; that is reported as a conflict (IsConflict) and fn may be
// run again by the caller.
func Transact(ctx context.Context, db Database, fn func(ctx context.Context, tx Database) error) (err error) {
	db = Unwrap(db)
	tx, err := db.StartTransaction(ctx)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			// fn panicked: roll back and let the panic continue.
			_ = tx.Rollback()
		}
	}()
	err = fn(ctx, db.WithTransaction(ctx, tx))
	done = true
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("%w (rollback: %s)", err, rbErr.Error())
		}
		return err
	}
	if c, ok := db.(committer); ok {
		return c.Commit(ctx, tx)
	}
	return tx.Commit()
}

// committer is implemented by a backend whose Transaction is the one of its driver, and
// has no code for what goes wrong.
type committer interface {
	Commit(ctx context.Context, tx Transaction) error
}

func unimplemented(what string, db Database) error {
	return status.Errorf(codes.Unimplemented, "%s is not implemented by %T", what, Unwrap(db))
}
