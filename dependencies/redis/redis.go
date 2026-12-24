// Package redis implements dependency of rueidis.
package redis

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ti/common-go/dependencies/uri"

	"github.com/redis/rueidis/rueidiscompat"

	"github.com/redis/rueidis"
	"github.com/redis/rueidis/rueidislock"
)

// Redis instance
type Redis struct {
	client      rueidis.Client
	locker      rueidislock.Locker
	rateLimiter *rateLimiter
	cmdable     rueidiscompat.Cmdable
	closing     sync.Once
}

// New redis instance
func New(ctx context.Context, rawURI string) (*Redis, error) {
	u, err := url.Parse(rawURI)
	if err != nil {
		return nil, uri.RedactError(err, rawURI)
	}
	cli := &Redis{}
	err = cli.Init(ctx, u)
	return cli, err
}

// Init initialization
func (r *Redis) Init(ctx context.Context, u *url.URL) error {
	hosts := strings.Split(u.Host, ",")
	query := u.Query()
	opts := rueidis.ClientOption{
		InitAddress: hosts,
		ClientName:  query.Get("client"),
	}
	if u.User != nil {
		opts.Username = u.User.Username()
		opts.Password, _ = u.User.Password()
	}
	const valueTrue = "true"
	opts.ShuffleInit = query.Get("shuffle") == valueTrue
	masterSet := query.Get("master")
	opts.DisableCache = true
	if query.Get("cache") == valueTrue {
		opts.DisableCache = false
	}
	if masterSet != "" {
		opts.Sentinel = rueidis.SentinelOption{
			MasterSet:  masterSet,
			Username:   opts.Username,
			Password:   opts.Password,
			ClientName: opts.ClientName,
		}
	}
	db, err := selectDB(u)
	if err != nil {
		return err
	}
	opts.SelectDB = db
	if u.Scheme == "rediss" {
		hostname := u.Hostname()
		opts.TLSConfig = &tls.Config{
			ServerName: hostname,
			MinVersion: tls.VersionTLS12,
		}
	}
	timeout, err := answerTimeout(query.Get("timeout"))
	if err != nil {
		return err
	}
	if timeout > 0 {
		// The address may lead to another server by now, which only a new connection reaches.
		opts.Dialer.Timeout, opts.ConnWriteTimeout = timeout/2, timeout
	}
	client, err := rueidis.NewClient(opts)
	if err != nil {
		return err
	}
	client = WithTimeout(client, timeout)
	err = client.Do(ctx, client.B().Ping().Build()).Error()
	if err != nil {
		return errors.New("redis can not dial " + uri.Redact(u.String()) + " - " + err.Error())
	}
	r.client = client
	var lockerOpts rueidislock.LockerOption
	err = uri.Unmarshal(lockerURI(u), &lockerOpts)
	if err != nil {
		return fmt.Errorf("unmarshal to redis locker error %w", err)
	}
	lockerOpts.ClientOption = opts
	r.locker, err = rueidislock.NewLocker(lockerOpts)
	if err != nil {
		return errors.New("redis locker error " + uri.Redact(u.String()) + " - " + err.Error())
	}
	r.rateLimiter = newRateLimiter(r.client, time.Minute, 10*time.Second)
	r.cmdable = rueidiscompat.NewAdapter(r.client)
	return nil
}

// clientKeys are the query parameters of the client. The locker has no field
// for them, and a parameter without a field is an error.
var clientKeys = []string{"client", "shuffle", "master", "cache", "db", "timeout"}

// lockerURI is u with only the parameters that are the locker's.
func lockerURI(u *url.URL) *url.URL {
	query := u.Query()
	for _, key := range clientKeys {
		query.Del(key)
	}
	locker := *u
	locker.RawQuery = query.Encode()
	return &locker
}

// selectDB is the number of the database: ?db=N or, as most clients write it,
// the path /N. What is no number, or two different ones, is an error: database 0
// instead would mix the keys of whoever uses it with those of the caller.
func selectDB(u *url.URL) (int, error) {
	query, path := u.Query().Get("db"), strings.Trim(u.Path, "/")
	if query != "" && path != "" && query != path {
		return 0, fmt.Errorf("redis: database %q in the path and %q in ?db=", path, query)
	}
	value := cmp.Or(query, path)
	if value == "" {
		return 0, nil
	}
	db, err := strconv.Atoi(value)
	if err != nil || db < 0 {
		return 0, fmt.Errorf("redis: database %q is not a number from 0", value)
	}
	return db, nil
}

// answerTimeout is ?timeout=, how long an answer may take, and 0 without it.
func answerTimeout(value string) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("redis: timeout %q is not a duration such as 3s", value)
	}
	return d, nil
}

// Close closes the client and its locker. A call that comes later fails with
// rueidis.ErrClosing, and a second Close does nothing.
func (r *Redis) Close(_ context.Context) error {
	r.closing.Do(func() {
		r.rateLimiter.cleanup.Stop()
		close(r.rateLimiter.done)
		r.locker.Close()
		r.client.Close()
	})
	return nil
}

// Locker new locker from redis
func (r *Redis) Locker() rueidislock.Locker {
	return r.locker
}

// Client redis client
func (r *Redis) Client() rueidis.Client {
	return r.client
}

// Cmdable the redis cmdable
func (r *Redis) Cmdable() rueidiscompat.Cmdable {
	return r.cmdable
}
