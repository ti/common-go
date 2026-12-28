package sql

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/mongo/codecs"
)

// incSQL adds to a number. NULL + 1 would be NULL.
const incSQL = "COALESCE(%[1]s, 0) + ?"

// sqliteList is the list in a column of SQLite. Without a list there is NULL, the
// null of JSON or, in a text column, nothing.
const sqliteList = "COALESCE(NULLIF(NULLIF(%[1]s, ''), 'null'), '[]')"

// changeExprs are the values of SET column = ... for the changes, by dialect:
// %[1]s is the column, each ? the operand. As for Contains, a list is an array on
// PostgreSQL, and JSON on MySQL and SQLite. A list that does not change is
// written as it is.
var changeExprs = map[string]map[database.ChangeOp]string{
	schemePostgres: {
		database.OpInc:      incSQL,
		database.OpAddToSet: "CASE WHEN ? = ANY(%[1]s) THEN %[1]s ELSE array_append(%[1]s, ?) END",
		database.OpPull:     "array_remove(%[1]s, ?)",
	},
	schemeMysql: {
		database.OpInc: incSQL,
		// The null of JSON is what ReplaceOne writes for no list.
		database.OpAddToSet: "IF(JSON_CONTAINS(%[1]s, ?), %[1]s," +
			" JSON_MERGE_PRESERVE(IF(COALESCE(JSON_TYPE(%[1]s), 'NULL') = 'NULL', '[]', %[1]s), ?))",
		database.OpPull: "IF(JSON_CONTAINS(%[1]s, ?), (SELECT COALESCE(JSON_ARRAYAGG(v), JSON_ARRAY())" +
			" FROM JSON_TABLE(%[1]s, '$[*]' COLUMNS (v JSON PATH '$')) AS list WHERE NOT JSON_CONTAINS(v, ?)), %[1]s)",
	},
	schemeSQLite: {
		database.OpInc: incSQL,
		database.OpAddToSet: "CASE WHEN EXISTS (SELECT 1 FROM json_each(" + sqliteList + ") WHERE value = ?)" +
			" THEN %[1]s ELSE json_insert(" + sqliteList + ", '$[#]', ?) END",
		database.OpPull: "CASE WHEN EXISTS (SELECT 1 FROM json_each(" + sqliteList + ") WHERE value = ?)" +
			" THEN (SELECT json_group_array(json(%[1]s -> fullkey) ORDER BY key) FROM json_each(%[1]s) WHERE value IS NOT ?)" +
			" ELSE %[1]s END",
	},
}

// removalExprs are the values of SET column = ... for the update key "-list[*].field",
// by dialect: the list without the objects whose field is the operand, both of them as
// a text. %[1]s is the column, %[2]s the field.
var removalExprs = map[string]string{
	// To MariaDB what comes out of JSON_TABLE is a text, and only the result of a
	// function for JSON is JSON.
	schemeMysql: "IF(JSON_TYPE(%[1]s) = 'ARRAY', (SELECT COALESCE(JSON_ARRAYAGG(JSON_EXTRACT(v, '$')), JSON_ARRAY())" +
		" FROM JSON_TABLE(%[1]s, '$[*]' COLUMNS (v JSON PATH '$')) AS list" +
		" WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(v, '$.%[2]s')) COLLATE utf8mb4_bin <> ?, TRUE)), %[1]s)",
	schemeSQLite: "(SELECT json_group_array(json(CASE WHEN type IN ('object', 'array') THEN value ELSE json_quote(value) END))" +
		" FROM json_each(%[1]s) WHERE CASE WHEN type = 'object' THEN CAST(json_extract(value, '$.%[2]s') AS TEXT) END IS NOT ?)",
}

// changeSQL is the value of SET column = ... for a change, which the server
// works out from the value that the column has. The column is named with its table:
// in an upsert it could also be the one of the record that was not inserted.
func changeSQL(scheme string, compact bool, table, column string, change database.Change) (string, []any, error) {
	refused := func(why string) (string, []any, error) {
		return "", nil, status.Errorf(codes.InvalidArgument, "%s: %s on %s: %s", column, change, scheme, why)
	}
	expr := changeExprs[scheme][change.Op()]
	list := change.Op() != database.OpInc
	switch {
	case !identRE.MatchString(column):
		return refused("only a whole column can be changed")
	case expr == "":
		return refused("not supported")
	case scheme == schemeMysql && list && compact:
		return refused("not supported with the option compact")
	}
	operand := change.Operand()
	if list {
		text, member, err := listMember(operand)
		if err != nil {
			return refused(err.Error())
		}
		if operand = member; scheme == schemeMysql {
			operand = text
		}
	}
	return fmt.Sprintf(expr, "`"+table+"`.`"+column+"`"), slices.Repeat([]any{operand}, strings.Count(expr, "?")), nil
}

// listMember is a member as a list in a column holds it: as JSON, and as the
// plain value that this is. Lists are written as JSON (see marshal), which a type
// can define for itself.
func listMember(v any) (text string, plain any, err error) {
	data, err := codecs.Marshal(v)
	if err != nil {
		return "", nil, err
	}
	text = string(data)
	if data[0] == '"' {
		var s string
		err = json.Unmarshal(data, &s)
		return text, s, err
	}
	switch text {
	case "null":
		return text, nil, nil
	case "true", "false":
		return text, text == "true", nil
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return text, n, nil
	}
	if n, err := strconv.ParseUint(text, 10, 64); err == nil {
		return text, n, nil
	}
	f, err := strconv.ParseFloat(text, 64)
	return text, f, err
}
