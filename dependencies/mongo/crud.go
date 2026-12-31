package mongo

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

// GetDatabase get database with project ns.
func (m *Mongo) GetDatabase(_ context.Context, project string) (database.Database, error) {
	return &Mongo{
		Client:          m.Client,
		defaultDatabase: m.defaultDatabase,
		project:         project,
		session:         m.session,
		timeout:         m.timeout,
	}, nil
}

// Insert writes a record, or each one of a slice, as InsertOne does. When one of
// them fails, none is written: they are one transaction. A server that has none, one
// without a replica set, writes the others, and BulkError tells which are missing.
func (m *Mongo) Insert(ctx context.Context, table string, docs any) (count int, err error) {
	data := reflect.ValueOf(docs)
	if data.Kind() != reflect.Slice {
		if err = m.InsertOne(ctx, table, docs); err != nil {
			return 0, err
		}
		return 1, nil
	}
	if data.Len() == 0 {
		return 0, errors.New("no insert data found")
	}
	records := make([]any, data.Len())
	for i := range records {
		if records[i], err = m.transformData(data.Index(i).Interface(), false); err != nil {
			return 0, err
		}
	}
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	if len(records) == 1 || m.session != nil {
		_, err = col.InsertMany(ctx, records)
	} else {
		err = m.inTransaction(ctx, func(ctx context.Context) error {
			_, err := col.InsertMany(ctx, records)
			return err
		})
		if hasNoTransactions(err) {
			_, err = col.InsertMany(ctx, records, options.InsertMany().SetOrdered(false))
			if ok, errResp := getBulkError(err); ok {
				return len(records) - len(errResp.Elements), errResp
			}
		}
	}
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	return len(records), nil
}

// hasNoTransactions: a server alone has none (IllegalOperation), and in the ones of
// some servers no collection can be made (OperationNotSupportedInTransaction).
func hasNoTransactions(err error) bool {
	se, ok := errors.AsType[mongo.ServerError](err)
	return ok && (se.HasErrorCode(20) || se.HasErrorCode(263))
}

func convertToStatusError(table string, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := database.ContextError(err); ctxErr != nil {
		return status.Errorf(status.Code(ctxErr), "%s error for %s", table, err.Error())
	}
	if _, ok := errors.AsType[mongo.MarshalError](err); ok {
		return status.Errorf(codes.InvalidArgument, "%s: %s", table, err)
	}
	if isTransientTransactionError(err) || errors.Is(err, errOvertaken) {
		return status.Errorf(codes.Aborted, "%s write conflict: %s", table, err.Error())
	}
	if IsConflictError(err) {
		return status.Errorf(codes.AlreadyExists, "%s may already exists for %s", table, err.Error())
	}
	if IsNotFoundError(err) {
		return status.Errorf(codes.NotFound, "%s may not found", table)
	}
	if mongo.IsTimeout(err) {
		return status.Errorf(codes.DeadlineExceeded, "%s took too long: %s", table, err)
	}
	if isDisconnected(err) {
		return status.Errorf(codes.Unavailable, "%s db error %s", table, err)
	}
	return status.Errorf(codes.Internal, "%s db error %s", table, err)
}

// InsertOne insert one data
func (m *Mongo) InsertOne(ctx context.Context, table string, data any) error {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	doc, err := m.transformData(data, false)
	if err != nil {
		return err
	}
	_, err = col.InsertOne(ctx, doc)
	return convertToStatusError(table, err)
}

// Update update data
func (m *Mongo) Update(ctx context.Context, table string, conds database.C, data any) (int, error) {
	u, err := m.newUpdate(data)
	if err != nil {
		return 0, err
	}
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	modified, err := m.updateMany(m.sessionContext(ctx), table, filter, u) // each of its calls has a limit
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	return int(modified), nil
}

// UpdateOne update one data
func (m *Mongo) UpdateOne(ctx context.Context, table string, conds database.C, data any) (int, error) {
	u, err := m.newUpdate(data)
	if err != nil {
		return 0, err
	}
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	ctx, cancel := m.call(ctx)
	defer cancel()
	ret, err := m.updateOne(ctx, table, filter, u)
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	if ret.MatchedCount == 0 {
		return 0, status.Errorf(codes.NotFound, "condition %s not found", conds)
	}
	return int(ret.ModifiedCount), nil
}

// ReplaceOne replace one data
func (m *Mongo) ReplaceOne(ctx context.Context, table string, conds database.C, data any) (count int, err error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	doc, err := m.transformData(data, false)
	if err != nil {
		return 0, err
	}
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	ret, err := col.ReplaceOne(ctx, filter, doc, options.Replace().SetUpsert(true))
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	return int(ret.ModifiedCount), nil
}

// Replace update data in bulk
func (m *Mongo) Replace(ctx context.Context, table string, indexKeys []string, docs any) (count int, err error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	if len(indexKeys) == 0 {
		indexKeys = []string{"_id"}
	}
	data := reflect.ValueOf(docs)
	if data.Kind() != reflect.Slice {
		filter, doc, err := m.getFilterByIndexKeys(table, indexKeys, docs)
		if err != nil {
			return 0, err
		}
		ret, err := col.ReplaceOne(ctx, filter, doc)
		if err != nil {
			return 0, convertToStatusError(table, err)
		}
		return int(ret.MatchedCount), nil
	}
	if data.Len() == 0 {
		return 0, errors.New("no insert data found")
	}
	bulkModels := make([]mongo.WriteModel, data.Len())
	for i := range bulkModels {
		filter, doc, err := m.getFilterByIndexKeys(table, indexKeys, data.Index(i).Interface())
		if err != nil {
			return 0, err
		}
		bulkModels[i] = mongo.NewReplaceOneModel().SetFilter(filter).SetReplacement(doc)
	}
	ret, err := col.BulkWrite(ctx, bulkModels, options.BulkWrite().SetOrdered(false))
	if ret != nil {
		count = int(ret.MatchedCount)
	}
	if err != nil {
		if ok, errResp := getBulkError(err); ok {
			return count, errResp
		}
		return count, convertToStatusError(table, err)
	}
	return count, nil
}

// getFilterByIndexKeys is the document that data becomes, and the filter for the
// one with the same values in the index keys.
func (m *Mongo) getFilterByIndexKeys(table string, indexKeys []string, data any) (filter, doc bson.D, err error) {
	if data, err = m.transformData(data, true); err != nil {
		return nil, nil, err
	}
	doc = data.(bson.D)
	conds := make(database.C, len(indexKeys))
	for i, key := range indexKeys {
		at := slices.IndexFunc(doc, func(e bson.E) bool { return e.Key == key })
		if at < 0 || doc[at].Value == nil {
			// null would find every record that has none.
			return nil, nil, status.Errorf(codes.InvalidArgument, "%s: the record has no value in the key %q", table, key)
		}
		conds[i] = database.CE{Key: key, Value: doc[at].Value}
	}
	filter, err = getCondition(m.project, conds)
	return filter, doc, err
}

func getBulkError(err error) (ok bool, errorBulk *database.BulkError) {
	errorBulk = &database.BulkError{
		Err: err,
	}
	if bulkErr, ok0 := errors.AsType[mongo.BulkWriteException](err); ok0 {
		errorBulk.Elements = make([]*database.BulkElement, len(bulkErr.WriteErrors))
		for i, v := range bulkErr.WriteErrors {
			errorBulk.Elements[i] = &database.BulkElement{
				Index:   v.Index,
				Message: v.Message,
			}
		}
		ok = true
	}
	return
}

// Delete delete data
func (m *Mongo) Delete(ctx context.Context, table string, conds database.C) (int, error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	ret, err := col.DeleteMany(ctx, filter)
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	return int(ret.DeletedCount), err
}

// DeleteOne delete one
func (m *Mongo) DeleteOne(ctx context.Context, table string, conds database.C) (int, error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	ret, err := col.DeleteOne(ctx, filter)
	if err != nil {
		return 0, convertToStatusError(table, err)
	}
	return int(ret.DeletedCount), err
}

// Find data.
func (m *Mongo) Find(ctx context.Context, table string, conds database.C, order []string,
	limit int, arryPtr any,
) error {
	ctx = m.sessionContext(ctx)
	eleType, _, err := sliceElem(arryPtr)
	if err != nil {
		return err
	}
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return err
	}
	rows, err := m.findRows(ctx, table, filter, order, limit, eleType)
	if err != nil {
		return err
	}
	return collectRows(table, rows, arryPtr)
}

// sliceElem returns the struct type of the elements of a *[]T or *[]*T.
func sliceElem(arrayPtr any) (elem reflect.Type, pointers bool, err error) {
	t := reflect.TypeOf(arrayPtr)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Slice {
		return nil, false, status.Errorf(codes.InvalidArgument, "result must be a pointer to a slice, got %T", arrayPtr)
	}
	elem = t.Elem().Elem()
	if elem.Kind() == reflect.Pointer {
		elem, pointers = elem.Elem(), true
	}
	return elem, pointers, nil
}

// collectRows decodes all rows into *[]T or *[]*T and closes them.
func collectRows(table string, rows database.Row, arrayPtr any) error {
	defer func() {
		_ = rows.Close()
	}()
	_, pointers, err := sliceElem(arrayPtr)
	if err != nil {
		return err
	}
	valuePtr := reflect.ValueOf(arrayPtr)
	value := valuePtr.Elem()
	for rows.Next() {
		rowData, err := rows.Decode()
		if err != nil {
			return convertToStatusError(table, err)
		}
		item := reflect.ValueOf(rowData)
		if !pointers {
			item = item.Elem()
		}
		value = reflect.Append(value, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	valuePtr.Elem().Set(value)
	return nil
}

// FindOne find one
func (m *Mongo) FindOne(ctx context.Context, table string, conds database.C, data any) error {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return err
	}
	opts := options.FindOne()
	if part := partOf(reflect.TypeOf(data)); part != nil {
		opts.SetProjection(part)
	}
	result := col.FindOne(ctx, filter, opts)
	err = result.Err()
	if err != nil {
		return convertToStatusError(table, err)
	}
	err = decodeRecord(result.Decode, data)
	if err != nil {
		if IsNotFoundError(err) {
			return status.Errorf(codes.NotFound, "%s not found", table)
		}
		return status.Errorf(codes.Internal, "db error %s", err)
	}
	return nil
}

// FindRows find rows
func (m *Mongo) FindRows(ctx context.Context, table string, conds database.C, sortBy []string, limit int,
	data any,
) (database.Row, error) {
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return nil, err
	}
	return m.findRows(m.sessionContext(ctx), table, filter, sortBy, limit, reflect.TypeOf(data).Elem())
}

// findRows find rows
func (m *Mongo) findRows(ctx context.Context, table string, filter bson.D, sortBy []string, limit int,
	elemType reflect.Type,
) (database.Row, error) {
	col := m.Collection(table)
	opts := options.Find()
	var sortFields bson.D
	if len(sortBy) == 0 {
		sortFields = bson.D{
			bson.E{
				Key:   "_id",
				Value: -1,
			},
		}
	} else {
		sortFields = make(bson.D, len(sortBy))
		for i, v := range sortBy {
			orderValue := 1
			if strings.HasPrefix(v, "-") {
				orderValue = -1
				v = v[1:]
			}
			sortFields[i] = bson.E{
				Key:   v,
				Value: orderValue,
			}
		}
	}
	opts.SetSort(sortFields)
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	if part := partOf(elemType); part != nil {
		opts.SetProjection(part)
	}
	asking, cancel := m.limit(ctx)
	defer cancel()
	cur, err := col.Find(asking, filter, opts)
	if err != nil {
		return nil, convertToStatusError(table, err)
	}
	return &monogRow{m: m, cur: cur, ctx: ctx, table: table, dataType: elemType}, nil
}

// Exist check if cond exist
func (m *Mongo) Exist(ctx context.Context, table string, conds database.C) (bool, error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return false, err
	}
	// The answer is whether there is one, so the record stays where it is.
	err = col.FindOne(ctx, filter, options.FindOne().SetProjection(bson.D{{Key: docID, Value: 1}})).Err()
	if IsNotFoundError(err) {
		return false, nil
	}
	return err == nil, convertToStatusError(table, err)
}

// Count data.
func (m *Mongo) Count(ctx context.Context, table string, conds database.C) (int64, error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(table)
	filter, err := getCondition(m.project, conds)
	if err != nil {
		return 0, err
	}
	ret, err := col.CountDocuments(ctx, filter)
	return ret, convertToStatusError(table, err)
}

// IncrCounter adds count to a counter. A counter that does not exist yet
// becomes start+count-1: start is the value the first increment of 1 yields.
// Callers racing to create a counter need a unique index on (project, key).
func (m *Mongo) IncrCounter(ctx context.Context, counterTable, key string, start, count int64) error {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(counterTable)
	filter := m.counter(key)
	var docsNew counter
	err := col.FindOneAndUpdate(ctx, filter, bson.M{"$inc": bson.M{"count": count}}).Decode(&docsNew)
	if err != nil {
		if IsNotFoundError(err) {
			_, errInsert := col.InsertOne(ctx, counter{
				Project: m.project,
				Key:     key,
				Count:   start + count - 1,
			})
			if errInsert != nil {
				if IsConflictError(errInsert) {
					// Another caller created it meanwhile (the unique index
					// on project and key decides): add to that one.
					return convertToStatusError(counterTable,
						col.FindOneAndUpdate(ctx, filter, bson.M{"$inc": bson.M{"count": count}}).Err())
				}
				return convertToStatusError(counterTable, errInsert)
			}
			return nil
		}
		return convertToStatusError(counterTable, err)
	}
	return nil
}

// counter is the filter for a counter.
func (m *Mongo) counter(key string) bson.D {
	filter := bson.D{{Key: "key", Value: key}}
	if m.project != "" {
		filter = append(bson.D{{Key: fieldProject, Value: m.project}}, filter...)
	}
	return filter
}

// counter
type counter struct {
	ID      bson.ObjectID `bson:"_id,omitempty"`
	Project string        `bson:"project"`
	Key     string        `bson:"key"`
	Count   int64         `bson:"count"`
}

// DecrCounter subtracts count from a counter; see database/dbtest for the
// contract shared by the backends.
func (m *Mongo) DecrCounter(ctx context.Context, counterTable, key string, count int64) error {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(counterTable)
	filter := m.counter(key)
	// A counter that does not exist matches nothing and stays absent. One
	// that reaches zero or less stays: it used to be deleted here, in a
	// second step that could drop an increment made in between, and the
	// next increment then started over at its start value.
	if _, err := col.UpdateOne(ctx, filter, bson.M{"$inc": bson.M{"count": -1 * count}}); err != nil {
		return convertToStatusError(counterTable, err)
	}
	return nil
}

// GetCounter returns the value of a counter; a counter that does not exist
// reads 0.
func (m *Mongo) GetCounter(ctx context.Context, counterTable, key string) (int64, error) {
	ctx, cancel := m.call(ctx)
	defer cancel()
	col := m.Collection(counterTable)
	doc := counter{}
	filter := m.counter(key)
	err := col.FindOne(ctx, filter).Decode(&doc)
	if IsNotFoundError(err) {
		return 0, nil
	}
	return doc.Count, convertToStatusError(counterTable, err)
}

// StartTransaction start transaction
func (m *Mongo) StartTransaction(ctx context.Context) (database.Transaction, error) {
	tx, err := m.begin(ctx)
	if err != nil {
		return nil, convertToStatusError("transaction", err)
	}
	return tx, nil
}

// begin opens a transaction. The server hears of it with the first call in it.
func (m *Mongo) begin(ctx context.Context) (*sessionTransaction, error) {
	session, err := m.StartSession()
	if err != nil {
		return nil, err
	}
	// Without this the session exists but no transaction is open: writes
	// were applied immediately and Commit/Rollback failed.
	if err = session.StartTransaction(); err != nil {
		session.EndSession(ctx)
		return nil, err
	}
	return &sessionTransaction{m: m, session: session, ctx: ctx}, nil
}

type sessionTransaction struct {
	m       *Mongo
	session *mongo.Session
	ctx     context.Context
}

// endContext is the context for ending the transaction. It is detached from
// the request: a transaction is usually rolled back because the request was
// cancelled or timed out, and with the request's context the abort would
// never reach the server, which would keep the transaction (and its locks)
// until the server-side timeout.
func (s *sessionTransaction) endContext() (context.Context, context.CancelFunc) {
	return s.m.end(context.WithoutCancel(s.ctx))
}

// Commit implements database.Transaction
func (s *sessionTransaction) Commit() error {
	return convertToStatusError("transaction", s.commit())
}

func (s *sessionTransaction) commit() error {
	ctx, cancel := s.endContext()
	defer cancel()
	defer s.session.EndSession(ctx)
	return s.session.CommitTransaction(ctx)
}

// Rollback implements database.Transaction
func (s *sessionTransaction) Rollback() error {
	ctx, cancel := s.endContext()
	defer cancel()
	defer s.session.EndSession(ctx)
	return s.session.AbortTransaction(ctx)
}

// WithTransaction with transaction
func (m *Mongo) WithTransaction(_ context.Context, tx database.Transaction) database.Database {
	sessionTx, ok := tx.(*sessionTransaction)
	if !ok {
		panic("invalid transaction type")
	}
	return &Mongo{
		Client:          m.Client,
		defaultDatabase: m.defaultDatabase,
		project:         m.project,
		session:         sessionTx,
		timeout:         m.timeout,
	}
}

const fieldProject = "project"

// getCondition is the filter for the conditions within a project. A document
// names a field once: what a server makes of a second one with the same name is
// not defined. Several conditions on one field are therefore one document of
// operators, {a: {$gt: x, $lte: y}}, and what has no place in it goes into $and.
func getCondition(projectID string, conds database.C) (bson.D, error) {
	var (
		filter = bson.D{}
		rest   bson.A
	)
	if projectID != "" {
		filter = append(filter, bson.E{Key: fieldProject, Value: projectID})
	}
	operators := map[string]bool{} // the fields of filter whose value is a document of operators
	for _, v := range conds {
		if v.C == database.ContainsAll {
			if members, err := v.Members(); err == nil && len(members) == 0 {
				continue // every record has all of nothing; $all would find none
			}
		}
		e, operator, err := conditionElement(v)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(filter, func(have bson.E) bool { return have.Key == e.Key })
		switch {
		case i < 0:
			filter = append(filter, e)
			operators[e.Key] = operator
		case operator && operators[e.Key] && !slices.ContainsFunc(filter[i].Value.(bson.D),
			func(have bson.E) bool { return have.Key == e.Value.(bson.D)[0].Key }):
			filter[i].Value = append(filter[i].Value.(bson.D), e.Value.(bson.D)...)
		default:
			rest = append(rest, bson.D{e})
		}
	}
	if len(rest) > 0 {
		filter = bson.D{{Key: "$and", Value: append(bson.A{filter}, rest...)}}
	}
	return filter, nil
}

var conditionOperators = map[database.Condition]string{
	database.Ne:  "$ne",
	database.Lt:  "$lt",
	database.Lte: "$lte",
	database.Gt:  "$gt",
	database.Gte: "$gte",
	database.In:  "$in",
	database.Nin: "$nin",

	database.ContainsAll: "$all",
	database.ContainsAny: "$in",
}

// conditionElement is one condition, and whether its value is a document with
// an operator.
func conditionElement(v database.CE) (e bson.E, operator bool, err error) {
	if alternatives, ok := v.Alternatives(); ok {
		// $or needs an alternative; "in the empty set" is false for every document.
		if len(alternatives) == 0 {
			alternatives = []database.C{{{Key: "_id", Value: bson.A{}, C: database.In}}}
		}
		filters := make(bson.A, len(alternatives))
		for i, alternative := range alternatives {
			if filters[i], err = getCondition("", alternative); err != nil {
				return e, false, err
			}
		}
		return bson.E{Key: "$or", Value: filters}, false, nil
	}
	key := fixQueryKey(v.Key)
	switch v.C {
	case database.ContainsAll, database.ContainsAny:
		if v.Value, err = v.Members(); err != nil {
			return e, false, err
		}
	case database.Contains:
		// Equality with a list holds when one of its members is equal. With null it
		// would hold for a record without a list.
		if v.Value == nil {
			return bson.E{Key: key, Value: bson.D{{Key: "$elemMatch", Value: bson.D{{Key: "$eq", Value: nil}}}}}, true, nil
		}
	}
	if name, ok := conditionOperators[v.C]; ok {
		return bson.E{Key: key, Value: bson.D{{Key: name, Value: v.Value}}}, true, nil
	}
	return bson.E{Key: key, Value: v.Value}, false, nil
}

func convertDocs(src database.D) bson.D {
	result := make(bson.D, len(src))
	for i, v := range src {
		result[i] = bson.E{Key: v.Key, Value: v.Value}
		if ts, ok := v.Value.(*timestamppb.Timestamp); ok {
			if result[i].Value = nil; ts != nil {
				result[i].Value = ts.AsTime()
			}
		}
	}
	return result
}

type monogRow struct {
	m        *Mongo
	cur      *mongo.Cursor
	ctx      context.Context
	table    string
	dataType reflect.Type
}

// Close implements database.Row
func (m *monogRow) Close() error {
	return convertToStatusError(m.table, cmp.Or(m.cur.Err(), m.m.closeCursor(m.ctx, m.cur)))
}

// Decode implements database.Row
func (m *monogRow) Decode() (any, error) {
	data := reflect.New(m.dataType).Interface()
	err := decodeRecord(m.cur.Decode, data)
	return data, err
}

// Next implements database.Row
func (m *monogRow) Next() bool {
	return m.m.next(m.ctx, m.cur)
}

//	 mongodb query array
//	 1. data[*].test=1 or data.test=1 or data[*]=1
//		 2. data[1].test=1
func fixQueryKey(key string) string {
	leftSquareBracket := strings.Index(key, "[")
	if leftSquareBracket > 0 && len(key)-leftSquareBracket > 2 {
		rightSquareBracket := strings.Index(key, "]")
		if rightSquareBracket > 0 && rightSquareBracket <= len(key)-1 {
			bracketValue := key[leftSquareBracket+1 : rightSquareBracket]
			remaining := key[rightSquareBracket+1:]
			if bracketValue == "*" {
				key = key[:leftSquareBracket]
			} else {
				key = key[:leftSquareBracket] + "." + bracketValue
			}
			if remaining != "" {
				key += remaining
			}
		}
	}
	return key
}
