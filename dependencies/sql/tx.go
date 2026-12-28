package sql

import (
	"context"
	"database/sql"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// StartTransaction with database transaction
func (s *SQL) StartTransaction(ctx context.Context) (tx database.Transaction, err error) {
	dbTx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return dbTx, err
}

// WithTransaction returns a handle whose reads and writes run inside tx.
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
