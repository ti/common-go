// Package sql implements dependency of sql
package sql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/ti/common-go/dependencies/sql/adapters/mysql"
	"github.com/ti/common-go/dependencies/sql/adapters/postgres"
	"github.com/ti/common-go/dependencies/sql/adapters/sqlite"

	sqldblogger "github.com/simukti/sqldb-logger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	depuri "github.com/ti/common-go/dependencies/uri"
	"github.com/ti/common-go/log"
)

// SQL sql instance
type SQL struct {
	*sql.DB
	uri             *url.URL
	loc             *time.Location
	compactMode     bool
	updateDifferent bool
	logMode         string
	bustedIndex     bool
	tx              *sql.Tx
	lock            database.Lock
	dbName          string
	scheme          string
	project         string
	// keep holds one connection of an in-memory SQLite database open: the
	// database is dropped when its last connection closes.
	keep *sql.Conn
}

// New sql client, exp: mysql://user:password@127.0.0.1:3306?log=info
//
// The mysql and postgres drivers are linked with this package. The sqlite
// scheme needs its driver, which is linked by a blank import of
// github.com/ti/common-go/dependencies/sql/sqlite (see sqlite.go).
//
// These query parameters are of the pool; every other one goes to the driver:
//
//	maxIdleConns=16      idle connections kept (0: none)
//	connMaxIdleTime=3m   how long an idle connection is kept (0: for good)
//	maxOpenConns=0       the most connections at a time (0: no limit); a call
//	                     waits for one that is free. A program that needs a second
//	                     connection while it holds one, a statement outside of its
//	                     open transaction for example, can then wait for ever
func New(ctx context.Context, uri string) (database.Database, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, depuri.RedactError(err, uri)
	}
	s := &SQL{}
	return s, s.Init(ctx, u)
}

// Over is what New returns, over a pool that the program has opened itself: with a
// connector that traces or sets an option of the socket, or with limits. The scheme is
// mysql, postgres or sqlite, and the pool is of the driver that New has for it.
//
// Times are written and read in UTC, so the driver of MySQL must not have another loc.
// Close closes the pool.
func Over(pool *sql.DB, scheme string) (*SQL, error) {
	switch scheme {
	case schemeMysql, schemePostgres, schemeSQLite:
		return &SQL{DB: pool, scheme: scheme, loc: time.UTC}, nil
	}
	return nil, status.Errorf(codes.InvalidArgument, "%q is no scheme of a database: want mysql, postgres or sqlite", scheme)
}

const (
	schemeMysql    = "mysql"
	schemePostgres = "postgres"
	schemeSQLite   = "sqlite"
)

func init() {
	impl := func(ctx context.Context, u *url.URL) (database.Database, error) {
		s := &SQL{}
		return s, s.Init(ctx, u)
	}
	database.RegisterImplements(schemeMysql, impl)
	database.RegisterImplements(schemePostgres, impl)
}

// Init Sql initialization
func (s *SQL) Init(ctx context.Context, u *url.URL) error {
	// Compatible with mariadb mode. Compatible with mariadb mode, some inefficient query statements can be used.
	const compactKey = "compact"
	// bustedIndex is compatible with cases where json indexes are not supported (for mysql 5.7 or below)
	const bustedIndexKey = "bustedIndex"
	const logKey = "log"
	const updateTime = "updateTime"
	query := u.Query()
	s.compactMode = query.Has(compactKey)
	s.bustedIndex = query.Has(bustedIndexKey)
	s.logMode = query.Get(logKey) // debug, info, error or true
	s.updateDifferent = query.Get(updateTime) != ""
	// These are options of this package, not of the database driver.
	for _, k := range []string{compactKey, bustedIndexKey, logKey, updateTime} {
		query.Del(k)
	}
	limits, err := takePoolLimits(query)
	if err != nil {
		return err
	}
	u.RawQuery = query.Encode()
	if u.Scheme == schemeSQLite {
		return s.initSQLite(ctx, u, limits)
	}
	s.DB, err = newSQLClient(u, s.logMode, limits)
	if err != nil {
		return err
	}
	s.uri = u
	s.dbName = strings.TrimPrefix(u.Path, "/") // "postgres://host" has no path, and means what "postgres://host/" means
	if s.dbName == "" {
		return nil
	}
	if loc := query.Get("loc"); loc != "" {
		s.loc, err = time.LoadLocation(loc)
		if err != nil {
			return err
		}
	} else {
		// they don't want: cosmopolitan
		// nolint: gosmopolitan // loc by default
		s.loc = time.Now().Location()
	}
	s.scheme = u.Scheme
	err = s.PingContext(ctx)
	if err != nil {
		err = convertError(u.Scheme, err)
		_ = s.DB.Close()
		return err
	}
	return nil
}

func convertError(scheme string, err error) error {
	switch scheme {
	case schemeMysql:
		return mysql.ConvertError(err)
	case schemePostgres:
		return postgres.ConvertError(err)
	case schemeSQLite:
		return sqlite.ConvertError(err)
	default:
		return err
	}
}

func newSQLClient(uri *url.URL, logMode string, limits poolLimits) (*sql.DB, error) {
	if uri.Scheme == schemeMysql && strings.Contains(uri.Host, ":") && !strings.Contains(uri.Host, "(") {
		uri.Host = fmt.Sprintf("tcp(%s)", uri.Host)
	}
	return openDB(uri.Scheme, driverDSN(uri), logMode, limits)
}

// driverDSN returns the address in the form the driver reads.
//
// The driver of MySQL has a form of its own, in which nothing is escaped. The one
// of PostgreSQL parses a URI, so what the parser has unescaped must be escaped
// again: a password with "%", "/", "?" or "#" in it would else be cut or refused,
// and the driver would quote it in the error.
func driverDSN(uri *url.URL) string {
	passwd, _ := uri.User.Password()
	if uri.Scheme == schemeMysql {
		return fmt.Sprintf("%s:%s@%s%s?%s", uri.User.Username(), passwd, uri.Host, uri.Path, uri.RawQuery)
	}
	return (&url.URL{
		Scheme:   uri.Scheme,
		User:     url.UserPassword(uri.User.Username(), passwd),
		Host:     uri.Host,
		Path:     uri.Path,
		RawQuery: uri.RawQuery,
	}).String()
}

// openDB opens a pool for a registered database/sql driver, wrapped with the
// statement logger when logMode is set.
func openDB(driverName, dsn, logMode string, limits poolLimits) (*sql.DB, error) {
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	if logMode == "" {
		limits.apply(db)
		return db, nil
	}
	logLevelMap := map[string]sqldblogger.Level{
		"debug": sqldblogger.LevelDebug,
		"info":  sqldblogger.LevelInfo,
		"error": sqldblogger.LevelError,
		"true":  sqldblogger.LevelInfo,
	}
	logLevel, ok := logLevelMap[logMode]
	if !ok {
		_ = db.Close()
		return nil, fmt.Errorf("log mode %q is not supported (debug, info, error, true)", logMode)
	}
	driver := db.Driver()
	_ = db.Close() // only needed to obtain the driver
	db = sqldblogger.OpenDriver(dsn, driver, &sqlLogger{
		Level: logLevel,
	})
	limits.apply(db)
	return db, nil
}

type sqlLogger struct {
	Level sqldblogger.Level
}

// Log mysql by level
func (s sqlLogger) Log(ctx context.Context, level sqldblogger.Level, msg string, data map[string]any) {
	if level < s.Level {
		return
	}
	var params string
	if len(data) > 0 {
		paramsBytes, _ := json.Marshal(data)
		params = string(paramsBytes)
	}
	log.Extract(ctx).Action("sql." + msg).Info(params)
}

// Close Sql close
func (s *SQL) Close(_ context.Context) error {
	if s.keep != nil {
		_ = s.keep.Close()
	}
	return s.DB.Close()
}

// EnsureIndex ensures index creation
func (s *SQL) EnsureIndex(ctx context.Context, table string, field []string, unique, reverOrder bool) error {
	query := GenerateIndexScheme(table, field, unique, reverOrder)
	_, err := s.ExecContext(ctx, query)
	return err
}

// EnsureDatabase ensures that the database has been created
func (s *SQL) EnsureDatabase(ctx context.Context) error {
	if s.scheme == schemeSQLite {
		return nil // the file is created when it is opened
	}
	if s.uri == nil {
		return status.Error(codes.FailedPrecondition, "EnsureDatabase needs an address, and a handle of Over has none")
	}
	s.uri.Path = "/"
	sqlDB, err := newSQLClient(s.uri, s.logMode, poolLimits{}) // for this one statement
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()
	_, err = sqlDB.ExecContext(ctx, GenerateDBScheme(s.dbName))
	return err
}

// AutoExpirieData Automatic data expiration
func (s *SQL) AutoExpirieData(ctx context.Context, table, expiriedAtField string) error {
	if s.scheme == schemeSQLite {
		return status.Error(codes.Unimplemented, "AutoExpirieData needs the MySQL event scheduler; "+
			"on SQLite delete expired rows with background.Every")
	}
	if s.dbName == "" {
		return status.Error(codes.FailedPrecondition, "AutoExpirieData needs an address with a database, and a handle of Over has none")
	}
	query := GenerateAutoExpScheme(s.dbName, table, expiriedAtField)
	_, err := s.ExecContext(ctx, query)
	return err
}

// GetDatabase get client instance by project id.
func (s *SQL) GetDatabase(_ context.Context, project string) (database.Database, error) {
	c := *s
	c.project = project
	// As before this cycle, updateTime= applies to the root handle only. On a
	// view it would turn ReplaceOne into update-then-insert, which can insert
	// a duplicate where MySQL reports 0 rows for an unchanged match.
	c.updateDifferent = false
	return &c, nil
}

// TODO: bustedIndex the bustedIndex mode for the mysql 5.6 or lower version
// for exp query the array:
// query providers[*].id = test:qq
// the query is: select _parent_id from _user_providers where the id = 'test:qq' limit 1;
// if the limit is not set: select distict(_parent_id) from _user_providers where the id = 'test:qq';
// query providers[*] = test
// the query is: select _parent_id from _user_providers where the _value = 'test'
// or: select distict(_parent_id) from _user_providers where the _value = 'test'
// for exp query the json map:
// query providers.id = test
// select *from users where the _providers_id = 'test' limit 1;
