package database

import (
	"context"
	"fmt"
	"net/url"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	depuri "github.com/ti/common-go/dependencies/uri"
)

// Database the database interface that support mysql and mongodb
// nolint: interfacebloat // more method in database.
type Database interface {
	GetDatabase(ctx context.Context, project string) (Database, error)
	Close(ctx context.Context) error
	// Insert writes each of docs, a pointer to a record or a slice of records, as
	// InsertOne does. It writes all of them or none; a MongoDB without transactions
	// writes those that it can, and a *BulkError names the others. An empty slice is
	// an error. See also [InsertNew] and [Upsert].
	Insert(ctx context.Context, table string, docs any) (count int, err error)
	InsertOne(ctx context.Context, table string, data any) error
	// Update the doc, the value of doc can be [database.D] or any other pointer.
	// A value in a D can be a [Change], which the server works out.
	Update(ctx context.Context, table string, condition C, doc any) (count int, err error)
	// UpdateOne the value of doc can be [database.D] or any other pointer, as for Update.
	UpdateOne(ctx context.Context, table string, condition C, doc any) (count int, err error)
	// Replace writes each of docs, a pointer to a record or a slice of them, over the
	// stored record with the same values in indexKeys, its empty fields too. A record
	// that is not there is not inserted: ReplaceOne does that on MongoDB and the mock.
	// count is how many were there, also when they were the same already.
	Replace(ctx context.Context, table string, indexKeys []string, docs any) (count int, err error)
	// ReplaceOne writes data over the record that condition finds, its empty
	// fields too. When there is none, MongoDB and the mock insert data.
	ReplaceOne(ctx context.Context, table string, condition C, data any) (count int, err error)
	// Delete with condition
	Delete(ctx context.Context, table string, condition C) (count int, err error)
	DeleteOne(ctx context.Context, table string, condition C) (count int, err error)
	// Find the data must be a slice, sortBy, ["age"] means age ASC, ["-age"] means age DESC,
	Find(ctx context.Context, table string, condition C, sortBy []string, limit int, arrayPtr any) error
	FindOne(ctx context.Context, table string, condition C, data any) error
	FindRows(ctx context.Context, table string, condition C, sortBy []string, limit int, oneData any) (Row, error)
	Exist(ctx context.Context, table string, condition C) (bool, error)
	Count(ctx context.Context, table string, condition C) (int64, error)
	IncrCounter(ctx context.Context, counterTable, key string, start, count int64) error
	DecrCounter(ctx context.Context, counterTable, key string, count int64) error
	GetCounter(ctx context.Context, counterTable, key string) (int64, error)
	StartTransaction(ctx context.Context) (Transaction, error)
	WithTransaction(ctx context.Context, tx Transaction) Database
}

// Row is what FindRows has found, one record after the other.
type Row interface {
	// Close ends it. If something has ended it before the last record, a connection
	// that is gone for example, Close returns that error: Next says no more than that
	// no other record comes.
	Close() error
	Decode() (any, error)
	Next() bool
}

// New sql client.
func New(ctx context.Context, uri string) (Database, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, depuri.RedactError(err, uri)
	}
	d := &DB{}
	err = d.Init(ctx, u)
	if err != nil {
		return nil, err
	}
	return d.Database, nil
}

var implements = make(map[string]func(context.Context, *url.URL) (Database, error))

// RegisterImplements register implements.
func RegisterImplements(scheme string, newFN func(context.Context, *url.URL) (Database, error)) {
	implements[scheme] = newFN
}

// DB the db instance
type DB struct {
	Database
}

// Init by uri
func (d *DB) Init(ctx context.Context, u *url.URL) (err error) {
	for k, v := range implements {
		if k == u.Scheme {
			d.Database, err = v(ctx, u)
			if err != nil {
				return
			}
			return nil
		}
	}
	return fmt.Errorf("%s not implement", u.Scheme)
}

// Close the db.
func (d *DB) Close(ctx context.Context) error {
	return d.Database.Close(ctx)
}

// IsNotFound reports whether err means "no matching record". All backends
// (SQL, Mongo, mock) report it as a gRPC NOT_FOUND status, so the error can
// also be returned to clients unchanged.
func IsNotFound(err error) bool {
	return err != nil && status.Code(err) == codes.NotFound
}

// IsAlreadyExists reports whether err means a unique constraint was violated.
func IsAlreadyExists(err error) bool {
	return err != nil && status.Code(err) == codes.AlreadyExists
}
