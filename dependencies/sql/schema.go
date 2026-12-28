package sql

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/sql/adapters/postgres"
	"github.com/ti/common-go/dependencies/sql/migrate"
)

// Table schemas derived from Go structs, for PostgreSQL, MySQL and SQLite.
//
// The table is named after the struct (UserAccount -> user_account) and has
// one column per exported field, named by its `json` tag like everywhere else
// in this package. Column types follow the Go types and are the ones the
// adapter reads and writes (README, "Column types"). Keys and indexes come
// from an optional `sql` tag, from options, or from a database.Schema:
//
//	type User struct {
//		ID        string    `json:"id"`                       // "id" is the primary key by default
//		Email     string    `json:"email" sql:"unique"`
//		Name      string    `json:"name" sql:"size=100;notnull"`
//		Tags      []string  `json:"tags"`
//		Balance   float64   `json:"balance" sql:"type=decimal(12,2)"`
//		CreatedAt time.Time `json:"created_at" sql:"index"`
//	}
//
//	err := db.(*sql.SQL).EnsureTable(ctx, &User{})
//
// The `sql` tag is a list separated by semicolons:
//
//	pk          part of the primary key (in field order)
//	unique      a unique index on the column
//	index       an index on the column
//	notnull     NOT NULL
//	size=N      varchar(N) instead of the default string type
//	type=T      the column type, verbatim, for every dialect
//
// EnsureTable creates what is missing and never changes an existing table: a
// field added to the struct later is not added to the table. It suits tests,
// prototypes and tools. For a schema that evolves, print the statements of
// CreateTableSQL into a migration file (package migrate) and continue with
// migrations.

// TableOption configures CreateTableSQL and EnsureTable.
type TableOption func(*tableConfig)

type tableConfig struct {
	table   string
	pk      []string
	indexes []database.Index
	types   map[string]string
	notNull []string
	// identity lists the string columns that identify a record or its
	// owner; they compare case-sensitively on every engine.
	identity []string
	autoID   bool
	project  bool
}

// WithTableName sets the table name. Default: TableName(model).
func WithTableName(name string) TableOption { return func(c *tableConfig) { c.table = name } }

// WithPrimaryKey sets the primary key columns. Default: the fields tagged
// `sql:"pk"`, else the column "id" when there is one.
func WithPrimaryKey(fields ...string) TableOption {
	return func(c *tableConfig) { c.pk = fields }
}

// WithIndexes adds indexes, in the form database.EnsureIndexes takes them:
// a "-" prefix means descending.
func WithIndexes(indexes ...database.Index) TableOption {
	return func(c *tableConfig) { c.indexes = append(c.indexes, indexes...) }
}

// WithColumnType sets the type of a column, verbatim, for types that cannot
// carry a `sql` tag (generated code) or that differ by dialect.
func WithColumnType(field, ddlType string) TableOption {
	return func(c *tableConfig) {
		if c.types == nil {
			c.types = make(map[string]string)
		}
		c.types[field] = ddlType
	}
}

// WithAutoID adds the auto-increment column `_id` that cursor queries
// (StreamQuery) page on. It becomes the primary key; the fields that would
// have been the primary key get a unique index instead.
func WithAutoID() TableOption { return func(c *tableConfig) { c.autoID = true } }

// WithProjectColumn adds the `project` column that the views of GetDatabase
// write and filter on, and puts it in front of the primary key and of every
// index.
func WithProjectColumn() TableOption { return func(c *tableConfig) { c.project = true } }

// WithSchema takes the table name, the key and the access path from the
// schema of a database.Collection, so that one declaration describes how
// the entity is used and how it is stored: Key is the primary key, Scope is
// NOT NULL, and the index that serves Repo.List (Scope, OrderBy, Key) is
// created.
func WithSchema(schema database.Schema) TableOption {
	return func(c *tableConfig) {
		c.table = schema.Table
		key := schema.Key
		if key == "" {
			key = "id"
		}
		c.pk = []string{key}
		c.identity = append(c.identity, key)
		var list []string
		if schema.Scope != "" {
			c.notNull = append(c.notNull, schema.Scope)
			c.identity = append(c.identity, schema.Scope)
			list = append(list, schema.Scope)
		}
		if schema.Version != "" {
			c.identity = append(c.identity, schema.Version)
		}
		list = append(list, schema.OrderBy...)
		if !slices.ContainsFunc(schema.OrderBy, func(f string) bool { return strings.TrimPrefix(f, "-") == key }) {
			list = append(list, key)
		}
		// The primary key already serves a list ordered by the key alone.
		if len(list) > 1 {
			c.indexes = append(c.indexes, database.Index{Fields: list, Name: schema.Table + "_list_idx"})
		}
	}
}

// TableName is the default table name of a model: the result of its
// TableName() method when it has one, else its struct name in snake case
// (UserAccount -> user_account, HTTPLog -> http_log).
func TableName(model any) string {
	if n, ok := model.(interface{ TableName() string }); ok {
		// A typed nil pointer is fine for a method that does not use it.
		if v := reflect.ValueOf(model); v.Kind() != reflect.Pointer || !v.IsNil() {
			return n.TableName()
		}
	}
	t := structType(model)
	if t == nil {
		return ""
	}
	return snakeCase(t.Name())
}

func snakeCase(name string) string {
	runes := []rune(name)
	var b strings.Builder
	for i, r := range runes {
		// A new word starts at an upper-case letter that follows a
		// lower-case one or a digit, or that ends a run of capitals
		// (the L of HTTPLog).
		if i > 0 && unicode.IsUpper(r) &&
			(!unicode.IsUpper(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) &&
			runes[i-1] != '_' {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// structType returns the struct type behind a struct, a pointer to one (nil
// or not) or a reflect.Type, or nil.
func structType(model any) reflect.Type {
	t, ok := model.(reflect.Type)
	if !ok {
		t = reflect.TypeOf(model)
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

// column is one column of a table under construction.
type column struct {
	name    string
	goType  reflect.Type
	ddlType string // set by `sql:"type="` or WithColumnType
	size    int
	notNull bool
	pk      bool
	index   bool
	unique  bool
}

// A column type given by the caller becomes statement text.
var ddlTypeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_ ]*(\([0-9, ]+\))?( [A-Za-z][A-Za-z0-9_ ]*)?(\[\])?$`)

// tableColumns lists the columns of t in field order. An embedded struct is
// flattened where the adapter reads and writes it that way: embedded as a
// pointer, before the other fields.
func tableColumns(t reflect.Type) ([]*column, error) {
	var cols []*column
	for sf := range t.Fields() {
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if sf.Anonymous {
			if sf.Type.Kind() != reflect.Pointer || structType(sf.Type) == nil || len(cols) > 0 {
				return nil, fmt.Errorf("%s.%s: an embedded struct must be a pointer and the first field", t, sf.Name)
			}
			sub, err := tableColumns(sf.Type.Elem())
			if err != nil {
				return nil, err
			}
			cols = append(cols, sub...)
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = strings.ToLower(sf.Name)
		}
		if !identRE.MatchString(name) {
			return nil, fmt.Errorf("%s.%s: %q is not a column name", t, sf.Name, name)
		}
		col := &column{name: name, goType: sf.Type}
		if err := col.parseTag(sf.Tag.Get("sql")); err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t, sf.Name, err)
		}
		cols = append(cols, col)
	}
	return cols, nil
}

func (c *column) parseTag(tag string) error {
	for part := range strings.SplitSeq(tag, ";") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch key {
		case "":
		case "pk":
			c.pk = true
		case "unique":
			c.unique = true
		case "index":
			c.index = true
		case "notnull":
			c.notNull = true
		case "size":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return fmt.Errorf("sql tag: size=%q is not a positive number", value)
			}
			c.size = n
		case "type":
			if !ddlTypeRE.MatchString(value) {
				return fmt.Errorf("sql tag: type=%q is not a column type", value)
			}
			c.ddlType = value
		default:
			return fmt.Errorf("sql tag: unknown option %q (pk, unique, index, notnull, size=N, type=T)", part)
		}
	}
	return nil
}

// columnType is the column type the adapter expects for a Go type. identity
// marks a string that identifies a record (a key, an owner, a version):
// such a column compares bytewise. indexed marks any column of a key or an
// index, which MySQL cannot build on an unbounded text column.
func columnType(dialect string, t reflect.Type, size int, identity, indexed bool) string {
	pick := func(pg, my, lite string) string {
		switch dialect {
		case migrate.Postgres:
			return pg
		case migrate.MySQL:
			return my
		}
		return lite
	}
	switch t {
	case timeType, timePtrType, timestampPtrType:
		return pick("timestamptz(6)", "datetime(6)", "text")
	case boolPtrType:
		return pick("boolean", "boolean", "integer")
	}
	// A pointer to a scalar is the scalar, or NULL.
	if t.Kind() == reflect.Pointer && scalarKind(t.Elem().Kind()) {
		t = t.Elem()
	}
	switch kind := t.Kind(); {
	case kind == reflect.String:
		varchar := "varchar(" + strconv.Itoa(size) + ")"
		pg, my := "text", "text"
		switch {
		case size > 0:
			pg, my = varchar, varchar
		case indexed:
			my = "varchar(255)"
		}
		if identity {
			pg, my = pg+` COLLATE "C"`, my+" COLLATE utf8mb4_bin"
		}
		return pick(pg, my, "text")
	case kind == reflect.Bool:
		return pick("boolean", "boolean", "integer")
	case kind == reflect.Float32 || kind == reflect.Float64:
		return pick("double precision", "double", "real")
	case kind >= reflect.Uint && kind <= reflect.Uintptr:
		return pick("bigint", "bigint unsigned", "integer")
	case scalarKind(kind):
		return pick("bigint", "bigint", "integer")
	case kind == reflect.Slice || kind == reflect.Array:
		// Slices of scalars are native arrays on PostgreSQL; everything else
		// is JSON. ([]byte is written as a JSON string.)
		if elem := t.Elem().Kind(); scalarKind(elem) && elem != reflect.Uint8 {
			return pick(columnType(dialect, t.Elem(), 0, false, false)+"[]", "json", "text")
		}
	}
	return pick("jsonb", "json", "text")
}

func scalarKind(k reflect.Kind) bool {
	return k == reflect.String || k == reflect.Bool || (k >= reflect.Int && k <= reflect.Float64)
}

// CreateTableSQL returns the statements that create the table of model and
// its indexes in a dialect (migrate.Postgres, migrate.MySQL, migrate.SQLite):
// CREATE TABLE IF NOT EXISTS, followed on PostgreSQL and SQLite by one
// CREATE INDEX IF NOT EXISTS per index (MySQL declares them in the table).
// model is a struct, a pointer to one (nil is fine) or a reflect.Type.
func CreateTableSQL(dialect string, model any, opts ...TableOption) ([]string, error) {
	if dialect != migrate.Postgres && dialect != migrate.MySQL && dialect != migrate.SQLite {
		return nil, fmt.Errorf("create table: unsupported dialect %q", dialect)
	}
	t := structType(model)
	if t == nil {
		return nil, fmt.Errorf("create table: %T is not a struct", model)
	}
	cfg := tableConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.table == "" {
		cfg.table = TableName(model)
	}
	if !identRE.MatchString(cfg.table) {
		return nil, fmt.Errorf("create table: %q is not a table name", cfg.table)
	}
	cols, err := tableColumns(t)
	if err != nil {
		return nil, fmt.Errorf("create table %s: %w", cfg.table, err)
	}
	tb := &tableBuilder{dialect: dialect, cfg: cfg, cols: cols, byName: make(map[string]*column, len(cols))}
	if err := tb.resolve(); err != nil {
		return nil, fmt.Errorf("create table %s: %w", cfg.table, err)
	}
	return tb.statements(), nil
}

type tableBuilder struct {
	dialect string
	cfg     tableConfig
	cols    []*column
	byName  map[string]*column
	pk      []string
	indexes []database.Index
	// identity and indexed are the column sets of the same names in
	// columnType.
	identity map[string]bool
	indexed  map[string]bool
}

// resolve checks the configuration against the columns and settles the
// primary key and the indexes.
func (tb *tableBuilder) resolve() error {
	for _, c := range tb.cols {
		if tb.byName[c.name] != nil {
			return fmt.Errorf("two fields are named %q", c.name)
		}
		tb.byName[c.name] = c
	}
	if len(tb.cols) == 0 {
		return errors.New("the struct has no exported fields")
	}
	reserved := map[string]bool{"_id": tb.cfg.autoID, "project": tb.cfg.project}
	for name, on := range reserved {
		if on && tb.byName[name] != nil {
			return fmt.Errorf("the struct already has a field %q", name)
		}
	}
	for field, ddlType := range tb.cfg.types {
		if !ddlTypeRE.MatchString(ddlType) {
			return fmt.Errorf("%q is not a column type", ddlType)
		}
		if err := tb.known("column type", field); err != nil {
			return err
		}
		tb.byName[field].ddlType = ddlType
	}
	tb.pk = tb.cfg.pk
	for _, c := range tb.cols {
		if len(tb.cfg.pk) == 0 && c.pk {
			tb.pk = append(tb.pk, c.name)
		}
		if c.unique || c.index {
			tb.indexes = append(tb.indexes, database.Index{Fields: []string{c.name}, Unique: c.unique})
		}
	}
	if len(tb.pk) == 0 && tb.byName["id"] != nil {
		tb.pk = []string{"id"}
	}
	tb.indexes = append(tb.indexes, tb.cfg.indexes...)
	if err := errors.Join(tb.known("primary key", tb.pk...), tb.known("not null", tb.cfg.notNull...)); err != nil {
		return err
	}
	tb.identity, tb.indexed = make(map[string]bool), make(map[string]bool)
	for _, f := range slices.Concat(tb.pk, tb.cfg.notNull) {
		tb.byName[f].notNull = true
	}
	for _, f := range slices.Concat(tb.pk, tb.cfg.identity) {
		tb.identity[f], tb.indexed[f] = true, true
	}
	// With `_id` as the primary key, the declared key is a unique index.
	if tb.cfg.autoID && len(tb.pk) > 0 {
		tb.indexes = append([]database.Index{{Fields: tb.pk, Unique: true}}, tb.indexes...)
		tb.pk = nil
	}
	seen := make(map[string]bool)
	for i, idx := range tb.indexes {
		if len(idx.Fields) == 0 {
			return errors.New("an index has no fields")
		}
		for _, f := range idx.Fields {
			name := strings.TrimPrefix(f, "-")
			if err := tb.known("index", name); err != nil {
				return err
			}
			tb.indexed[name] = true
			tb.identity[name] = tb.identity[name] || idx.Unique
		}
		idx.Name = idx.IndexName(tb.cfg.table)
		if tb.cfg.project {
			idx.Fields = append([]string{"project"}, idx.Fields...)
		}
		if !identRE.MatchString(idx.Name) || seen[idx.Name] {
			return fmt.Errorf("index name %q is invalid or used twice", idx.Name)
		}
		seen[idx.Name] = true
		tb.indexes[i] = idx
	}
	if tb.cfg.project && len(tb.pk) > 0 {
		tb.pk = append([]string{"project"}, tb.pk...)
	}
	return nil
}

func (tb *tableBuilder) known(what string, fields ...string) error {
	for _, f := range fields {
		if tb.byName[f] == nil {
			return fmt.Errorf("%s: the struct has no field %q (json tag)", what, f)
		}
	}
	return nil
}

func (tb *tableBuilder) statements() []string {
	pick := func(pg, my, lite string) string {
		return map[string]string{migrate.Postgres: pg, migrate.MySQL: my, migrate.SQLite: lite}[tb.dialect]
	}
	var lines []string
	if tb.cfg.autoID {
		lines = append(lines, "`_id` "+pick("bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY",
			"bigint unsigned NOT NULL AUTO_INCREMENT PRIMARY KEY", "integer PRIMARY KEY AUTOINCREMENT"))
	}
	if tb.cfg.project {
		lines = append(lines, "`project` "+pick(`varchar(64) COLLATE "C"`, "varchar(64) COLLATE utf8mb4_bin", "text")+
			" NOT NULL DEFAULT ''")
	}
	for _, c := range tb.cols {
		ddlType := c.ddlType
		if ddlType == "" {
			ddlType = columnType(tb.dialect, c.goType, c.size, tb.identity[c.name], tb.indexed[c.name])
		}
		line := "`" + c.name + "` " + ddlType
		if c.notNull {
			line += " NOT NULL"
		}
		lines = append(lines, line)
	}
	if len(tb.pk) > 0 {
		lines = append(lines, "PRIMARY KEY ("+indexColumns(tb.pk)+")")
	}
	var after []string
	for _, idx := range tb.indexes {
		unique := ""
		if idx.Unique {
			unique = "UNIQUE "
		}
		if tb.dialect == migrate.MySQL {
			// MySQL has no CREATE INDEX IF NOT EXISTS.
			lines = append(lines, fmt.Sprintf("%sKEY `%s` (%s)", unique, idx.Name, indexColumns(idx.Fields)))
			continue
		}
		after = append(after, fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS `%s` ON `%s` (%s)",
			unique, idx.Name, tb.cfg.table, indexColumns(idx.Fields)))
	}
	out := append([]string{
		fmt.Sprintf("CREATE TABLE IF NOT EXISTS `%s` (\n    %s\n)", tb.cfg.table, strings.Join(lines, ",\n    ")),
	}, after...)
	if tb.dialect == migrate.Postgres {
		for i := range out {
			out[i] = postgres.ConvertSQL(out[i])
		}
	}
	return out
}

func indexColumns(fields []string) string {
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = "`" + strings.TrimPrefix(f, "-") + "`"
		if strings.HasPrefix(f, "-") {
			cols[i] += " DESC"
		}
	}
	return strings.Join(cols, ", ")
}

// Dialect names the SQL dialect of the connection: migrate.Postgres,
// migrate.MySQL or migrate.SQLite.
func (s *SQL) Dialect() string {
	return s.scheme
}

// EnsureTable creates the table of model and its indexes when they do not
// exist (see CreateTableSQL). It is idempotent and safe to call from every
// replica at startup. It never changes an existing table.
func (s *SQL) EnsureTable(ctx context.Context, model any, opts ...TableOption) error {
	stmts, err := CreateTableSQL(s.scheme, model, opts...)
	if err != nil {
		return err
	}
	for _, stmt := range stmts {
		if _, err = s.ExecQuery(ctx, stmt); err != nil {
			// Two sessions creating the same object at once can collide in
			// the catalog even with IF NOT EXISTS (PostgreSQL); the second
			// attempt finds the object.
			if _, err = s.ExecQuery(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}
