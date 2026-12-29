package mongo

import (
	"context"
	"errors"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// update is the document of an Update or UpdateOne, taken apart: the values it
// sets, and the changes that the server works out with $addToSet, $pull and $inc.
//
// To these operators a field that is not there is an empty list, or 0, but one
// that is null is an error, and null is what a record has for no value: for a nil
// pointer, or a list that Repo.Replace has emptied. There what comes out is known,
// and it is set. The filter says which fields are null and which are not, so this
// is one step as well: where another writer was faster, it finds no record.
type update struct {
	set     bson.D
	pull    bson.D     // what the keys "-list[*].field" remove
	changes database.D // the value of each is a database.Change
}

func (m *Mongo) newUpdate(data any) (*update, error) {
	if err := database.CheckUpdate(data); err != nil {
		return nil, err
	}
	var fields database.D
	switch doc := data.(type) {
	case database.D:
		fields = doc
	case map[string]any:
		for key, value := range doc {
			fields = append(fields, database.E{Key: key, Value: value})
		}
	default:
		set, err := m.transformData(data, true)
		if err != nil {
			return nil, err
		}
		return &update{set: set.(bson.D)}, nil
	}
	u, values := &update{}, make(database.D, 0, len(fields))
	for _, e := range fields {
		if _, ok := e.Value.(database.Change); ok {
			u.changes = append(u.changes, e)
		} else if key, ok := strings.CutPrefix(e.Key, "-"); !ok {
			values = append(values, e)
		} else if list, field, ok := strings.Cut(key, "[*]."); ok && field != "" {
			u.pull = append(u.pull, bson.E{Key: list, Value: bson.D{{Key: field, Value: e.Value}}})
		} else {
			return nil, status.Errorf(codes.InvalidArgument, "update key %q: want -list[*].field", e.Key)
		}
	}
	u.set = convertDocs(values)
	return u, nil
}

// document is the update of a record in which exactly these fields are null.
func (u *update) document(null []string) bson.D {
	if len(u.changes) == 0 && len(u.pull) == 0 {
		return bson.D{{Key: "$set", Value: u.set}}
	}
	set, add, pull, inc := slices.Clone(u.set), bson.D{}, slices.Clone(u.pull), bson.D{}
	for _, e := range u.changes {
		change, empty := e.Value.(database.Change), slices.Contains(null, e.Key)
		operand := change.Operand()
		switch op := change.Op(); {
		case op == database.OpAddToSet && empty:
			set = append(set, bson.E{Key: e.Key, Value: bson.A{operand}})
		case op == database.OpAddToSet:
			add = append(add, bson.E{Key: e.Key, Value: operand})
		case op == database.OpPull && empty:
			set = append(set, bson.E{Key: e.Key, Value: bson.A{}})
		case op == database.OpPull:
			pull = append(pull, bson.E{Key: e.Key, Value: operand})
		case empty:
			set = append(set, bson.E{Key: e.Key, Value: operand})
		default:
			inc = append(inc, bson.E{Key: e.Key, Value: operand})
		}
	}
	doc := bson.D{}
	for _, part := range []struct {
		operator string
		fields   bson.D
	}{{"$set", set}, {"$addToSet", add}, {"$pull", pull}, {"$inc", inc}} {
		if len(part.fields) > 0 {
			doc = append(doc, bson.E{Key: part.operator, Value: part.fields})
		}
	}
	return doc
}

// isNull holds for a record in which the field is null. $type also looks at the
// members of a list, and one of them can be null.
func isNull(field string) bson.D {
	return bson.D{{Key: field, Value: bson.D{
		{Key: "$type", Value: int32(bson.TypeNull)},
		{Key: "$not", Value: bson.D{{Key: "$type", Value: int32(bson.TypeArray)}}},
	}}}
}

func and(filters ...bson.D) bson.D {
	all := make(bson.A, len(filters))
	for i, f := range filters {
		if all[i] = f; f == nil {
			all[i] = bson.D{} // null is no part of $and
		}
	}
	return bson.D{{Key: "$and", Value: all}}
}

// errOvertaken: in one of its fields the record had a value, and then none, or
// the other way round, each time the update came.
var errOvertaken = errors.New("other writers were faster each time")

// updateOne changes the first record that filter finds. It looks at the record
// only when a field that changes is null.
func (m *Mongo) updateOne(ctx context.Context, table string, filter bson.D, u *update) (*mongo.UpdateResult, error) {
	col := m.Collection(table)
	if len(u.changes) == 0 {
		return col.UpdateOne(ctx, filter, u.document(nil))
	}
	var null []string
	for range 10 {
		where := []bson.D{filter}
		for _, e := range u.changes {
			if slices.Contains(null, e.Key) {
				where = append(where, isNull(e.Key))
			} else {
				where = append(where, bson.D{{Key: "$nor", Value: bson.A{isNull(e.Key)}}})
			}
		}
		ret, err := col.UpdateOne(ctx, and(where...), u.document(null))
		if err != nil || ret.MatchedCount > 0 {
			return ret, err
		}
		record, err := m.primary(table).FindOne(ctx, and(filter)).Raw()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ret, nil
		}
		if err != nil {
			return nil, err
		}
		null = nil
		for _, e := range u.changes {
			if value, err := record.LookupErr(strings.Split(e.Key, ".")...); err == nil && value.Type == bson.TypeNull {
				null = append(null, e.Key)
			}
		}
	}
	return nil, errOvertaken
}

// primary reads a collection where it is written: a secondary can be behind.
func (m *Mongo) primary(table string) *mongo.Collection {
	return m.Database(m.defaultDatabase).Collection(table, options.Collection().SetReadPreference(readpref.Primary()))
}

// updateMany changes every record that filter finds, and returns how many are
// not what they were. A null in one of them would end the statement half-way, so
// the records are changed one by one then. They come in the order of _id, which
// stays the same: in the order of a field that changes one could come twice.
func (m *Mongo) updateMany(ctx context.Context, table string, filter bson.D, u *update) (modified int64, err error) {
	col, id := m.Collection(table), bson.D{{Key: "_id", Value: 1}}
	asking, cancel := m.limit(ctx)
	defer cancel()
	if len(u.changes) > 0 {
		null := make(bson.A, len(u.changes))
		for i, e := range u.changes {
			null[i] = isNull(e.Key)
		}
		some := and(filter, bson.D{{Key: "$or", Value: null}})
		err = col.FindOne(asking, some, options.FindOne().SetProjection(id)).Err()
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return 0, err
		}
	}
	if len(u.changes) == 0 || err != nil {
		ret, err := col.UpdateMany(asking, filter, u.document(nil))
		if err != nil {
			return 0, err
		}
		return ret.ModifiedCount, nil
	}
	records, err := col.Find(asking, and(filter), options.Find().SetProjection(id).SetSort(id))
	if err != nil {
		return 0, err
	}
	defer func() { _ = m.closeCursor(ctx, records) }()
	for m.next(ctx, records) {
		this := bson.D{{Key: "_id", Value: records.Current.Lookup("_id")}}
		changed, err := m.updateThis(ctx, table, and(filter, this), u)
		if err != nil {
			return 0, err
		}
		modified += changed
	}
	return modified, records.Err()
}

// updateThis changes one of many records. There can be any number of them, so each
// has the time that a call may take.
func (m *Mongo) updateThis(ctx context.Context, table string, filter bson.D, u *update) (changed int64, err error) {
	ctx, cancel := m.limit(ctx)
	defer cancel()
	ret, err := m.updateOne(ctx, table, filter, u)
	if err != nil {
		return 0, err
	}
	return ret.ModifiedCount, nil
}
