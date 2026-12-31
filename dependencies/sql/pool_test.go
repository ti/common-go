package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// countedDriver is a database that says yes, and counts its connections.
type countedDriver struct {
	mu     sync.Mutex
	dsn    string
	opened atomic.Int64
	closed atomic.Int64
}

func (d *countedDriver) Open(dsn string) (driver.Conn, error) {
	d.opened.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dsn = dsn
	return &countedConn{d}, nil
}

type countedConn struct{ d *countedDriver }

func (c *countedConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (c *countedConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }
func (c *countedConn) Ping(context.Context) error          { return nil }
func (c *countedConn) Close() error                        { c.d.closed.Add(1); return nil }
func (c *countedConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.ResultNoRows, nil
}

var counted = &countedDriver{}

func init() { sql.Register("counted", counted) }

// openCounted opens a handle over the counted driver, which is addressed like
// PostgreSQL.
func openCounted(t *testing.T, query string) *SQL {
	t.Helper()
	counted.opened.Store(0)
	counted.closed.Store(0)
	db, err := New(t.Context(), "counted://app:pw@db.internal/app?"+query)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db.(*SQL)
}

// burst holds n connections at the same time.
func burst(t *testing.T, s *SQL, n int) {
	t.Helper()
	conns := make([]*sql.Conn, n)
	for i := range conns {
		var err error
		if conns[i], err = s.Conn(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

// The connections of a service that has some calls at a time are used again. The
// pool of database/sql keeps two, and opened the others for every burst.
func TestPoolKeepsItsConnections(t *testing.T) {
	for _, tc := range []struct {
		query        string
		opened, idle int64
	}{
		{"", 12, 12},
		{"log=error", 12, 12}, // the logger makes a pool of its own
		{"maxIdleConns=5", 12 + 7, 5},
		{"maxIdleConns=0", 1 + 2*12, 0}, // the first one is that of the ping
	} {
		s := openCounted(t, tc.query)
		burst(t, s, 12)
		burst(t, s, 12)
		if got := counted.opened.Load(); got != tc.opened {
			t.Errorf("%q: two bursts of 12 have opened %d connections, want %d", tc.query, got, tc.opened)
		}
		if got := int64(s.Stats().Idle); got != tc.idle {
			t.Errorf("%q: %d connections are kept, want %d", tc.query, got, tc.idle)
		}
	}
}

// A burst does not hold connections of the server for good.
func TestPoolClosesWhatNobodyNeeds(t *testing.T) {
	if l, err := takePoolLimits(url.Values{}); err != nil || l.idleTime <= 0 || l.idleTime >= 4*time.Minute || l.maxOpen != 0 {
		t.Errorf("the defaults are %+v, %v: want an end of idle connections below 4 minutes, and no limit of open ones", l, err)
	}
	s := openCounted(t, "connMaxIdleTime=1ms")
	burst(t, s, 4)
	for deadline := time.Now().Add(5 * time.Second); s.Stats().MaxIdleTimeClosed == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no idle connection has been closed")
		}
	}
}

func TestPoolParameters(t *testing.T) {
	s := openCounted(t, "maxOpenConns=3&maxIdleConns=2&connMaxIdleTime=30s&sslmode=disable")
	if got := s.Stats().MaxOpenConnections; got != 3 {
		t.Errorf("MaxOpenConnections = %d, want 3", got)
	}
	// The driver would send them to the server, which refuses them.
	if want := "counted://app:pw@db.internal/app?sslmode=disable"; counted.dsn != want {
		t.Errorf("the driver gets %q, want %q", counted.dsn, want)
	}
	for _, query := range []string{
		"maxIdleConns=many", "maxIdleConns=-1", "maxOpenConns=1.5", "maxOpenConns=-1",
		"connMaxIdleTime=5", "connMaxIdleTime=-1s",
	} {
		_, err := New(t.Context(), "counted://app:pw@db.internal/app?"+query)
		if key, _, _ := strings.Cut(query, "="); err == nil || !strings.HasPrefix(err.Error(), key+"=") {
			t.Errorf("%s: %v, want an error that names it", query, err)
		}
	}
}

// EnsureDatabase opens a pool for its one statement, and used to leave it open.
func TestEnsureDatabaseClosesItsPool(t *testing.T) {
	s := openCounted(t, "")
	for range 3 {
		if err := s.EnsureDatabase(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if opened, closed := counted.opened.Load(), counted.closed.Load(); opened != 4 || closed != 3 {
		t.Errorf("%d connections opened and %d closed, want 4 and 3: that of the handle stays", opened, closed)
	}
}

// A password reaches the driver of PostgreSQL as it is, whatever is in it.
func TestPasswordInTheAddress(t *testing.T) {
	const password = `S3cret%zz/?#@:&= %41`
	for _, scheme := range []string{schemePostgres, "counted"} {
		u := &url.URL{Scheme: scheme, User: url.UserPassword("a@b", password), Host: "127.0.0.1:1", Path: "/db", RawQuery: "sslmode=disable"}
		got, err := url.Parse(driverDSN(u))
		if err != nil {
			t.Fatalf("%s: %v", scheme, err)
		}
		if p, _ := got.User.Password(); p != password || got.User.Username() != "a@b" || got.Host != u.Host || got.Path != "/db" || got.RawQuery != u.RawQuery {
			t.Errorf("%s: the driver reads user %q, password %q, host %q, path %q, query %q",
				scheme, got.User.Username(), p, got.Host, got.Path, got.RawQuery)
		}
		if scheme != schemePostgres {
			continue
		}
		if cfg, err := pq.NewConfig(driverDSN(u)); err != nil || cfg.Password != password || cfg.User != "a@b" || cfg.Database != "db" {
			t.Errorf("the driver logs in as %q with %q at %q, %v", cfg.User, cfg.Password, cfg.Database, err)
		}
		// Port 1 answers nobody: the error is that of the connection, not of the
		// address, and says nothing of the password.
		_, err = New(t.Context(), u.String())
		if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") || strings.Contains(err.Error(), "S3cret") {
			t.Errorf("%s: %v, want that nobody answers, without the password", scheme, err)
		}
	}
	// The driver of MySQL reads a form of its own, in which nothing is escaped.
	my := &url.URL{Scheme: schemeMysql, User: url.UserPassword("app", "p%/w"), Host: "tcp(h:3306)", Path: "/db", RawQuery: "a=b"}
	if got, want := driverDSN(my), "app:p%/w@tcp(h:3306)/db?a=b"; got != want {
		t.Errorf("mysql: %q, want %q", got, want)
	}
}

// An address without a path was a panic.
func TestAddressWithoutADatabase(t *testing.T) {
	for _, uri := range []string{"postgres://app:pw@127.0.0.1:1", "postgres://app:pw@127.0.0.1:1/", "counted://app:pw@h"} {
		db, err := New(t.Context(), uri)
		if err != nil {
			t.Errorf("%s: %v", uri, err)
			continue
		}
		_ = db.Close(t.Context())
	}
}

// A page token comes from the caller. One that names more bytes than it has was a
// panic.
func TestPageTokenThatIsNone(t *testing.T) {
	for name, b := range map[string][]byte{
		"cut":                         {1, 10, 0},
		"length 255":                  {1, 255, 0},
		"length 254, 0 with a header": {1, 254, 0},
		"one byte short":              {1, 2, 0},
		"a number beyond an id":       append([]byte{1, 9}, make([]byte, 9)...),
		"a last one beyond an id":     append([]byte{1, 1, 1}, make([]byte, 9)...),
		"another version":             {2, 0, 1},
		"too short":                   {1, 0},
	} {
		for _, ascending := range []bool{false, true} {
			_, _, err := parsePageTokenWhere(base64.RawURLEncoding.EncodeToString(b), ascending)
			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s: %v, want INVALID_ARGUMENT", name, err)
			}
		}
	}
	for _, id := range [][2]int64{{0, 1}, {1, 0}, {5, 300}, {1<<63 - 1, 1<<63 - 1}, {1 << 40, 7}} {
		first, last, err := decodePageToken(encodePageToken(id[0], id[1]))
		if err != nil || first != id[0] || last != id[1] {
			t.Errorf("%v comes back as %d, %d, %v", id, first, last, err)
		}
	}
}
