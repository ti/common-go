package mongo

import (
	"context"
	"encoding/base64"
	"reflect"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// StreamQuery query the documents
func StreamQuery[T any](ctx context.Context, mgo *Mongo, table string,
	in *database.StreamQueryRequest,
) (out *database.StreamResponse[T], err error) {
	ctx = mgo.sessionContext(ctx)
	asking, cancel := mgo.limit(ctx)
	defer cancel()
	col := mgo.Collection(table)
	out = &database.StreamResponse[T]{}
	var limit int64
	var filter bson.D
	out.Total, limit, filter, err = parseQuery(asking, col, mgo.project, in.Filters, int64(in.Limit), in.NoCount)
	if err != nil {
		return nil, err
	}
	if !in.NoCount && out.Total == 0 {
		return
	}
	opts := options.Find().SetLimit(limit)
	parseSelect(opts, in.Select)
	var sort bson.D
	sortKey := strings.ToLower(in.PageField)
	if sortKey == "" {
		sortKey = "_id"
	}
	if !in.Ascending {
		sort = append(sort, bson.E{
			Key:   sortKey,
			Value: -1,
		})
	} else {
		sort = append(sort, bson.E{
			Key:   sortKey,
			Value: 1,
		})
	}
	if len(sort) > 0 {
		opts.SetSort(sort)
	}
	// page token, By default the page is turned by _id, and it can also be turned by offset time, etc.
	if in.PageToken != "" {
		var pageToken PageToken
		err = decodeConditionPageToken(in.PageToken, &pageToken)
		if err != nil {
			return nil, err
		}
		if pageToken.PageLastValue == nil {
			return out, nil
		}
		filter, err = getCondition(mgo.project, append(slices.Clone(in.Filters), afterPage(in.PageField, in.Ascending, &pageToken)))
		if err != nil {
			return nil, err
		}
	}
	cur, errFind := col.Find(asking, filter, opts)
	if errFind != nil {
		return nil, convertToStatusError(table, errFind)
	}
	if err = decodeData(ctx, mgo, in, out, cur); err != nil {
		return nil, err
	}
	if out.Total == 0 {
		out.Total = int64(len(out.Data))
	}
	return
}

func parseQuery(ctx context.Context, col *mongo.Collection,
	project string, filters database.C, limit int64, noCount bool) (total, newLimit int64,
	filter bson.D, err error,
) {
	if filter, err = getCondition(project, filters); err != nil {
		return
	}
	if !noCount && len(filter) > 0 {
		total, err = col.CountDocuments(ctx, filter)
	} else {
		total, err = col.EstimatedDocumentCount(ctx)
	}
	if err != nil {
		err = convertToStatusError(col.Name(), err)
		return
	}
	if total == 0 {
		return
	}
	newLimit = 2000
	if limit > 0 && limit < newLimit {
		newLimit = limit
	}
	if noCount {
		total = 0
	}
	return
}

func parseSelect(opts *options.FindOptionsBuilder, selectData []string) {
	var selectFields bson.D
	for _, v := range selectData {
		if len(v) < 2 {
			continue
		}
		switch v[:1] {
		case "-":
			selectFields = append(selectFields, bson.E{
				Key:   v[1:],
				Value: 0,
			})
		default:
			selectFields = append(selectFields, bson.E{
				Key:   v,
				Value: 1,
			})
		}
	}
	if len(selectFields) > 0 {
		opts.SetProjection(selectFields)
	}
}

func decodeData[T any](ctx context.Context, mgo *Mongo, in *database.StreamQueryRequest,
	out *database.StreamResponse[T], cur *mongo.Cursor,
) error {
	if in.PageField == "" {
		in.PageField = docID
	}
	var i int
	var last *mongo.Cursor
	var lastResult any
	defer func() {
		_ = mgo.closeCursor(ctx, cur)
	}()
	var pageToken PageToken
	for {
		hasNext := mgo.next(ctx, cur)
		if !hasNext {
			if last != nil && len(out.Data) == in.Limit {
				if in.PageField == docID {
					pageToken.PageLastValue = getDocObjectIDFromCursor(last)
				} else {
					var err error
					if pageToken.PageLastValue, err = getFiledByName(lastResult, in.PageField); err != nil {
						return err
					}
				}
			}
			break
		}
		result := new(T)
		err := decodeRecord(cur.Decode, result)
		lastResult = result
		if err != nil {
			return status.Errorf(codes.Internal, "find cursor error %s", err)
		}
		if i == 0 && in.PageToken != "" {
			if in.PageField == docID {
				pageToken.PageFirstValue = getDocObjectIDFromCursor(cur)
			} else {
				if pageToken.PageFirstValue, err = getFiledByName(result, in.PageField); err != nil {
					return err
				}
			}
		} else {
			last = cur
			lastResult = result
		}
		out.Data = append(out.Data, result)
		i++
	}
	out.PageToken = pageToken.String()
	return convertToStatusError("find cursor", cur.Err())
}

// afterPage is the condition for what comes after the last record of a page.
func afterPage(pageField string, ascending bool, pageToken *PageToken) database.CE {
	if pageField == "" {
		pageField = docID
	}
	after := database.CE{Key: strings.ToLower(pageField), Value: pageToken.PageLastValue, C: database.Lt}
	if ascending {
		after.C = database.Gt
	}
	return after
}

// PageToken page turning token information
//
// For example, take offset as an example, then the first page: {sort:offset, filter.offset: > 0)
// The second page: {sort:offset, filter.offset: > 4), where 4 is the last piece of data.
type PageToken struct {
	PageFirstValue any `bson:"f,omitempty"`
	PageLastValue  any `bson:"l,omitempty"`
}

type objectData struct {
	ID bson.ObjectID `bson:"_id"`
}

func getDocObjectIDFromCursor(cur *mongo.Cursor) bson.ObjectID {
	var data objectData
	if err := cur.Decode(&data); err == nil {
		return data.ID
	}
	return bson.ObjectID{}
}

// getFiledByName returns the value of the field of a record that the pages are
// sorted by. The name is that of the Go field, in any case, because the query
// sorts by the name in lower case. It often comes from a request, so one that the
// record does not have is INVALID_ARGUMENT and no panic.
func getFiledByName(src any, field string) (any, error) {
	v := reflect.Indirect(reflect.ValueOf(src))
	if v.Kind() == reflect.Struct {
		f, ok := v.Type().FieldByName(field)
		if !ok {
			f, ok = v.Type().FieldByNameFunc(func(name string) bool { return strings.EqualFold(name, field) })
		}
		if ok && f.IsExported() {
			// Fails for a field of an embedded pointer that is nil.
			if value, err := v.FieldByIndexErr(f.Index); err == nil {
				return value.Interface(), nil
			}
		}
	}
	return nil, status.Errorf(codes.InvalidArgument, "page field %q: a record has no such field", field)
}

// String page token as string
func (p *PageToken) String() string {
	if p.PageLastValue == nil && p.PageFirstValue == nil {
		return ""
	}
	b, _ := bson.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeConditionPageToken(src string, t *PageToken) error {
	b, err := base64.RawURLEncoding.DecodeString(src)
	if err != nil {
		return err
	}
	return bson.Unmarshal(b, t)
}

// IsPageTokenValid check if a page token is valid
func IsPageTokenValid(src string) bool {
	if src == "" {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(src)
	if err != nil {
		return false
	}
	var t PageToken
	err = bson.Unmarshal(b, &t)
	if err != nil {
		return false
	}
	if t.PageFirstValue == nil && t.PageLastValue == nil {
		return false
	}
	return true
}
