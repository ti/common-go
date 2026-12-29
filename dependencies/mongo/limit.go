package mongo

import (
	"context"
	"math/rand/v2"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	// defaultTimeout is how long a call may take where the URI does not say it
	// (timeoutMS). The driver has no limit of its own: it waits for an answer as
	// long as the connection looks alive. One to a machine that is gone, or to a
	// server that stands still, looks alive for minutes, or for good.
	defaultTimeout = 30 * time.Second
	// buildTimeout is for indexes: building one takes as long as there are records.
	buildTimeout = time.Hour
	// endTimeout is for what ends something: the commit or the abort of a
	// transaction, and closing a cursor.
	endTimeout = 10 * time.Second
)

// timeoutOf is how long a call may take: as the URI says, where it does. 0 is no limit.
func timeoutOf(opts *options.ClientOptions) time.Duration {
	if opts.Timeout != nil {
		return *opts.Timeout
	}
	return defaultTimeout
}

// limit is the context of one call to the server. It ends when ctx does, and after
// the time that a call may take. The driver leaves timeoutMS out where the context
// has a deadline, however far away: a call of a job that may take an hour would wait
// for all of it.
func (m *Mongo) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	if m.timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, m.timeout)
}

// call is the context of one call within the transaction of this handle, if any.
func (m *Mongo) call(ctx context.Context) (context.Context, context.CancelFunc) {
	return m.limit(m.sessionContext(ctx))
}

// end is the context of what ends something.
func (m *Mongo) end(ctx context.Context) (context.Context, context.CancelFunc) {
	if m.timeout > 0 {
		return context.WithTimeout(ctx, min(m.timeout, endTimeout))
	}
	return context.WithTimeout(ctx, endTimeout)
}

// next goes on to the next record. The server is asked only when those of its last
// answer are read, and that is a call of its own: reading them all may take as long
// as it likes.
func (m *Mongo) next(ctx context.Context, cur *mongo.Cursor) bool {
	if cur.RemainingBatchLength() > 0 {
		return cur.Next(ctx)
	}
	ctx, cancel := m.limit(ctx)
	defer cancel()
	return cur.Next(ctx)
}

// closeCursor closes a cursor. The server hears of it when there was more to read.
func (m *Mongo) closeCursor(ctx context.Context, cur *mongo.Cursor) error {
	ctx, cancel := m.end(ctx)
	defer cancel()
	return cur.Close(ctx)
}

// inTransaction does something in a transaction, and does it again from the
// beginning when another one was in its way, until ctx ends or two minutes are over.
// WithTransaction of the driver does the same, but it commits and aborts in a context
// that never ends.
func (m *Mongo) inTransaction(ctx context.Context, do func(ctx context.Context) error) error {
	const longestWait, longest = 500 * time.Millisecond, 2 * time.Minute
	begun := time.Now()
	for wait := 5 * time.Millisecond; ; wait = min(2*wait, longestWait) {
		err := m.tryTransaction(ctx, do)
		if !isTransientTransactionError(err) || time.Since(begun) > longest {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(rand.N(wait)):
		}
	}
}

func (m *Mongo) tryTransaction(ctx context.Context, do func(ctx context.Context) error) error {
	tx, err := m.begin(ctx)
	if err != nil {
		return err
	}
	if err = do(mongo.NewSessionContext(ctx, tx.session)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.commit()
}
