package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/ti/common-go/dependencies/mongo/codecs"

	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/ti/common-go/dependencies/sql/adapters/mysql"
	"github.com/ti/common-go/dependencies/sql/adapters/postgres"
	"github.com/ti/common-go/dependencies/sql/adapters/sqlite"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

const (
	queryProject      = "project = ? AND "
	queryAnd          = "AND "
	queryJoinAnd      = " AND "
	queryKey          = "`key` = ?"
	queryAppendValues = ") VALUES ("
	queryFieldProject = "`project`,"
	limit1            = " LIMIT 1"
	lenLayoutDateTime = len(time.DateTime)
)

var (
	timeType         = reflect.TypeFor[time.Time]()
	timestampPtrType = reflect.TypeFor[*timestamppb.Timestamp]()
	boolPtrType      = reflect.TypeFor[*wrapperspb.BoolValue]()
)

// InsertOne insert one data
func (s *SQL) InsertOne(ctx context.Context, table string, data any) (err error) {
	if err = checkTable(table); err != nil {
		return err
	}
	var query strings.Builder
	fmt.Fprintf(&query, "INSERT INTO `%s` (", table)
	if s.project != "" {
		query.WriteString(queryFieldProject)
	}
	querys, args := TransformSQLArgs(s.scheme, data, false, s.location())
	query.WriteString(strings.Join(querys, ","))
	query.WriteString(queryAppendValues)
	if s.project != "" {
		args = append([]any{s.project}, args...)
	}
	query.WriteString(strings.TrimSuffix(strings.Repeat("?,", len(args)), ","))
	query.WriteString(`)`)
	_, err = s.ExecQuery(ctx, query.String(), args...)
	return
}

// Insert  single data or slice
func (s *SQL) Insert(ctx context.Context, table string, docs any) (count int, err error) {
	data := reflect.ValueOf(docs)
	isSlice := data.Kind() == reflect.Slice
	if !isSlice {
		err = s.InsertOne(ctx, table, docs)
		count = 1
		return
	}
	if data.Len() == 0 {
		return 0, errors.New("no insert data found")
	}
	if err = checkTable(table); err != nil {
		return 0, err
	}
	querys, args := TransformSQLArgs(s.scheme, data.Index(0).Interface(),
		false, s.location())
	var query strings.Builder
	fmt.Fprintf(&query, "INSERT INTO `%s` (", table)
	if s.project != "" {
		query.WriteString(queryFieldProject)
	}
	query.WriteString(strings.Join(querys, ","))
	query.WriteString(") VALUES ")
	var values strings.Builder
	values.WriteString("(")
	if s.project != "" {
		values.WriteString("?,")
	}
	for i := range len(args) {
		if i > 0 {
			values.WriteString(",")
		}
		values.WriteString("?")
	}
	values.WriteString(")")
	if s.project != "" {
		args = append([]any{s.project}, args...)
	}
	queryValues := values.String()
	query.WriteString(queryValues)
	for i := 1; i < data.Len(); i++ {
		_, dataArgs := TransformSQLArgs(s.scheme, data.Index(i).Interface(),
			false, s.location())
		if s.project != "" {
			args = append(args, s.project)
		}
		args = append(args, dataArgs...)
		query.WriteString("," + queryValues)
	}
	return s.ExecQuery(ctx, query.String(), args...)
}

var (
	databaseDocType = reflect.TypeFor[database.D]()
	databaseMapType = reflect.TypeFor[map[string]any]()
)

// Update update all matched data
func (s *SQL) Update(ctx context.Context, table string, conds database.C, d any) (int, error) {
	return s.update(ctx, table, conds, d, false)
}

// Update update all matched data
func (s *SQL) update(ctx context.Context, table string, conds database.C, d any,
	keepEmpty bool,
) (int, error) {
	if err := database.CheckUpdate(d); err != nil {
		return 0, err
	}
	query := fmt.Sprintf("UPDATE `%s` SET ", table)
	var doc database.D
	if reflect.TypeOf(d) == databaseDocType {
		doc = d.(database.D)
	} else if reflect.TypeOf(d) == databaseMapType {
		for k, v := range d.(map[string]any) {
			doc = append(doc, database.E{
				Key:   k,
				Value: v,
			})
		}
	} else {
		doc = TransformDocument(s.scheme, d, keepEmpty)
	}
	if err := errors.Join(checkTable(table), checkSet(doc)); err != nil {
		return 0, err
	}
	querySet, args, err := convertDocsToSet(s.scheme, s.compactMode, doc)
	if err != nil {
		return 0, err
	}
	if querySet == "" {
		return 0, status.Errorf(codes.InvalidArgument, "update %s: nothing to set", table)
	}
	where, conArgs, err := s.where(conds)
	if err != nil {
		return 0, err
	}
	if where == "" {
		return 0, status.Errorf(codes.InvalidArgument, "update %s: empty condition", table)
	}
	query += querySet + "WHERE " + where
	args = append(s.timeArgs(args), conArgs...)
	return s.ExecQuery(ctx, query, args...)
}

// UpdateOne update one data
func (s *SQL) UpdateOne(ctx context.Context, table string, conds database.C, data any) (count int, err error) {
	count, err = s.update(ctx, table, conds, data, false)
	if err == nil && s.updateDifferent && count == 0 {
		err = status.Errorf(codes.NotFound, "condition %s not found", conds)
	}
	return
}

// ReplaceOne replace one data
func (s *SQL) ReplaceOne(ctx context.Context, table string, conds database.C, data any) (count int, err error) {
	count, err = s.update(ctx, table, conds, data, true)
	if err == nil && s.updateDifferent && count == 0 {
		err = s.InsertOne(ctx, table, data)
		if err != nil {
			if status.Code(err) != codes.AlreadyExists {
				return
			}
			err = nil
		}
		count = 1
	}
	return
}

// Replace update data in bulk
func (s *SQL) Replace(ctx context.Context, table string, indexKeys []string, docs any) (count int, err error) {
	data := reflect.ValueOf(docs)
	indexKeysMap := make(map[string]int)
	for i, v := range indexKeys {
		indexKeysMap[v] = i
	}
	isSlice := data.Kind() == reflect.Slice
	if !isSlice {
		conds, doc := s.getFilterByIndexKeys(indexKeysMap, docs)
		return s.replace(ctx, table, conds, doc)
	}
	errResp := &database.BulkError{}
	dataLen := data.Len()
	if dataLen == 0 {
		return 0, errors.New("no insert data found")
	}
	for i := range dataLen {
		conds, doc := s.getFilterByIndexKeys(indexKeysMap, data.Index(i).Interface())
		// TODO: performance optimization
		n, err := s.replace(ctx, table, conds, doc)
		if err != nil {
			errResp.Elements = append(errResp.Elements, &database.BulkElement{
				Index:   i,
				Message: err.Error(),
			})
		}
		count += n
	}
	if len(errResp.Elements) > 0 {
		return count, errResp
	}
	return
}

// replace writes doc over the records that conds find, and returns how many they
// are. MySQL leaves out those that already are what doc says, so when it answers
// that there is none, they are counted.
func (s *SQL) replace(ctx context.Context, table string, conds database.C, doc database.D) (int, error) {
	n, err := s.update(ctx, table, conds, doc, true)
	if err != nil || n > 0 || s.scheme != schemeMysql {
		return n, err
	}
	there, err := s.Count(ctx, table, conds)
	return int(there), err
}

func (s *SQL) getFilterByIndexKeys(indexKeysMap map[string]int, data any) (database.C, database.D) {
	doc := TransformDocument(s.scheme, data, true)
	indexValues := make([]any, len(indexKeysMap))
	conds := make(database.C, len(indexKeysMap))
	for _, field := range doc {
		if iDoc, ok := indexKeysMap[field.Key]; ok {
			indexValues[iDoc] = field.Value
			conds[iDoc] = database.CE{Key: field.Key, Value: field.Value}
		}
	}
	return conds, doc
}

// FindOne find one data
func (s *SQL) FindOne(ctx context.Context, table string, conds database.C, data any) error {
	exs, querys, args := TransformSQLDocument(data, true, map[string]bool{})
	query := "SELECT " + strings.Join(querys, ",")
	query += fmt.Sprintf(" FROM `%s`", table)
	where, conArgs, err := s.where(conds)
	if err = errors.Join(checkTable(table), err); err != nil {
		return err
	}
	if where != "" {
		query += " WHERE " + where
	}
	query += limit1
	row := s.QueryRowContext(ctx, query, conArgs...)
	if err := row.Err(); err != nil {
		return convertSQLError(s.scheme, err)
	}
	convertNullScanner(args)
	if err := row.Scan(args...); err != nil {
		return convertSQLError(s.scheme, err)
	}

	return decodeExs(s.scheme, exs, s.location())
}

// Find all data
func (s *SQL) Find(ctx context.Context, table string, conds database.C, order []string, limit int, arryPtr any) error {
	eleType, _, err := sliceElem(arryPtr)
	if err != nil {
		return err
	}
	rows, err := s.findRows(ctx, table, conds, order, limit, eleType)
	if err != nil {
		return err
	}
	return collectRows(rows, arryPtr)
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
	if elem.Kind() != reflect.Struct {
		return nil, false, status.Errorf(codes.InvalidArgument, "result must be a slice of structs, got %T", arrayPtr)
	}
	return elem, pointers, nil
}

// collectRows decodes all rows into *[]T or *[]*T and closes them.
func collectRows(rows database.Row, arrayPtr any) error {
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
			return err
		}
		item := reflect.ValueOf(rowData)
		if !pointers {
			item = item.Elem()
		}
		value = reflect.Append(value, item)
	}
	valuePtr.Elem().Set(value)
	return nil
}

// Count the data
func (s *SQL) Count(ctx context.Context, table string, conds database.C) (int64, error) {
	query := "SELECT count(*)"
	query += fmt.Sprintf(" FROM `%s` ", table)
	whereQuery, conArgs, err := s.where(conds)
	if err = errors.Join(checkTable(table), err); err != nil {
		return 0, err
	}
	if whereQuery != "" {
		query += "WHERE " + whereQuery
	}
	var count int64
	err = s.QueryRowContext(ctx, query, conArgs...).Scan(&count)
	if err != nil {
		return 0, convertSQLError(s.scheme, err)
	}
	return count, nil
}

// FindRows find rows data
func (s *SQL) FindRows(ctx context.Context, table string, conds database.C, sortBy []string,
	limit int, data any,
) (database.Row, error) {
	eleType := reflect.TypeOf(data).Elem()
	return s.findRows(ctx, table, conds, sortBy, limit, eleType)
}

// findRows find rows data
func (s *SQL) findRows(ctx context.Context, table string, conds database.C,
	sortBy []string, limit int, eleType reflect.Type,
) (database.Row, error) {
	where, conArgs, err := s.where(conds)
	if err != nil {
		return nil, err
	}
	return s.selectRows(ctx, table, where, conArgs, sortBy, limit, eleType)
}

// selectRows runs SELECT <fields of eleType> FROM table [WHERE where]
// [ORDER BY sortBy] [LIMIT limit].
func (s *SQL) selectRows(ctx context.Context, table, where string, conArgs []any,
	sortBy []string, limit int, eleType reflect.Type,
) (database.Row, error) {
	if err := errors.Join(checkTable(table), checkFields("sort field", sortBy)); err != nil {
		return nil, err
	}
	querys := TransformSQLQuery(reflect.New(eleType).Interface())
	var query strings.Builder
	query.WriteString("SELECT " + strings.Join(querys, ","))
	fmt.Fprintf(&query, " FROM `%s`", table)
	if where != "" {
		query.WriteString(" WHERE " + where)
	}
	if len(sortBy) > 0 {
		query.WriteString(" ORDER BY " + getSortValue(sortBy[0]))
		sortBy = sortBy[1:]
		for _, v := range sortBy {
			query.WriteString(", " + getSortValue(v))
		}
	}
	if limit > 0 {
		fmt.Fprintf(&query, " LIMIT %d", limit)
	}
	rows, err := s.QueryContext(ctx, query.String(), conArgs...)
	if err != nil {
		return nil, convertSQLError(s.scheme, err)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return nil, convertSQLError(s.scheme, err)
	}
	return &DataRows{
		Rows:         rows,
		scheme:       s.scheme,
		dataType:     eleType,
		selectFields: make(map[string]bool),
		timeLoc:      s.location(),
	}, nil
}

// QueryContext executes a query that returns rows, typically a SELECT.
// The args are for any placeholder parameters in the query.
func (s *SQL) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if s.scheme == schemePostgres {
		query = postgres.ConvertSQL(query)
	}
	if s.tx != nil {
		return s.tx.QueryContext(ctx, query, args...)
	}
	return s.DB.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a query that is expected to return at most one row.
func (s *SQL) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if s.scheme == schemePostgres {
		query = postgres.ConvertSQL(query)
	}
	if s.tx != nil {
		return s.tx.QueryRowContext(ctx, query, args...)
	}
	return s.DB.QueryRowContext(ctx, query, args...)
}

func getSortValue(src string) string {
	orderValue := "ASC"
	if strings.HasPrefix(src, "-") {
		orderValue = "DESC"
		src = src[1:]
	}
	return fmt.Sprintf("`%s` %s", src, orderValue)
}

// Exist check if cond exist
func (s *SQL) Exist(ctx context.Context, table string, conds database.C) (bool, error) {
	// SELECT 1 rather than an id column: tables need no `_id` column for it.
	query := fmt.Sprintf("SELECT 1 FROM `%s`", table)
	where, conArgs, errWhere := s.where(conds)
	if errWhere = errors.Join(checkTable(table), errWhere); errWhere != nil {
		return false, errWhere
	}
	if where != "" {
		query += " WHERE " + where
	}
	query = fmt.Sprintf("SELECT EXISTS(%s);", query)
	var (
		row   = s.QueryRowContext(ctx, query, conArgs...)
		exist bool
		err   error
	)
	if s.scheme == schemePostgres {
		err = row.Scan(&exist)
	} else {
		var data int64
		err = row.Scan(&data)
		exist = data == 1
	}
	if err != nil {
		return false, convertSQLError(s.scheme, err)
	}
	return exist, nil
}

// Run a query by sql
func (s *SQL) Run(ctx context.Context, query string, args []any, arrayPtr any) error {
	valuePtr := reflect.ValueOf(arrayPtr)
	value := valuePtr.Elem()
	eleType := reflect.TypeOf(arrayPtr).Elem().Elem().Elem()
	sqlRows, err := s.QueryContext(ctx, query, args...)
	if err != nil {
		return convertSQLError(s.scheme, err)
	}
	if sqlRows.Err() != nil {
		return convertSQLError(s.scheme, err)
	}
	rows := &DataRows{
		Rows:         sqlRows,
		dataType:     eleType,
		scheme:       s.scheme,
		selectFields: make(map[string]bool),
		timeLoc:      s.location(),
	}
	defer func() {
		_ = rows.Close()
	}()
	for rows.Next() {
		rowData, errDecode := rows.Decode()
		if errDecode != nil {
			return errDecode
		}
		value = reflect.Append(value, reflect.ValueOf(rowData))
	}
	valuePtr.Elem().Set(value)
	return nil
}

// DataRows the data rows
type DataRows struct {
	*sql.Rows
	scheme       string
	dataType     reflect.Type
	selectFields map[string]bool
	timeLoc      *time.Location
}

// Close the data rows.
func (d *DataRows) Close() error {
	return d.Rows.Close()
}

// Decode the data rows.
func (d *DataRows) Decode() (any, error) {
	data := reflect.New(d.dataType).Interface()
	err := DecodeRow(d.scheme, d.Rows, d.selectFields, nil, d.timeLoc, data)
	return data, err
}

// DecodeWithID decode the rows with id.
func (d *DataRows) DecodeWithID() (data any, id int64, err error) {
	data = reflect.New(d.dataType).Interface()
	err = DecodeRow(d.scheme, d.Rows, d.selectFields, &id, d.timeLoc, data)
	if err != nil {
		return
	}
	return
}

func decodeExs(scheme string, exs []*EX, timeLoc *time.Location) error {
	for _, v := range exs {
		vString, ok := v.Holder.(*string)
		if !ok {
			continue
		}
		vs := *vString
		if vs == "" {
			continue
		}
		if v.IsJSON {
			sv := v.Field.Interface()
			st := reflect.TypeOf(sv)
			var newPtr reflect.Value
			if v.IsMap {
				newPtr = reflect.New(st)
			} else if v.IsSlice {
				newPtr = reflect.New(st)
				var err error
				if scheme == schemePostgres && len(vs) > 1 && vs[0] == '{' {
					eleKind := reflect.TypeOf(sv).Elem().Kind()
					if eleKind == reflect.String {
						vs, err = postgres.ScanArrayToJSON(vs)
						if err != nil {
							return fmt.Errorf("convert field %s to array error %w", st.Name(), err)
						}
					} else {
						vs = "[" + vs[1:len(vs)-1] + "]"
					}
				}
			} else {
				newPtr = reflect.New(st.Elem())
			}
			if err := codecs.Unmarshal([]byte(vs), newPtr.Interface()); err == nil {
				if v.IsMap {
					v.Field.Set(newPtr.Elem())
				} else if v.IsSlice {
					v.Field.Set(newPtr.Elem())
				} else {
					v.Field.Set(newPtr)
				}
			} else {
				return fmt.Errorf("error unmarshal %s for %w", vs, err)
			}
		} else if v.IsTime {
			parseLoc := timeLoc
			if scheme == schemeSQLite {
				parseLoc = time.UTC // see layoutTimeSQLite
			}
			t, err := parseSQLTime(vs, parseLoc)
			if err != nil || t.IsZero() {
				continue
			}
			switch v.Type {
			case timestampPtrType:
				ts := &timestamppb.Timestamp{Seconds: t.UTC().Unix()}
				v.Field.Set(reflect.ValueOf(ts))
			case timeType:
				if scheme == schemeSQLite && timeLoc != nil {
					t = t.In(timeLoc)
				}
				v.Field.Set(reflect.ValueOf(t))
			default:
				return fmt.Errorf("error time type %s", v.Type)
			}
		}
	}
	return nil
}

func parseSQLTime(src string, timeLoc *time.Location) (t time.Time, err error) {
	// "2006-01-02 15:04:05" with optional fractional seconds (the parser
	// accepts a fraction after the seconds even though the layout has none).
	if lenSrc := len(src); lenSrc >= lenLayoutDateTime && src[10] == ' ' {
		t, err = time.ParseInLocation(time.DateTime, src, timeLoc)
	} else if lenSrc < lenLayoutDateTime {
		t, err = time.ParseInLocation(time.DateOnly, src, timeLoc)
	} else {
		t, err = time.Parse(time.RFC3339, src)
	}
	return
}

// DecodeRow Decode rows
func DecodeRow(scheme string, row *sql.Rows, selectFields map[string]bool, id *int64,
	timeLoc *time.Location, data any,
) error {
	exs, _, args := TransformSQLDocument(data, false, selectFields)
	if id != nil {
		args = append([]any{id}, args...)
	}
	convertNullScanner(args)
	if err := row.Scan(args...); err != nil {
		return convertSQLError(scheme, err)
	}
	return decodeExs(scheme, exs, timeLoc)
}

// Delete delete data
func (s *SQL) Delete(ctx context.Context, table string, conds database.C) (int, error) {
	where, args, err := s.where(conds)
	if err = errors.Join(checkTable(table), err); err != nil {
		return 0, err
	}
	if where == "" {
		return 0, status.Errorf(codes.InvalidArgument, "delete %s: empty condition", table)
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE ", table) + where
	return s.ExecQuery(ctx, query, args...)
}

// ExecQuery query data
func (s *SQL) ExecQuery(ctx context.Context, query string, args ...any) (int, error) {
	var result sql.Result
	var err error
	// Compatible with non-MySQL databases
	if s.scheme == schemePostgres {
		query = postgres.ConvertSQL(query)
	}
	if s.tx != nil {
		result, err = s.tx.ExecContext(ctx, query, args...)
	} else {
		result, err = s.ExecContext(ctx, query, args...)
	}
	if err != nil {
		return 0, convertSQLError(s.scheme, err)
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}

func convertSQLError(scheme string, err error) error {
	code := codes.Unknown
	var msg string
	if ctxErr := database.ContextError(err); ctxErr != nil {
		return ctxErr
	} else if errors.Is(err, sql.ErrNoRows) {
		code = codes.NotFound
		msg = "record not found"
	} else {
		switch scheme {
		case schemeMysql:
			return mysql.ConvertError(err)
		case schemePostgres:
			return postgres.ConvertError(err)
		case schemeSQLite:
			return sqlite.ConvertError(err)
		}
	}
	return status.Error(code, msg)
}

// DeleteOne delete one data
func (s *SQL) DeleteOne(ctx context.Context, table string, conds database.C) (count int, err error) {
	return s.Delete(ctx, table, conds)
}

// Counters. The contract shared by the backends is spelled out, and tested,
// in database/dbtest (testCounters). The counter table has the columns
// project, key and count with a unique key on (project, key);
// EnsureCounterTable creates it.

// addToCounter adds delta to an existing counter and reports whether there
// was one.
func (s *SQL) addToCounter(ctx context.Context, counterTable, key string, delta int64) (bool, error) {
	query := fmt.Sprintf("UPDATE `%s` SET count = count + ? WHERE ", counterTable)
	args := []any{delta}
	if s.project != "" {
		query += queryProject
		args = append(args, s.project)
	}
	n, err := s.ExecQuery(ctx, query+queryKey, append(args, key)...)
	return n > 0, err
}

// IncrCounter adds count to a counter. A counter that does not exist yet
// becomes start+count-1: start is the value the first increment of 1 yields.
func (s *SQL) IncrCounter(ctx context.Context, counterTable, key string, start int64, count int64) error {
	if err := checkTable(counterTable); err != nil {
		return err
	}
	if found, err := s.addToCounter(ctx, counterTable, key, count); err != nil || found {
		return err
	}
	// Create the counter. Another caller may do the same at this moment; the
	// unique key decides who creates it and the other one adds to it.
	columns, args := "`key`,count", []any{key, start + count - 1}
	if s.project != "" {
		columns, args = queryFieldProject+columns, append([]any{s.project}, args...)
	}
	insert := fmt.Sprintf("INSERT INTO `%s` (%s) VALUES (%s) ", counterTable, columns,
		strings.TrimSuffix(strings.Repeat("?,", len(args)), ","))
	switch s.scheme {
	case schemePostgres:
		// DO UPDATE would need the columns of the unique key spelled out.
		created, err := s.ExecQuery(ctx, insert+"ON CONFLICT DO NOTHING", args...)
		if err != nil || created > 0 {
			return err
		}
		_, err = s.addToCounter(ctx, counterTable, key, count)
		return err
	case schemeSQLite:
		insert += "ON CONFLICT DO UPDATE SET count = count + ?"
	default:
		insert += "ON DUPLICATE KEY UPDATE count = count + ?"
	}
	_, err := s.ExecQuery(ctx, insert, append(args, count)...)
	return err
}

// DecrCounter subtracts count from a counter. A counter that does not exist
// is left alone; one that exists may reach zero and go below it.
func (s *SQL) DecrCounter(ctx context.Context, counterTable, key string, count int64) error {
	if err := checkTable(counterTable); err != nil {
		return err
	}
	_, err := s.addToCounter(ctx, counterTable, key, -count)
	return err
}

// counterRow is the model of a counter table.
type counterRow struct {
	Key   string `json:"key"`
	Count int64  `json:"count" sql:"notnull"`
}

// EnsureCounterTable creates the table IncrCounter, DecrCounter and
// GetCounter work on when it does not exist: the columns project, key and
// count, with (project, key) as the primary key.
func (s *SQL) EnsureCounterTable(ctx context.Context, counterTable string) error {
	return s.EnsureTable(ctx, &counterRow{}, WithTableName(counterTable), WithPrimaryKey("key"), WithProjectColumn())
}

// GetCounter returns the value of a counter; a counter that does not exist
// reads 0.
func (s *SQL) GetCounter(ctx context.Context, counterTable, key string) (int64, error) {
	if err := checkTable(counterTable); err != nil {
		return 0, err
	}
	query := fmt.Sprintf("SELECT count FROM `%s` WHERE ", counterTable)
	var args []any
	if s.project != "" {
		query += queryProject
		args = append(args, s.project)
	}
	query += queryKey
	args = append(args, key)
	var count int64
	err := s.QueryRowContext(ctx, query, args...).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, convertSQLError(s.scheme, err)
	}
	return count, nil
}
