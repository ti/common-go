package redis

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/redis/rueidis"

	"github.com/ti/common-go/log"
)

// ErrNoAnswer is the error of a command that Redis has not answered in time, and
// of every command after it until Redis answers again ([WithTimeout]).
var ErrNoAnswer = errors.New("redis: no answer")

// askAgain is the pause between two questions whether Redis answers again.
const askAgain = 500 * time.Millisecond

// WithTimeout returns client with an end to the wait for an answer: a command that
// has none after d fails with [ErrNoAnswer]. It is what ?timeout=d does in the URI
// of a [Redis]. Call it for a client that is made in another way; its
// ClientOption.Dialer.Timeout and ConnWriteTimeout should not be longer than d.
//
// Without it a command waits for as long as its context lives: the driver sends one
// that only reads again and again, and needs about 11 seconds to see that nothing
// comes on a connection.
//
// An outage costs one wait, not one for each command. When 2/5 of d are over, a PING
// finds out whether Redis answers at all. If it does not, every other command fails
// at once, until Redis answers: it is asked again and again, half a second apart.
//
// The error says that nothing is known. It does not say that a key is missing, nor
// that a command which writes was without effect.
//
// A command that waits for news by itself has the time of its BLOCK on top (XREAD,
// XREADGROUP). For the others that wait (BLPOP), for a subscription, a stream of
// results and a dedicated client the context says how long, as without WithTimeout.
func WithTimeout(client rueidis.Client, d time.Duration) rueidis.Client {
	if d <= 0 {
		return client
	}
	return &timeoutClient{Client: client, timeout: d}
}

type timeoutClient struct {
	rueidis.Client

	timeout time.Duration
	// answerBy is there while it is being found out whether Redis answers: from this
	// time on it does not. Nobody has to notice that it is over, since the driver can
	// keep a PING for longer than its context lives: one that finds a connection being
	// made waits for the end of that.
	answerBy atomic.Pointer[time.Time]
}

// silent reports whether Redis was asked and has not answered in time.
func (c *timeoutClient) silent() bool {
	by := c.answerBy.Load()
	return by != nil && !time.Now().Before(*by)
}

var noAnswer = rueidis.NewErrorResult(ErrNoAnswer)

// Do implements rueidis.CoreClient.
func (c *timeoutClient) Do(ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if c.silent() {
		return noAnswer
	}
	ctx, done := c.wait(ctx, cmd)
	defer done()
	return inTime(ctx, c.Client.Do(ctx, cmd))[0]
}

// DoMulti implements rueidis.CoreClient.
func (c *timeoutClient) DoMulti(ctx context.Context, cmds ...rueidis.Completed) []rueidis.RedisResult {
	if c.silent() {
		return slices.Repeat([]rueidis.RedisResult{noAnswer}, len(cmds))
	}
	ctx, done := c.wait(ctx, cmds...)
	defer done()
	return inTime(ctx, c.Client.DoMulti(ctx, cmds...)...)
}

// DoCache implements rueidis.Client.
func (c *timeoutClient) DoCache(ctx context.Context, cmd rueidis.Cacheable, ttl time.Duration) rueidis.RedisResult {
	if c.silent() {
		return noAnswer
	}
	ctx, done := c.wait(ctx)
	defer done()
	return inTime(ctx, c.Client.DoCache(ctx, cmd, ttl))[0]
}

// DoMultiCache implements rueidis.Client.
func (c *timeoutClient) DoMultiCache(ctx context.Context, cmds ...rueidis.CacheableTTL) []rueidis.RedisResult {
	if c.silent() {
		return slices.Repeat([]rueidis.RedisResult{noAnswer}, len(cmds))
	}
	ctx, done := c.wait(ctx)
	defer done()
	return inTime(ctx, c.Client.DoMultiCache(ctx, cmds...)...)
}

// wait is the context of a wait for the answers to cmds. Whoever has them calls the
// function.
func (c *timeoutClient) wait(ctx context.Context, cmds ...rueidis.Completed) (context.Context, func()) {
	d := c.timeout
	for _, cmd := range cmds {
		if cmd.IsBlock() {
			news, ok := waitsForNews(cmd.Commands())
			if !ok {
				return ctx, func() {}
			}
			d += news
		}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, d, ErrNoAnswer)
	// The answer to the PING has as long again. So the next command of this caller
	// knows, with a fifth of the timeout to spare.
	overdue := time.AfterFunc(d-c.timeout*3/5, func() {
		if c.answerBy.CompareAndSwap(nil, new(time.Now().Add(c.timeout*2/5))) {
			c.ask()
		}
	})
	return ctx, func() {
		overdue.Stop()
		cancel()
	}
}

// waitsForNews is how long a command waits by itself: XREAD BLOCK milliseconds. It
// is false for another command, and for one that waits for ever.
func waitsForNews(cmd []string) (time.Duration, bool) {
	i := slices.Index(cmd, "BLOCK")
	if i < 0 || i+1 == len(cmd) {
		return 0, false
	}
	ms, err := strconv.ParseInt(cmd[i+1], 10, 64)
	return time.Duration(ms) * time.Millisecond, err == nil && ms > 0
}

// inTime says ErrNoAnswer where the wait has ended and not the caller's context.
func inTime(ctx context.Context, results ...rueidis.RedisResult) []rueidis.RedisResult {
	for i, r := range results {
		if errors.Is(r.NonRedisError(), context.DeadlineExceeded) && errors.Is(context.Cause(ctx), ErrNoAnswer) {
			results[i] = noAnswer
		}
	}
	return results
}

// ask finds out whether Redis answers, and asks again until it does.
func (c *timeoutClient) ask() {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout*2/5)
	defer cancel()
	err := c.Client.Do(ctx, c.Client.B().Ping().Build()).Error()
	if _, answered := rueidis.IsRedisErr(err); err == nil || answered || errors.Is(err, rueidis.ErrClosing) {
		if c.silent() {
			log.Action("redis").Info("redis answers again")
		}
		c.answerBy.Store(nil)
		return
	}
	if by := c.answerBy.Swap(&time.Time{}); !by.IsZero() { // the first PING; the time is over
		log.Action("redis").Warn("redis does not answer, commands fail at once until it does: %v", err)
	}
	time.AfterFunc(askAgain, c.ask)
}
