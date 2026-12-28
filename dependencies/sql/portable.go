package sql

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/sql/adapters/postgres"
	"github.com/ti/common-go/dependencies/sql/migrate"
)

var (
	_ database.KeysetFinder  = (*SQL)(nil)
	_ database.Upserter      = (*SQL)(nil)
	_ database.Locker        = (*SQL)(nil)
	_ database.Indexer       = (*SQL)(nil)
	_ database.HealthChecker = (*SQL)(nil)
	_ database.SystemNamer   = (*SQL)(nil)
)

// location is the time zone times are written and read in.
func (s *SQL) location() *time.Location {
	if s.loc == nil {
		//nolint:gosmopolitan // the documented default of the loc option
		return time.Local
	}
	return s.loc
}

// Time values are sent as text with microsecond precision, in the zone of the
// handle. PostgreSQL also gets the UTC offset, which timestamptz columns use
// and plain timestamp columns ignore; MySQL DATETIME has no zone.
//
// SQLite has no time type: a time is a text value, compared as text. It is
// therefore always written in UTC with a fixed width, whatever the loc
// option says (loc only sets the zone of the values read back), which keeps
// comparisons, ORDER BY and SQLite's own date functions correct.
const (
	layoutTimeMySQL    = "2006-01-02 15:04:05.999999"
	layoutTimePostgres = "2006-01-02 15:04:05.999999Z07:00"
	layoutTimeSQLite   = "2006-01-02 15:04:05.000000"
)

func formatTime(scheme string, t time.Time, loc *time.Location) string {
	if loc == nil {
		//nolint:gosmopolitan // the documented default of the loc option
		loc = time.Local
	}
	switch scheme {
	case schemePostgres:
		return t.In(loc).Format(layoutTimePostgres)
	case schemeSQLite:
		return t.UTC().Format(layoutTimeSQLite)
	}
	return t.In(loc).Format(layoutTimeMySQL)
}

// timeArgs formats the times among the arguments like Insert does, so that a value
// compares equal to itself whether it was inserted, updated or used in a
// condition.
func (s *SQL) timeArgs(args []any) []any {
	for i, a := range args {
		if t, ok := asTime(a); ok {
			args[i] = formatTime(s.scheme, t, s.location())
		}
	}
	return args
}

// where builds the body of a WHERE clause (without the keyword) from the
// project of the handle and the conditions. It is empty when there is
// neither. Every value is a bound parameter; every key is checked (ident.go).
func (s *SQL) where(conds database.C) (string, []any, error) {
	return s.whereMode(conds, s.compactMode)
}

// whereMode is where with an explicit choice of the MariaDB-compatible
// forms. The page and stream queries have always used the standard forms.
func (s *SQL) whereMode(conds database.C, compact bool) (string, []any, error) {
	where, args, err := buildWhere(s.scheme, s.project, conds, compact)
	if err != nil {
		return "", nil, err
	}
	return where, s.timeArgs(args), nil
}

// buildWhere is the one place a condition list becomes SQL text: CRUD, keyset,
// page and stream queries all go through it.
func buildWhere(scheme, project string, conds database.C, compact bool) (string, []any, error) {
	var (
		parts []string
		args  []any
	)
	if err := checkConds(conds); err != nil {
		return "", nil, err
	}
	if project != "" {
		parts = append(parts, "`project` = ?")
		args = append(args, project)
	}
	for _, c := range conds {
		if alternatives, ok := c.Alternatives(); ok {
			q, a, err := anyOfSQL(scheme, alternatives, compact)
			if err != nil {
				return "", nil, err
			}
			parts = append(parts, q)
			args = append(args, a...)
			continue
		}
		q, a, err := condSQL(scheme, c, compact)
		if err != nil {
			return "", nil, err
		}
		parts, args = append(parts, q), append(args, a...)
	}
	return strings.Join(parts, queryJoinAnd), args, nil
}

// condSQL is the predicate for one condition that is not AnyOf.
func condSQL(scheme string, c database.CE, compact bool) (string, []any, error) {
	switch c.C {
	case database.Contains, database.ContainsAll, database.ContainsAny:
		return containsSQL(scheme, c)
	case database.In, database.Nin:
		v := reflect.ValueOf(c.Value)
		if !v.IsValid() || (v.Kind() != reflect.Slice && v.Kind() != reflect.Array) {
			return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: In/Nin need a slice", c.Key)
		}
		values := make([]any, 0, v.Len())
		for i := range v.Len() {
			if value := v.Index(i).Interface(); !isNil(value) {
				values = append(values, value)
			}
		}
		c.Value = values
		// Nothing is IN (NULL), and nothing is NOT IN (NULL) either.
		if len(values) < v.Len() {
			if c.C == database.In {
				return anyOfSQL(scheme, []database.C{{c}, {{Key: c.Key}}}, compact)
			}
			return buildWhere(scheme, "", database.C{c, {Key: c.Key, C: database.Ne}}, compact)
		}
		// "in the empty set" is false and "not in the empty set" is true;
		// `IN ()` is a syntax error.
		if len(values) == 0 {
			return map[bool]string{true: "1 = 0", false: "1 = 1"}[c.C == database.In], nil, nil
		}
	}
	if strings.Contains(c.Key, ".") {
		return pathSQL(scheme, c, compact)
	}
	// Nothing is = NULL, nor != NULL.
	if isNil(c.Value) && (c.C == database.Eq || c.C == database.Ne) {
		return "`" + c.Key + "`" + isNullSQL[c.C], nil, nil
	}
	op, args := compareSQL(c)
	return "`" + c.Key + "`" + op, args, nil
}

var isNullSQL = map[database.Condition]string{database.Eq: " IS NULL", database.Ne: " IS NOT NULL"}

// compareSQL is what follows the left side of a comparison. The values of In and Nin
// are at least one, as condSQL gives them.
func compareSQL(c database.CE) (string, []any) {
	if c.C != database.In && c.C != database.Nin {
		return " " + conditionMap[c.C] + " ?", []any{c.Value}
	}
	values := c.Value.([]any)
	return " " + conditionMap[c.C] + " (" + strings.TrimSuffix(strings.Repeat("?,", len(values)), ",") + ")", values
}

// pathSQL is a condition on a value inside a JSON column: on a field of the object
// that it holds (a.b), on one of the objects of its list, whichever it is (a[*].b),
// or on the one at a place (a[2].b).
func pathSQL(scheme string, c database.CE, compact bool) (string, []any, error) {
	column, field, _ := strings.Cut(c.Key, ".")
	column, place, inList := strings.Cut(column, "[")
	path := "$"
	if inList {
		path += "[" + place
	}
	if field != "" {
		path += "." + field
	}
	value, anyOne := fmt.Sprintf("JSON_EXTRACT(`%s`, '%s')", column, path), place == "*]"
	op, args := compareSQL(c)
	switch noValue := isNil(c.Value) && (c.C == database.Eq || c.C == database.Ne); {
	case scheme == schemePostgres:
		return "", nil, status.Errorf(codes.Unimplemented, "condition on %s: a value inside a column on postgres", c.Key)
	case slices.ContainsFunc(args, func(v any) bool { _, ok := asTime(v); return ok }):
		// In JSON a time is a text with a zone of its own, so the order is not that of times.
		return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: a time inside a column on %s", c.Key, scheme)
	case noValue && anyOne:
		return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: nil inside a list", c.Key)
	case noValue && scheme == schemeSQLite:
		return value + isNullSQL[c.C], nil, nil
	case noValue: // the null of JSON is no NULL
		return "NULLIF(JSON_TYPE(" + value + "), 'NULL')" + isNullSQL[c.C], nil, nil
	case scheme == schemeSQLite:
		if !anyOne {
			return value + op, args, nil
		}
		member := "value"
		if field != "" {
			member = "json_extract(value, '$." + field + "')"
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM json_each(`%s`) WHERE %s%s)", column, member, op), args, nil
	case c.C != database.Eq && (anyOne || compact), c.C == database.In, c.C == database.Nin:
		// The functions that look for a value have no other operator, and JSON has no IN.
		return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: this operator inside a column on %s", c.Key, scheme)
	case compact:
		text, _, err := listMember(c.Value)
		if err != nil {
			return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: %s", c.Key, err)
		}
		return "JSON_CONTAINS(" + value + ", ?)", []any{text}, nil
	}
	operand := "?"
	if truth := reflect.ValueOf(c.Value); truth.Kind() == reflect.Bool {
		operand, c.Value = "CAST(? AS JSON)", fmt.Sprint(truth) // a bool is sent as 1, which is no true of JSON
	}
	if anyOne {
		return operand + " MEMBER OF(" + value + ")", []any{c.Value}, nil
	}
	where := value + " " + conditionMap[c.C] + " " + operand
	if c.C != database.Eq { // the null of JSON is another value here, and less than all of them
		where = "(JSON_TYPE(" + value + ") != 'NULL' AND " + where + ")"
	}
	return where, []any{c.Value}, nil
}

// anyOfSQL is the predicate "at least one of the alternatives holds", in
// parentheses of its own.
func anyOfSQL(scheme string, alternatives []database.C, compact bool) (string, []any, error) {
	if len(alternatives) == 0 {
		return "1 = 0", nil, nil
	}
	var (
		parts = make([]string, len(alternatives))
		args  []any
	)
	for i, alternative := range alternatives {
		q, a, err := buildWhere(scheme, "", alternative, compact)
		if err != nil {
			return "", nil, err
		}
		parts[i] = "(" + q + ")"
		args = append(args, a...)
	}
	return "(" + strings.Join(parts, " OR ") + ")", args, nil
}

// containsExprs are the predicates "the list in a column has all of the members"
// and "one of them", by dialect: %s is the column, ? the members as a list of their
// own. PostgreSQL stores slices of scalars as arrays (text[], bigint[]); MySQL and
// SQLite store them as JSON. PostgreSQL and MySQL can use an index for these: GIN,
// or one on CAST(column AS ... ARRAY). PostgreSQL has none for ? = ANY(column).
var containsExprs = map[string]map[database.Condition]string{
	schemePostgres: {
		database.ContainsAll: "%s @> ?",
		database.ContainsAny: "%s && ?",
	},
	schemeMysql: {
		database.ContainsAll: "JSON_CONTAINS(%s, ?)",
		database.ContainsAny: "JSON_OVERLAPS(%s, ?)",
	},
	schemeSQLite: {
		database.ContainsAll: "NOT EXISTS (SELECT 1 FROM json_each(?) AS want WHERE NOT EXISTS" +
			" (SELECT 1 FROM json_each(" + sqliteList + ") AS have WHERE have.value IS want.value))",
		database.ContainsAny: "EXISTS (SELECT 1 FROM json_each(?) AS want, json_each(" + sqliteList + ") AS have WHERE have.value = want.value)",
	},
}

// containsSQL is a condition on what the list in a column holds. Contains is
// ContainsAll of one member.
func containsSQL(scheme string, c database.CE) (string, []any, error) {
	members := []any{c.Value}
	if c.C == database.Contains {
		c.C = database.ContainsAll
	} else {
		var err error
		if members, err = c.Members(); err != nil {
			return "", nil, err
		}
		if len(members) == 0 {
			return map[bool]string{true: "1 = 1", false: "1 = 0"}[c.C == database.ContainsAll], nil, nil
		}
	}
	texts := make([]string, len(members))
	for i, member := range members {
		var err error
		if texts[i], members[i], err = listMember(member); err != nil {
			return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: %s", c.Key, err)
		}
	}
	list := "[" + strings.Join(texts, ",") + "]"
	if scheme == schemePostgres {
		var err error
		if list, err = postgres.Array(members); err != nil {
			return "", nil, status.Errorf(codes.InvalidArgument, "condition on %s: %s", c.Key, err)
		}
	}
	return fmt.Sprintf(containsExprs[scheme][c.C], "`"+c.Key+"`"), []any{list}, nil
}

// FindAfter implements database.KeysetFinder.
func (s *SQL) FindAfter(ctx context.Context, table string, conds database.C, orderBy []string,
	after []any, limit int, arrayPtr any,
) error {
	eleType, _, err := sliceElem(arrayPtr)
	if err != nil {
		return err
	}
	if len(orderBy) == 0 {
		return status.Errorf(codes.InvalidArgument, "find after in %s: no order", table)
	}
	if err := checkFields("order field", orderBy); err != nil {
		return err
	}
	where, args, err := s.where(conds)
	if err != nil {
		return err
	}
	if len(after) > 0 {
		if len(after) != len(orderBy) {
			return status.Errorf(codes.InvalidArgument, "find after in %s: %d cursor values for %d order fields",
				table, len(after), len(orderBy))
		}
		keyset, keysetArgs := keysetSQL(s.scheme, orderBy, after)
		if where != "" {
			where += queryJoinAnd
		}
		where += keyset
		args = append(args, s.timeArgs(keysetArgs)...)
	}
	rows, err := s.selectRows(ctx, table, where, args, orderBy, limit, eleType)
	if err != nil {
		return err
	}
	return s.collectRows(ctx, rows, arrayPtr)
}

// keysetSQL is the condition "after this position", for the order (a, b, c) and the
// position (x, y, z). When all fields go in one direction it is
//
//	(a, b, c) > (x, y, z)
//
// with < for descending ones, and an index is read from the position on. In both
// directions there is no such comparison, and MySQL uses no index for it. Then it is
//
//	a >= x AND (a > x OR (a = x AND b > y) OR (a = x AND b = y AND c > z))
//
// which MySQL makes into ranges of the index that begin at the position. The others
// begin at x, thanks to the first part, and read again what comes before y.
func keysetSQL(scheme string, orderBy []string, after []any) (string, []any) {
	names := make([]string, len(orderBy))
	ops := make([]string, len(orderBy))
	for i, o := range orderBy {
		names[i], ops[i] = strings.TrimPrefix(o, "-"), ">"
		if strings.HasPrefix(o, "-") {
			ops[i] = "<"
		}
	}
	if scheme != schemeMysql && !slices.ContainsFunc(ops, func(op string) bool { return op != ops[0] }) {
		return fmt.Sprintf("(`%s`) %s (%s)", strings.Join(names, "`,`"), ops[0],
			strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")), slices.Clone(after)
	}
	var (
		b    strings.Builder
		args []any
	)
	fmt.Fprintf(&b, "(`%s` %s= ? AND (", names[0], ops[0])
	args = append(args, after[0])
	for i := range names {
		if i > 0 {
			b.WriteString(" OR ")
		}
		b.WriteString("(")
		for j := range i {
			fmt.Fprintf(&b, "`%s` = ? AND ", names[j])
			args = append(args, after[j])
		}
		fmt.Fprintf(&b, "`%s` %s ?)", names[i], ops[i])
		args = append(args, after[i])
	}
	b.WriteString("))")
	return b.String(), args
}

// EnsureIndexes implements database.Indexer. The table must exist. Prefer
// migrations (Migrate) for SQL schemas; this exists so that code written
// against the portable API also runs on SQL.
func (s *SQL) EnsureIndexes(ctx context.Context, table string, indexes ...database.Index) error {
	if err := checkTable(table); err != nil {
		return err
	}
	for _, idx := range indexes {
		if len(idx.Fields) == 0 {
			return status.Errorf(codes.InvalidArgument, "index on %s has no fields", table)
		}
		if err := checkFields("index field", idx.Fields); err != nil {
			return err
		}
		if !identRE.MatchString(idx.IndexName(table)) {
			return invalidIdent("index", idx.IndexName(table))
		}
		cols := make([]string, len(idx.Fields))
		for i, f := range idx.Fields {
			cols[i] = "`" + strings.TrimPrefix(f, "-") + "`"
			if strings.HasPrefix(f, "-") {
				cols[i] += " DESC"
			}
		}
		unique, ifNotExists := "", ""
		if idx.Unique {
			unique = "UNIQUE "
		}
		if s.scheme == schemePostgres || s.scheme == schemeSQLite {
			ifNotExists = "IF NOT EXISTS "
		}
		query := fmt.Sprintf("CREATE %sINDEX %s`%s` ON `%s` (%s)",
			unique, ifNotExists, idx.IndexName(table), table, strings.Join(cols, ", "))
		if s.scheme == schemePostgres {
			query = postgres.ConvertSQL(query)
		}
		_, err := s.ExecContext(ctx, query)
		if err == nil {
			continue
		}
		// MySQL has no IF NOT EXISTS for indexes: 1061 is "duplicate key name".
		if myErr, ok := errors.AsType[*gomysql.MySQLError](err); ok && myErr.Number == 1061 {
			continue
		}
		return s.failure(ctx, err)
	}
	return nil
}

// HealthCheck implements database.HealthChecker with a ping of the pool.
func (s *SQL) HealthCheck(ctx context.Context) error {
	return s.PingContext(ctx)
}

// DBSystem implements database.SystemNamer.
func (s *SQL) DBSystem() string {
	if s.scheme == schemePostgres {
		return "postgresql"
	}
	return s.scheme
}

// Migrate applies the pending migrations of fsys (see package migrate) with
// the dialect of this connection. It is safe to call from every replica at
// startup.
func (s *SQL) Migrate(ctx context.Context, fsys fs.FS, opts ...migrate.Option) error {
	return migrate.Up(ctx, s.DB, s.scheme, fsys, opts...)
}
