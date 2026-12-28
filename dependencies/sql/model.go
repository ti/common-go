package sql

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

// GenerateScheme returns a MySQL CREATE TABLE statement for data, with an
// `_id` and a `project` column.
//
// Deprecated: use CreateTableSQL or (*SQL).EnsureTable, which know the three
// dialects, keys and indexes (with WithAutoID and WithProjectColumn for the
// same two columns).
func GenerateScheme(table string, data any) string {
	var scheme strings.Builder
	fmt.Fprintf(&scheme, "create table %s \n("+
		"\t`_id`\t\tbigint unsigned auto_increment,\n"+
		"\t`project`\tCHAR(64)\tnot null,\n", table)
	docs := TransformScheme(data)
	for _, v := range docs {
		fmt.Fprintf(&scheme, "\t`%s`\t\t%s,\n", v.Key, v.Value)
	}
	fmt.Fprintf(&scheme, "\tKEY(`project`),\n\tconstraint %s_pk primary key (_id)\n);", table)
	return scheme.String()
}

// GenerateDBScheme gen scheme
func GenerateDBScheme(database string) string {
	return "CREATE DATABASE IF NOT EXISTS " + database + ";"
}

// GenerateIndexScheme gen scheme
func GenerateIndexScheme(table string, field []string, unique, reverOrder bool) string {
	indexName := strings.Join(field, "_")
	if i := strings.Index(indexName, "["); i > 0 {
		indexName = indexName[0:i] + indexName[i+3:]
	}
	for i, v := range field {
		if strings.Contains(v, "[") {
			field[i] = generateArrayIndexScheme(v)
		} else if strings.Contains(v, ".") {
			field[i] = generateJSONKeyIndexScheme(v)
		} else {
			field[i] = "`" + v + "`"
		}
	}
	indexValue := strings.Join(field, ",")
	if reverOrder {
		indexValue += " DESC"
	}
	tpl := "CREATE%s INDEX `%s` ON %s (%s);"
	uniqueArgs := " UNIQUE"
	if !unique {
		uniqueArgs = ""
	}
	return fmt.Sprintf(tpl, uniqueArgs, indexName, table, indexValue)
}

// generateArrayIndexScheme generate array index scheme, for exp: data[*].id
func generateArrayIndexScheme(field string) string {
	dot := strings.Index(field, ".")
	subArrayIndex := strings.Index(field, "[")
	if dot < 0 || subArrayIndex < 0 {
		return ""
	}
	jsonKey := field[0:subArrayIndex]
	jsonSubKey := field[dot+1:]
	// for an exp: `CREATE INDEX myidx ON test.account ( (CAST(`groups`->'$[*].id' AS CHAR(64) ARRAY)) );`
	// in mysql: `SELECT * FROM test.account WHERE 'role' MEMBER OF(`groups`->'$[*].id');`
	// in simple way: `SELECT * FROM  test.account WHERE JSON_CONTAINS(`groups`->'$[*].id', CAST('["role"]' AS JSON));`
	// `ALTER TABLE test.account ADD groups_ids json GENERATED`
	// ALWAYS AS ( CAST(`groups`->'$[*].id' AS CHAR(64) ARRAY) ) VIRTUAL;
	// EXPLAIN SELECT * FROM test.account WHERE  `project` = 'xbase' AND 'role' MEMBER OF(`groups`->'$[*].id');
	return fmt.Sprintf("(cast(json_extract(`%s`, '$[*].%s') as char(64) array))", jsonKey, jsonSubKey)
}

// generateJSONKeyIndexScheme generate array index scheme
func generateJSONKeyIndexScheme(field string) string {
	fields := strings.Split(field, ".")
	// mysql not support unique index
	if len(fields) != 2 {
		return ""
	}
	// EXPLAIN SELECT * from auth.account WHERE `groups`->'$.id' = '222';
	return fmt.Sprintf("(JSON_VALUE(`%s`, '$.%s' RETURNING CHAR(64)))", fields[0], fields[1])
}

// GenerateAutoExpScheme gen scheme
func GenerateAutoExpScheme(dbName, table, expiriedAtField string) string {
	query := GenerateIndexScheme(table, []string{expiriedAtField}, false, false)
	query += "\n"
	tpl := `CREATE EVENT IF NOT EXISTS exp_%s_%s
	ON SCHEDULE
	EVERY 1 DAY
	DO
	BEGIN
	DELETE FROM %s.%s WHERE %s < NOW();
	END;`
	query += fmt.Sprintf(tpl, dbName, table, dbName, table, expiriedAtField)
	return query
}

// TransformScheme lists the columns of a struct with MySQL types.
//
// Deprecated: use CreateTableSQL.
func TransformScheme(ptrVal any) database.D {
	v := reflect.ValueOf(ptrVal).Elem()
	t := v.Type()
	var docs database.D
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		sfv := v.Field(i)
		if sf.Anonymous {
			sv := sfv.Interface()
			if sfv.IsNil() {
				sv = reflect.New(reflect.TypeOf(sv).Elem()).Interface()
			}
			docs = append(docs, TransformScheme(sv)...)
			continue
		}
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if tag == "" {
			tag = strings.ToLower(sf.Name)
		} else {
			tag, _, _ = strings.Cut(tag, ",")
		}
		ft := sf.Type
		e := database.E{
			Key: tag,
		}
		switch ft.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Array, reflect.Map, reflect.Struct, reflect.Slice:
			if ft == timestampPtrType || ft == timeType {
				e.Value = "datetime(6)"
			} else {
				e.Value = "json"
			}
		case reflect.Bool:
			e.Value = "bool"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8,
			reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			e.Value = "int"
		case reflect.Float32, reflect.Float64:
			e.Value = "float"
		case reflect.String:
			e.Value = "CHAR(64)"
		default:
			e.Value = ft.Kind()
		}
		docs = append(docs, e)
	}
	return docs
}

// convertDocsToSet is what follows SET in a statement that changes records of table.
func convertDocsToSet(scheme string, compact bool, table string, d database.D) (query string, args []any, err error) {
	var cond string
	for i, v := range d {
		if i > 0 {
			cond = ", "
		}
		if isNil(v.Value) {
			query += fmt.Sprintf("%s`%s` = ? ", cond, v.Key)
			args = append(args, nil)
			continue
		}
		if change, ok := v.Value.(database.Change); ok {
			expr, values, err := changeSQL(scheme, compact, table, v.Key, change)
			if err != nil {
				return "", nil, err
			}
			query += fmt.Sprintf("%s`%s` = %s ", cond, v.Key, expr)
			args = append(args, values...)
			continue
		}
		// add: set -key[*].subKey='test'
		if strings.HasPrefix(v.Key, "-") {
			dot := strings.Index(v.Key, ".")
			subArrayIndex := strings.Index(v.Key, "[")
			if dot < 0 || subArrayIndex < 0 {
				return "", nil, status.Errorf(codes.InvalidArgument, "update key %q: want -list[*].field", v.Key)
			}
			jsonKey := v.Key[1:subArrayIndex]
			jsonSubKey := v.Key[dot+1:]
			v.Key = jsonKey
			// for exp: UPDATE test.account SET `groups` = JSON_REMOVE(`groups`,
			// JSON_UNQUOTE(JSON_SEARCH(JSON_EXTRACT(`groups` ,'$[*].id'), 'one', '2333'))) WHERE `sub` = 'xx_1';
			// The searched value is a bound parameter (it used to be pasted
			// into the statement).
			expr := fmt.Sprintf("JSON_REMOVE(`%s`, JSON_UNQUOTE(JSON_SEARCH(JSON_EXTRACT(`%s` ,'$[*].%s'), 'one', ?)))",
				jsonKey, jsonKey, jsonSubKey)
			if scheme == schemeSQLite {
				expr = sqliteArrayRemove(jsonKey, jsonSubKey)
			}
			query += fmt.Sprintf("%s`%s` = %s ", cond, jsonKey, expr)
			args = append(args, fmt.Sprint(v.Value))
			continue
		}
		sf := reflect.ValueOf(v.Value)
		if !jsonKinds[sf.Kind()] {
			query += fmt.Sprintf("%s`%s` = ? ", cond, v.Key)
			args = append(args, v.Value)
			continue
		}
		query += fmt.Sprintf("%s`%s` = ? ", cond, v.Key)
		if t, ok := asTime(v.Value); ok {
			args = append(args, t)
			continue
		}
		jsonBytes, err := marshal(scheme, v.Value)
		if err != nil {
			return "", nil, status.Errorf(codes.InvalidArgument, "%s: %s", v.Key, err)
		}
		args = append(args, string(jsonBytes))
	}
	return query, args, nil
}

// isNil reports whether v is NULL to a database: nil, or a pointer to nothing.
func isNil(v any) bool {
	rv := reflect.ValueOf(v)
	return !rv.IsValid() || rv.Kind() == reflect.Pointer && rv.IsNil()
}

// asTime is v as the time that a column holds, if it is one. A Timestamp is stored
// to the second.
func asTime(v any) (t time.Time, ok bool) {
	switch v := v.(type) {
	case time.Time:
		return v, true
	case *time.Time:
		if v != nil {
			return *v, true
		}
	case *timestamppb.Timestamp:
		if v != nil {
			return time.Unix(v.Seconds, 0), true
		}
	}
	return t, false
}

func tidySQLConds(conds database.C, compactMode bool) (query string, args []any) {
	for i, v := range conds {
		condQuery := tidySQLCond(v, compactMode)
		if i > 0 {
			query += queryAnd
		}
		query += condQuery + " "
		if v.C == database.In || v.C == database.Nin {
			data := reflect.ValueOf(v.Value)
			for i := range data.Len() {
				args = append(args, data.Index(i).Interface())
			}
		} else {
			args = append(args, v.Value)
		}
	}
	return
}

// tidySQLConn support test=1 or test.id=1 or test[*].id = 1
func tidySQLCond(cond database.CE, compactMode bool) string {
	key := cond.Key
	i := strings.Index(key, ".")
	condition := conditionMap[cond.C]
	if i <= 0 {
		if cond.C == database.In || cond.C == database.Nin {
			data := reflect.ValueOf(cond.Value)
			n := data.Len()
			var holder strings.Builder
			holder.WriteString("?")
			for j := 1; j < n; j++ {
				holder.WriteString(",?")
			}
			return fmt.Sprintf("`%s` %s (%s)", key, condition, holder.String())
		}
		return fmt.Sprintf("`%s` %s ?", key, condition)
	}
	jsonKey := key[0:i]
	jsonSubKey := key[i+1:]
	subArrayIndex := strings.Index(jsonKey, "[")
	if subArrayIndex < 0 {
		if compactMode {
			return fmt.Sprintf("JSON_SEARCH(json_extract(`%s`,'$.%s'), 'one', ?) is not null", jsonKey, jsonSubKey)
		}
		return fmt.Sprintf("`%s`->'$.%s' %s ?", jsonKey, jsonSubKey, condition)
	}
	jsonKey = jsonKey[0:subArrayIndex]
	queryDot := "."
	if jsonSubKey == "" {
		queryDot = ""
	}
	if compactMode {
		if queryDot == "" {
			return fmt.Sprintf("JSON_CONTAINS(`%s`, '?', '$')", jsonKey)
		}
		// same as MariaDB: JSON_CONTAINS(json_extract(`groups`,'$[*].id'), '"?"', '$');
		// same as Mysql: JSON_CONTAINS(`groups`->'$[*].id', '"?"');
		return fmt.Sprintf("JSON_SEARCH(json_extract(`%s`,'$[*]%s%s'), 'one', ?) is not null", jsonKey, queryDot, jsonSubKey)
	}
	return fmt.Sprintf("? MEMBER OF(`%s`->'$[*]%s%s')", jsonKey, queryDot, jsonSubKey)
}

var jsonKinds = map[reflect.Kind]bool{
	reflect.Array:     true,
	reflect.Slice:     true,
	reflect.Interface: true,
	reflect.Pointer:   true,
	reflect.Map:       true,
	reflect.Struct:    true,
}

var conditionMap = map[database.Condition]string{
	database.Eq:  "=",
	database.Ne:  "!=",
	database.Lt:  "<",
	database.Lte: "<=",
	database.Gt:  ">",
	database.Gte: ">=",
	database.In:  "IN",
	database.Nin: "NOT IN",
}
