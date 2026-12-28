package sql

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"regexp"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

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
	queryFieldProject = "`project`,"
	limit1            = " LIMIT 1"
	lenLayoutDateTime = len(time.DateTime)
)

var (
	timeType         = reflect.TypeFor[time.Time]()
	timePtrType      = reflect.TypeFor[*time.Time]()
	timestampPtrType = reflect.TypeFor[*timestamppb.Timestamp]()
	boolPtrType      = reflect.TypeFor[*wrapperspb.BoolValue]()
)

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
		var err error
		if doc, err = columnsOf(s.scheme, d, keepEmpty); err != nil {
			return 0, err
		}
	}
	if err := errors.Join(checkTable(table), checkSet(doc)); err != nil {
		return 0, err
	}
	querySet, args, err := convertDocsToSet(s.scheme, s.compactMode, table, doc)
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
		return s.replace(ctx, table, indexKeysMap, docs)
	}
	errResp := &database.BulkError{}
	dataLen := data.Len()
	if dataLen == 0 {
		return 0, errors.New("no insert data found")
	}
	for i := range dataLen {
		// TODO: performance optimization
		n, err := s.replace(ctx, table, indexKeysMap, data.Index(i).Interface())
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

// replace writes data over the records with the same values in the index keys, and
// returns how many they are. MySQL leaves out those that already are what data says,
// so when it answers that there is none, they are counted.
func (s *SQL) replace(ctx context.Context, table string, indexKeysMap map[string]int, data any) (int, error) {
	conds, doc, err := s.getFilterByIndexKeys(table, indexKeysMap, data)
	if err != nil {
		return 0, err
	}
	n, err := s.update(ctx, table, conds, doc, true)
	if err != nil || n > 0 || s.scheme != schemeMysql {
		return n, err
	}
	there, err := s.Count(ctx, table, conds)
	return int(there), err
}

func (s *SQL) getFilterByIndexKeys(table string, indexKeysMap map[string]int, data any) (database.C, database.D, error) {
	doc, err := columnsOf(s.scheme, data, true)
	if err != nil {
		return nil, nil, err
	}
	conds := make(database.C, len(indexKeysMap))
	for _, field := range doc {
		i, ok := indexKeysMap[field.Key]
		if !ok {
			continue
		}
		if field.Value == nil {
			// It would find every record that has none.
			return nil, nil, status.Errorf(codes.InvalidArgument, "replace %s: the record has no value in %s", table, field.Key)
		}
		conds[i] = database.CE{Key: field.Key, Value: field.Value}
	}
	return conds, doc, nil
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
	query += limit1 + s.lockSQL()
	row := s.QueryRowContext(ctx, query, conArgs...)
	if err := row.Err(); err != nil {
		return s.failure(ctx, err)
	}
	convertNullScanner(args)
	if err := row.Scan(args...); err != nil {
		return s.failure(ctx, err)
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
	return s.collectRows(ctx, rows, arryPtr)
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
func (s *SQL) collectRows(ctx context.Context, rows *DataRows, arrayPtr any) error {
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
	if err := rows.Err(); err != nil {
		return s.failure(ctx, err)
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
		return 0, s.failure(ctx, err)
	}
	return count, nil
}

// FindRows find rows data
func (s *SQL) FindRows(ctx context.Context, table string, conds database.C, sortBy []string,
	limit int, data any,
) (database.Row, error) {
	rows, err := s.findRows(ctx, table, conds, sortBy, limit, reflect.TypeOf(data).Elem())
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// findRows find rows data
func (s *SQL) findRows(ctx context.Context, table string, conds database.C,
	sortBy []string, limit int, eleType reflect.Type,
) (*DataRows, error) {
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
) (*DataRows, error) {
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
	query.WriteString(s.lockSQL())
	rows, err := s.QueryContext(ctx, query.String(), conArgs...)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return nil, s.failure(ctx, err)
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
		return false, s.failure(ctx, err)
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
		return s.failure(ctx, err)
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
	if err := rows.Err(); err != nil {
		return s.failure(ctx, err)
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

// Close the data rows. When something has ended them early, it returns that error:
// Next says only that no more records come.
func (d *DataRows) Close() error {
	if err := cmp.Or(d.Err(), d.Rows.Close()); err != nil {
		return convertSQLError(d.scheme, err)
	}
	return nil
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
			if v.IsSlice && !isBytes(v.Type) && scheme == schemePostgres && len(vs) > 1 && vs[0] == '{' {
				switch v.Type.Elem().Kind() {
				case reflect.String:
					var err error
					if vs, err = postgres.ScanArrayToJSON(vs); err != nil {
						return unreadable(v, err)
					}
				case reflect.Bool:
					vs = strings.NewReplacer("{", "[", "}", "]", "t", "true", "f", "false").Replace(vs)
				default:
					vs = "[" + vs[1:len(vs)-1] + "]"
				}
			}
			isPointer := v.Kind == reflect.Pointer
			t := v.Type
			if isPointer {
				t = t.Elem()
			}
			value := reflect.New(t)
			if err := codecs.Unmarshal([]byte(vs), value.Interface()); err != nil {
				return unreadable(v, err)
			}
			if !isPointer {
				value = value.Elem()
			}
			v.Field.Set(value)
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
			case timeType, timePtrType:
				if scheme == schemeSQLite && timeLoc != nil {
					t = t.In(timeLoc)
				}
				if v.Type == timePtrType {
					v.Field.Set(reflect.ValueOf(&t))
				} else {
					v.Field.Set(reflect.ValueOf(t))
				}
			default:
				return fmt.Errorf("error time type %s", v.Type)
			}
		}
	}
	return nil
}

// place is how the parser of protobuf says where it has stopped.
var place = regexp.MustCompile(`\(line \d+:\d+\)`)

// unreadable is the error for a column that holds something else than its field. A
// parser quotes what it cannot read, or the key of a map on the way there: somebody's
// data, and no matter of a log. So there is only the place.
func unreadable(v *EX, err error) error {
	at := place.FindString(err.Error())
	if e, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		at = fmt.Sprintf("(byte %d)", e.Offset)
	} else if e, ok := errors.AsType[*json.SyntaxError](err); ok {
		at = fmt.Sprintf("(byte %d)", e.Offset)
	}
	return errors.New(strings.TrimSpace(fmt.Sprintf("column %s: unreadable as %s %s", v.name, v.Type, at)))
}

func parseSQLTime(src string, timeLoc *time.Location) (t time.Time, err error) {
	src = strings.Trim(src, `"`) // a column of text or JSON has a *time.Time of old as JSON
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
	result, err := s.exec(ctx, query, args...)
	if err != nil {
		return 0, s.failure(ctx, err)
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}

// exec runs a statement in the transaction of the handle, if it has one.
func (s *SQL) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	// Compatible with non-MySQL databases
	if s.scheme == schemePostgres {
		query = postgres.ConvertSQL(query)
	}
	if s.tx != nil {
		return s.tx.ExecContext(ctx, query, args...)
	}
	return s.ExecContext(ctx, query, args...)
}

// failure is the error of a call. When ctx has ended, a server that was asked to stop
// says only that the statement was canceled, and database/sql, which has rolled the
// transaction back, that it is over.
func (s *SQL) failure(ctx context.Context, err error) error {
	over := errors.Is(err, sql.ErrTxDone)
	err = convertSQLError(s.scheme, err)
	if ended := database.ContextError(ctx.Err()); ended != nil && (over || status.Code(err) == codes.DeadlineExceeded) {
		return ended
	}
	return err
}

// isDisconnected reports whether err is about the connection. The drivers say
// ErrBadConn also for what a server has said last: that it shuts down. io.EOF is a
// connection that was taken and ended before the server said a word, as by a proxy
// that has no server behind it.
func isDisconnected(err error) bool {
	_, isNet := errors.AsType[net.Error](err)
	return isNet || errors.Is(err, driver.ErrBadConn) || errors.Is(err, gomysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func convertSQLError(scheme string, err error) error {
	code := codes.Unknown
	var msg string
	if ctxErr := database.ContextError(err); ctxErr != nil {
		return ctxErr
	} else if errors.Is(err, sql.ErrNoRows) {
		code = codes.NotFound
		msg = "record not found"
	} else if isDisconnected(err) {
		return status.Error(codes.Unavailable, "db "+err.Error())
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
		return 0, s.failure(ctx, err)
	}
	return count, nil
}
