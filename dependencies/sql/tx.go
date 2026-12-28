package sql

import (
	"context"
	"database/sql"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// StartTransaction begins a transaction. It is a *sql.Tx, for a program that has more to
// say to the server in it than the calls of this package do.
func (s *SQL) StartTransaction(ctx context.Context) (tx database.Transaction, err error) {
	begun, err := s.BeginTx(ctx, nil)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return begun, nil
}

// Commit commits tx, and fails as every other call does, with a code, which a *sql.Tx
// has not: a server can find a conflict as late as that. database.Transact does it.
func (s *SQL) Commit(ctx context.Context, tx database.Transaction) error {
	if err := tx.Commit(); err != nil {
		return s.failure(ctx, err)
	}
	return nil
}

// WithTransaction returns a handle whose reads and writes run inside tx, which
// StartTransaction has begun, or BeginTx with options of its own.
func (s *SQL) WithTransaction(_ context.Context, tx database.Transaction) database.Database {
	c := *s
	c.tx, c.lock = tx.(*sql.Tx), 0
	// See GetDatabase: updateTime= applies to the root handle only.
	c.updateDifferent = false
	return &c
}

// WithLock implements database.Locker.
func (s *SQL) WithLock(lock database.Lock) (database.Database, error) {
	if s.tx == nil {
		return nil, status.Error(codes.FailedPrecondition, "a lock needs a transaction, with which it ends")
	}
	c := *s
	c.lock = lock
	return &c, nil
}

// lockSQL ends a SELECT that returns records. SQLite has no such clause and needs
// none: a transaction has the lock for writing from its beginning (sqliteDSN).
func (s *SQL) lockSQL() string {
	switch {
	case s.lock == 0 || s.scheme == schemeSQLite:
		return ""
	case s.lock == database.SkipLocked:
		return " FOR UPDATE SKIP LOCKED"
	default:
		return " FOR UPDATE"
	}
}
