package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ti/common-go/dependencies/database"
)

// SQLite dialect. The driver is not linked by this package: a program that
// uses the sqlite scheme blank-imports dependencies/sql/sqlite, which also
// registers the scheme with package database.

// sqliteMemory is the file name of a private in-memory database.
const sqliteMemory = ":memory:"

// sqliteMemorySeq numbers the in-memory databases of the process.
var sqliteMemorySeq atomic.Int64

// initSQLite opens a SQLite database. The package options have already been
// read and removed from u by Init.
//
//	sqlite:///var/lib/app/app.db   an absolute path
//	sqlite:data/app.db             a path relative to the working directory
//	sqlite::memory:                an in-memory database private to the handle
func (s *SQL) initSQLite(ctx context.Context, u *url.URL) (err error) {
	if !slices.Contains(sql.Drivers(), schemeSQLite) {
		return errors.New(`the sqlite driver is not linked: import _ "github.com/ti/common-go/dependencies/sql/sqlite"`)
	}
	query := u.Query()
	if loc := query.Get("loc"); loc != "" {
		if s.loc, err = time.LoadLocation(loc); err != nil {
			return err
		}
	} else {
		//nolint:gosmopolitan // the documented default of the loc option
		s.loc = time.Now().Location()
	}
	query.Del("loc")
	name, err := sqliteFile(u)
	if err != nil {
		return err
	}
	memory := name == sqliteMemory
	s.DB, err = openDB(schemeSQLite, sqliteDSN(name, query), s.logMode)
	if err != nil {
		return err
	}
	s.uri, s.scheme, s.dbName = u, schemeSQLite, name
	if memory {
		// The database lives as long as one connection to it is open; the
		// pool is free to close idle ones.
		s.keep, err = s.Conn(ctx)
	} else {
		err = s.PingContext(ctx)
	}
	if err != nil {
		err = convertError(schemeSQLite, err)
		_ = s.DB.Close()
		return err
	}
	return nil
}

// sqliteFile returns the file named by a sqlite URI, or sqliteMemory.
func sqliteFile(u *url.URL) (string, error) {
	name := u.Path
	if u.Opaque != "" {
		var err error
		if name, err = url.PathUnescape(u.Opaque); err != nil {
			return "", fmt.Errorf("sqlite URI: %w", err)
		}
	}
	if u.Host != "" || name == "" || name == "/" {
		return "", errors.New("sqlite URI: want sqlite:///absolute/path.db, sqlite:relative/path.db or sqlite::memory: (in memory)")
	}
	if name == "/"+sqliteMemory {
		name = sqliteMemory
	}
	return name, nil
}

// sqliteDSN builds the driver's data source name. The query parameters of
// the URI go to the driver and to SQLite unchanged (_pragma, _txlock, mode,
// ...); the ones a service wants and SQLite does not default to are added
// unless the URI sets them.
func sqliteDSN(name string, query url.Values) string {
	memory := name == sqliteMemory
	// Wait for a lock instead of failing at once with SQLITE_BUSY.
	sqliteDefault(query, "busy_timeout", "5000", "_busy_timeout", "_timeout")
	sqliteDefault(query, "foreign_keys", "1", "_foreign_keys", "_fk")
	if !memory {
		// Readers do not block the writer and the writer does not block
		// readers; NORMAL is durable against application crashes in WAL mode.
		sqliteDefault(query, "journal_mode", "WAL", "_journal_mode", "_journal")
		sqliteDefault(query, "synchronous", "NORMAL", "_synchronous", "_sync")
	}
	// A deferred transaction that reads and then writes fails with
	// SQLITE_BUSY without waiting when another writer got in between; an
	// immediate one queues for the write lock when it begins.
	if !query.Has("_txlock") {
		query.Set("_txlock", "immediate")
	}
	// Times are written in UTC (layoutTimeSQLite); the driver must read a
	// DATETIME column the same way.
	query.Set("_timezone", "UTC")
	if memory {
		// The memdb VFS shares one in-memory database between the connections
		// of the pool (a plain :memory: database is private to a connection)
		// with the locking of a file, unlike shared-cache mode.
		query.Set("vfs", "memdb")
		return fmt.Sprintf("file:/common-go-%d?%s", sqliteMemorySeq.Add(1), query.Encode())
	}
	return "file:" + (&url.URL{Path: name}).EscapedPath() + "?" + query.Encode()
}

// sqliteDefault sets PRAGMA name = value on every connection unless the URI
// sets that pragma itself, as _pragma=name(...) or with a shorthand key of
// the driver.
func sqliteDefault(query url.Values, name, value string, shorthands ...string) {
	if slices.ContainsFunc(shorthands, query.Has) {
		return
	}
	for _, p := range query["_pragma"] {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(p)), name) {
			return
		}
	}
	query.Add("_pragma", name+"("+value+")")
}

// sqliteJSONCond is a condition on a key inside a JSON column:
//
//	name.sub.path   the value at the path
//	name[*].sub     any element of the array has the value at sub
//	name[*].        any element of the array is the value
//
// An array index (name[2].sub) means any element, as on MySQL.
func sqliteJSONCond(c database.CE) (string, []any) {
	column, sub, _ := strings.Cut(c.Key, ".")
	op, args := conditionMap[c.C]+" ?", []any{c.Value}
	if c.C == database.In || c.C == database.Nin {
		// buildWhere has checked that the value is a non-empty slice.
		v := reflect.ValueOf(c.Value)
		args = make([]any, v.Len())
		for i := range args {
			args[i] = v.Index(i).Interface()
		}
		op = conditionMap[c.C] + " (" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
	}
	if before, _, ok := strings.Cut(column, "["); ok {
		elem := "value"
		if sub != "" {
			elem = fmt.Sprintf("json_extract(value, '$.%s')", sub)
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM json_each(`%s`) WHERE %s %s)", before, elem, op), args
	}
	return fmt.Sprintf("json_extract(`%s`, '$.%s') %s", column, sub, op), args
}

// sqliteArrayRemove is the value of SET column = ... for the update key
// "-column[*].sub": the JSON array without the objects whose sub equals the
// bound parameter (compared as text).
func sqliteArrayRemove(column, sub string) string {
	return fmt.Sprintf("(SELECT json_group_array(json(CASE WHEN type IN ('object', 'array') THEN value ELSE json_quote(value) END))"+
		" FROM json_each(`%s`) WHERE CASE WHEN type = 'object' THEN CAST(json_extract(value, '$.%s') AS TEXT) END IS NOT ?)",
		column, sub)
}
