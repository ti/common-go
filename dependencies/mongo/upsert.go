package mongo

import (
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// InsertNew implements database.Upserter.
func (m *Mongo) InsertNew(ctx context.Context, table string, keys []string, doc any) (inserted bool, err error) {
	filter, rest, err := m.keyedRecord(table, keys, doc)
	if err != nil {
		return false, err
	}
	ctx, cancel := m.call(ctx)
	defer cancel()
	return m.insertUnlessThere(ctx, table, filter, rest)
}

// Upsert implements database.Upserter. MongoDB has no statement that either inserts
// a record or changes another one, so these are two: each does all or nothing, and
// only one of them does something. When another caller inserts or removes the record
// between them, both find nothing to do, and it starts again.
func (m *Mongo) Upsert(ctx context.Context, table string, keys []string, doc any, set database.D) error {
	if len(set) == 0 {
		return status.Errorf(codes.InvalidArgument, "upsert %s: nothing to set, use InsertNew", table)
	}
	u, err := m.newUpdate(set)
	if err != nil {
		return err
	}
	filter, rest, err := m.keyedRecord(table, keys, doc)
	if err != nil {
		return err
	}
	ctx, cancel := m.call(ctx)
	defer cancel()
	for range 10 {
		ret, err := m.updateOne(ctx, table, filter, u)
		if err != nil {
			return convertToStatusError(table, err)
		}
		if ret.MatchedCount > 0 {
			return nil
		}
		if inserted, err := m.insertUnlessThere(ctx, table, filter, rest); err != nil || inserted {
			return err
		}
	}
	return convertToStatusError(table, errOvertaken)
}

// keyedRecord is the filter for the record with the same keys as doc, and what else
// doc has: what the filter names becomes a part of a record that is inserted.
func (m *Mongo) keyedRecord(table string, keys []string, doc any) (filter, rest bson.D, err error) {
	if len(keys) == 0 {
		return nil, nil, status.Errorf(codes.InvalidArgument, "%s: no keys", table)
	}
	filter, rest, err = m.getFilterByIndexKeys(table, keys, doc)
	if err != nil {
		return nil, nil, err
	}
	rest = slices.DeleteFunc(rest, func(e bson.E) bool {
		return slices.ContainsFunc(filter, func(key bson.E) bool { return key.Key == e.Key })
	})
	if len(rest) == 0 {
		rest = filter[:1] // an operator without a field is an error before MongoDB 5
	}
	return filter, rest, nil
}

// insertUnlessThere is one step also for the server. It does not try to insert what
// is there, which would end a transaction.
func (m *Mongo) insertUnlessThere(ctx context.Context, table string, filter, rest bson.D) (inserted bool, err error) {
	col := m.Collection(table)
	ret, err := col.UpdateOne(ctx, filter, bson.D{{Key: "$setOnInsert", Value: rest}}, options.UpdateOne().SetUpsert(true))
	if IsConflictError(err) && m.session == nil {
		// Of two callers at once the slower one can be told that the keys are taken,
		// or it is another unique index that refuses the record.
		there, errCount := m.primary(table).CountDocuments(ctx, filter, options.Count().SetLimit(1))
		if errCount == nil && there > 0 {
			return false, nil
		}
	}
	if err != nil {
		return false, convertToStatusError(table, err)
	}
	return ret.UpsertedCount > 0, nil
}
