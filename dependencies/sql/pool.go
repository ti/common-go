package sql

import (
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// The pool of database/sql keeps two idle connections. A service that has more
// calls than that at a time closes a connection after almost every statement
// and opens another for the next one: with TLS and a login that costs more than
// the statement, and under load it uses up the local ports. So New keeps more,
// and closes the ones that nobody has needed for a while: a burst then does not
// hold connections of the server for good, and a connection is gone before a load
// balancer or a proxy drops it without a word, which some do after 4 minutes.
const (
	defaultMaxIdleConns    = 16
	defaultConnMaxIdleTime = 3 * time.Minute
)

// The query parameters of the pool. The driver never sees them: MySQL and
// PostgreSQL would take them for a variable of the session, and refuse it.
const (
	maxIdleConnsKey    = "maxIdleConns"
	maxOpenConnsKey    = "maxOpenConns"
	connMaxIdleTimeKey = "connMaxIdleTime"
)

// poolLimits are the limits of a pool that New opens. The values mean what they
// mean to database/sql; the zero value keeps no connection.
type poolLimits struct {
	maxIdle  int           // 0: none is kept
	maxOpen  int           // 0: no limit
	idleTime time.Duration // 0: an idle connection is kept for good
}

// takePoolLimits reads the parameters of the pool and removes them from query.
//
// Without maxOpenConns there is no limit, as ever. A default would be a trap: a
// call that needs a second connection while it holds the first, a statement
// outside of the open transaction for example, waits for ever once every
// connection is held by a call of that kind.
func takePoolLimits(query url.Values) (poolLimits, error) {
	l := poolLimits{maxIdle: defaultMaxIdleConns, idleTime: defaultConnMaxIdleTime}
	for key, limit := range map[string]*int{maxIdleConnsKey: &l.maxIdle, maxOpenConnsKey: &l.maxOpen} {
		v := query.Get(key)
		query.Del(key)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return l, fmt.Errorf("%s=%q is not a number of connections", key, v)
		}
		*limit = n
	}
	v := query.Get(connMaxIdleTimeKey)
	query.Del(connMaxIdleTimeKey)
	if v == "" {
		return l, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return l, fmt.Errorf("%s=%q is not a duration such as 3m", connMaxIdleTimeKey, v)
	}
	l.idleTime = d
	return l, nil
}

func (l poolLimits) apply(db *sql.DB) {
	db.SetMaxOpenConns(l.maxOpen)
	db.SetMaxIdleConns(l.maxIdle)
	db.SetConnMaxIdleTime(l.idleTime)
}
