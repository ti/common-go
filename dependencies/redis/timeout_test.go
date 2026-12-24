package redis

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/rueidis"

	"github.com/ti/common-go/tools/ratelimit"
)

const patience = 3 * time.Second

// mute is a server that says nothing until it is told to. It counts how often it is
// asked whether it answers.
type mute struct {
	rueidis.Client // for its builder

	answers atomic.Bool
	says    rueidis.RedisResult // when it answers
	pings   atomic.Int64
}

func newMute(t *testing.T) *mute {
	t.Helper()
	c, _ := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{"127.0.0.1:1"}, ForceSingleClient: true})
	if c == nil {
		t.Fatal("no client")
	}
	t.Cleanup(c.Close)
	return &mute{Client: c}
}

func (m *mute) answer(ctx context.Context) rueidis.RedisResult {
	if m.answers.Load() {
		return m.says
	}
	<-ctx.Done()
	return rueidis.NewErrorResult(ctx.Err())
}

func (m *mute) Do(ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if cmd.Commands()[0] == "PING" {
		m.pings.Add(1)
	}
	return m.answer(ctx)
}

func (m *mute) DoMulti(ctx context.Context, _ ...rueidis.Completed) []rueidis.RedisResult {
	return []rueidis.RedisResult{m.answer(ctx), m.answer(ctx)}
}

func (m *mute) DoCache(ctx context.Context, _ rueidis.Cacheable, _ time.Duration) rueidis.RedisResult {
	return m.answer(ctx)
}

func (m *mute) DoMultiCache(ctx context.Context, _ ...rueidis.CacheableTTL) []rueidis.RedisResult {
	return []rueidis.RedisResult{m.answer(ctx), m.answer(ctx)}
}

// Whatever is asked, and by however many at once, in a context without an end: they
// wait once, the next ones do not wait, Redis is asked by one whether it answers
// again, and when it does everybody asks it again.
func TestAnOutageCostsOneWait(t *testing.T) {
	get := func(c rueidis.Client) rueidis.Completed { return c.B().Get().Key("k").Build() }
	cached := func(c rueidis.Client) rueidis.Cacheable { return c.B().Get().Key("k").Cache() }
	for name, tt := range map[string]struct {
		waits time.Duration
		ask   func(ctx context.Context, c rueidis.Client) error
	}{
		"Do": {patience, func(ctx context.Context, c rueidis.Client) error { return c.Do(ctx, get(c)).Error() }},
		"DoMulti": {patience, func(ctx context.Context, c rueidis.Client) error {
			return c.DoMulti(ctx, get(c), get(c))[1].Error()
		}},
		"DoCache": {patience, func(ctx context.Context, c rueidis.Client) error {
			return c.DoCache(ctx, cached(c), time.Minute).Error()
		}},
		"DoMultiCache": {patience, func(ctx context.Context, c rueidis.Client) error {
			return c.DoMultiCache(ctx, rueidis.CT(cached(c), time.Minute), rueidis.CT(cached(c), time.Minute))[1].Error()
		}},
		"XREAD BLOCK": {patience + 2*time.Second, func(ctx context.Context, c rueidis.Client) error {
			return c.Do(ctx, c.B().Xread().Block(2000).Streams().Key("k").Id("0").Build()).Error()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMute(t)
			synctest.Test(t, func(t *testing.T) {
				c := WithTimeout(m, patience)
				everybodyWaits := func(want time.Duration) {
					t.Helper()
					began := time.Now()
					var all sync.WaitGroup
					for range 100 {
						all.Go(func() {
							if err := tt.ask(context.Background(), c); !errors.Is(err, ErrNoAnswer) {
								t.Errorf("%v, want %v", err, ErrNoAnswer)
							}
						})
					}
					all.Wait()
					if took := time.Since(began); took != want {
						t.Errorf("they waited %v, want %v", took, want)
					}
				}

				everybodyWaits(tt.waits)
				for range 10 {
					everybodyWaits(0)
					time.Sleep(time.Second)
				}
				// Each question takes 2/5 of the timeout, and there is a pause between two.
				if n := m.pings.Load(); n < 5 || n > 8 {
					t.Errorf("Redis was asked %d times whether it answers", n)
				}

				m.answers.Store(true)
				time.Sleep(patience)
				asked := m.pings.Load()
				if err := tt.ask(context.Background(), c); err != nil {
					t.Errorf("Redis answers again: %v", err)
				}
				time.Sleep(time.Minute)
				if m.pings.Load() != asked {
					t.Error("Redis answers, and is still asked whether it does")
				}

				m.answers.Store(false)
				everybodyWaits(tt.waits)
				everybodyWaits(0)

				m.answers.Store(true) // nobody asks any more when the test ends
				time.Sleep(patience)
			})
		})
	}
}

// joining is a server behind a driver that keeps a PING for longer than its context
// lives, as one does that waits for a connection which another command is making.
type joining struct {
	*mute
	keeps time.Duration
}

func (j joining) Do(ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if cmd.Commands()[0] != "PING" {
		return j.mute.Do(ctx, cmd)
	}
	j.pings.Add(1)
	time.Sleep(j.keeps)
	if j.answers.Load() {
		return j.says
	}
	return rueidis.NewErrorResult(context.DeadlineExceeded)
}

// The next command knows of the outage, also when the driver does not say in time
// that the PING has no answer.
func TestAnOutageCostsOneWaitWhateverTheDriverDoes(t *testing.T) {
	m := newMute(t)
	synctest.Test(t, func(t *testing.T) {
		c := WithTimeout(joining{m, 2 * patience}, patience)
		get := func() error { return c.Do(context.Background(), c.B().Get().Key("k").Build()).Error() }
		began := time.Now()
		for range 10 {
			if err := get(); !errors.Is(err, ErrNoAnswer) {
				t.Errorf("%v, want %v", err, ErrNoAnswer)
			}
		}
		if took := time.Since(began); took != patience {
			t.Errorf("ten commands waited %v, want %v", took, patience)
		}
		m.answers.Store(true)
		time.Sleep(2 * patience)
		if err := get(); err != nil {
			t.Errorf("Redis answers again: %v", err)
		}
	})
}

// With the driver, and a server that accepts connections and says nothing from the
// start: the driver makes one when the first command and the PING need it.
func TestAnOutageAtTheStart(t *testing.T) {
	t.Parallel()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	var all sync.WaitGroup
	for range 40 {
		all.Go(func() {
			driver, _ := rueidis.NewClient(rueidis.ClientOption{
				InitAddress: []string{l.Addr().String()}, ForceSingleClient: true,
				Dialer: net.Dialer{Timeout: patience}, ConnWriteTimeout: patience,
			})
			if driver == nil {
				t.Error("no client")
				return
			}
			defer driver.Close()
			c := WithTimeout(driver, patience)
			if err := c.Do(context.Background(), c.B().Get().Key("k").Build()).Error(); err == nil {
				t.Error("an answer from a server that says nothing")
			}
			began := time.Now()
			err := c.Do(context.Background(), c.B().Get().Key("k").Build()).Error()
			if took := time.Since(began); took > patience/2 || !errors.Is(err, ErrNoAnswer) {
				t.Errorf("the second command: %v after %v", err, took)
			}
		})
	}
	all.Wait()
}

// busy is a server that answers everything, a PING included, after a moment, but not
// the commands for the key "slow".
type busy struct{ *mute }

func (b busy) Do(ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if slices.Contains(cmd.Commands(), "slow") {
		<-ctx.Done()
		return rueidis.NewErrorResult(ctx.Err())
	}
	time.Sleep(patience / 10)
	return b.answer(ctx)
}

// Commands without an answer are no outage while Redis answers a PING, however many
// they are and however they overlap.
func TestSlowCommandsAreNoOutage(t *testing.T) {
	m := newMute(t)
	m.answers.Store(true)
	synctest.Test(t, func(t *testing.T) {
		c := WithTimeout(busy{m}, patience)
		do := func(key string) error { return c.Do(t.Context(), c.B().Get().Key(key).Build()).Error() }
		var all sync.WaitGroup
		for i := range 200 {
			all.Go(func() {
				time.Sleep(time.Duration(i) * patience / 40)
				if err := do("slow"); !errors.Is(err, ErrNoAnswer) {
					t.Errorf("a slow command: %v, want %v", err, ErrNoAnswer)
				}
			})
			all.Go(func() {
				time.Sleep(time.Duration(i) * patience / 30)
				if err := do("k"); err != nil {
					t.Errorf("another command: %v", err)
				}
			})
		}
		all.Wait()
	})
}

// However an outage and its end fall together with commands and questions, the client
// asks Redis again soon after it is back.
func TestNeverSilentForGood(t *testing.T) {
	m := newMute(t)
	synctest.Test(t, func(t *testing.T) {
		keeps := patience * 2 / 3
		c := WithTimeout(joining{m, keeps}, patience)
		get := func() error { return c.Do(context.Background(), c.B().Get().Key("k").Build()).Error() }
		for range 200 {
			var all sync.WaitGroup
			for range 20 {
				all.Go(func() {
					time.Sleep(rand.N(patience))
					_ = get()
				})
			}
			time.Sleep(rand.N(3 * patience))
			m.answers.Store(true)
			// The question that is under way, the pause and the next one.
			time.Sleep(2*keeps + askAgain + time.Millisecond)
			if err := get(); err != nil {
				t.Fatalf("Redis has been back for %v: %v", 2*keeps+askAgain, err)
			}
			all.Wait()
			m.answers.Store(false)
		}
		m.answers.Store(true)
		time.Sleep(time.Minute)
	})
}

// A caller that waits for less time than the client learns nothing about Redis, and
// gets the error of its own context.
func TestACallerThatGivesUpFirst(t *testing.T) {
	m := newMute(t)
	synctest.Test(t, func(t *testing.T) {
		c := WithTimeout(m, patience)
		ctx, cancel := context.WithTimeout(t.Context(), patience/3)
		defer cancel()
		err := c.Do(ctx, c.B().Get().Key("k").Build()).Error()
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoAnswer) {
			t.Errorf("%v, want %v", err, context.DeadlineExceeded)
		}
		time.Sleep(time.Minute)
		if n := m.pings.Load(); n != 0 {
			t.Errorf("Redis was asked %d times whether it answers", n)
		}
	})
}

// One command can have no answer while Redis answers. The others do not suffer for it.
// Nor is there anything to wait for when the client is closed.
func TestOneCommandWithoutAnAnswer(t *testing.T) {
	for name, answer := range map[string]error{
		"an answer": nil, "an error": new(rueidis.RedisError), "the client is closed": rueidis.ErrClosing,
	} {
		t.Run(name, func(t *testing.T) {
			m := newMute(t)
			m.says = rueidis.NewErrorResult(answer)
			synctest.Test(t, func(t *testing.T) {
				c := WithTimeout(m, patience)
				time.AfterFunc(patience/3, func() { m.answers.Store(true) }) // for those who ask later
				if err := c.Do(t.Context(), c.B().Get().Key("k").Build()).Error(); !errors.Is(err, ErrNoAnswer) {
					t.Errorf("%v, want %v", err, ErrNoAnswer)
				}
				if err := c.Do(t.Context(), c.B().Get().Key("k").Build()).Error(); !errors.Is(err, answer) {
					t.Errorf("the next command: %v, want %v", err, answer)
				}
				time.Sleep(time.Minute)
				if n := m.pings.Load(); n != 1 {
					t.Errorf("Redis was asked %d times whether it answers", n)
				}
			})
		})
	}
}

func TestTimeoutIsOffUntilItIsSet(t *testing.T) {
	m := newMute(t)
	for _, d := range []time.Duration{0, -time.Second} {
		if c := WithTimeout(m, d); c != rueidis.Client(m) {
			t.Errorf("WithTimeout(%v) is another client", d)
		}
	}
	for value, want := range map[string]time.Duration{"": 0, "3s": patience, "250ms": 250 * time.Millisecond, "3": -1, "0s": -1, "-1s": -1, "soon": -1} {
		if got, err := answerTimeout(value); (err != nil) != (want < 0) || (err == nil && got != want) {
			t.Errorf("answerTimeout(%q) = %v, %v, want %v", value, got, err, want)
		}
	}
}

// With the driver and a server that is away: the first command ends in time, the next
// ones at once, and Redis is asked again when it is back.
func TestTimeoutOnAServer(t *testing.T) {
	for name, away := range map[string]func(*gate){
		"stopped": (*gate).stop, "gone": (*gate).leave, "replaced": (*gate).lose,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGate(t)
			r, err := New(t.Context(), g.uri+"?timeout="+patience.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Close(context.Background()) })
			read := func() error {
				return r.Client().Do(context.Background(), r.Client().B().Get().Key("common-go:none").Build()).Error()
			}
			// The driver takes one of its connections by chance and makes it at the first use. So
			// many reads at once need all of them.
			onEach := func() error {
				var (
					all  sync.WaitGroup
					errs = make([]error, 64)
				)
				for i := range errs {
					all.Go(func() {
						if err := read(); !rueidis.IsRedisNil(err) {
							errs[i] = fmt.Errorf("read: %w", err)
						}
					})
				}
				all.Wait()
				return errors.Join(errs...)
			}
			if err := onEach(); err != nil {
				t.Fatal(err)
			}

			away(g)
			left := time.Now()
			if err := read(); err == nil || rueidis.IsRedisNil(err) {
				t.Fatalf("%v from a server that is away", err)
			}
			if took := time.Since(left); took > 2*patience {
				t.Errorf("the first command waited %v", took)
			}
			began := time.Now()
			for range 1000 {
				if err := read(); !errors.Is(err, ErrNoAnswer) {
					t.Fatalf("%v, want %v", err, ErrNoAnswer)
				}
				if err := r.Cmdable().Get(context.Background(), "common-go:none").Err(); !errors.Is(err, ErrNoAnswer) {
					t.Fatalf("Cmdable: %v, want %v", err, ErrNoAnswer)
				}
				limit := ratelimit.Limit{Rate: 1, Period: time.Minute, Burst: 1}
				if _, err := r.RateLimiter().Take(context.Background(), "common-go:none", limit, 1); !errors.Is(err, ErrNoAnswer) {
					t.Fatalf("RateLimiter: %v, want %v", err, ErrNoAnswer)
				}
			}
			if took := time.Since(began); took > patience {
				t.Errorf("three thousand more waited %v", took)
			}

			// By itself the driver gives a connection up after ten seconds.
			g.back(t)
			for err := onEach(); err != nil; err = onEach() {
				if time.Since(left) > 3*patience {
					t.Fatalf("the server is back, and is not asked: %v", err)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}

// An error can be an answer, and a wait for news is not one for an answer.
func TestWhatIsNoOutage(t *testing.T) {
	r, err := New(t.Context(), newGate(t).uri+"?timeout=1s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	c := r.Client()
	if err := c.Do(t.Context(), c.B().Arbitrary("NOSUCHCOMMAND").Build()).Error(); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Errorf("a command that does not exist: %v", err)
	}
	for name, wait := range map[string]rueidis.Completed{
		"XREAD": c.B().Xread().Block(2500).Streams().Key("common-go:none").Id("0").Build(),
		"BLPOP": c.B().Blpop().Key("common-go:none").Timeout(2.5).Build(),
	} {
		began := time.Now()
		err := c.Do(t.Context(), wait).Error()
		if took := time.Since(began); !rueidis.IsRedisNil(err) || took < 2500*time.Millisecond {
			t.Errorf("a wait for news with %s: %v after %v", name, err, took)
		}
	}
	if err := c.Do(t.Context(), c.B().Get().Key("common-go:none").Build()).Error(); !rueidis.IsRedisNil(err) {
		t.Errorf("the next command: %v", err)
	}
}

// gate stands before the server of the tests, so that it can be away and come back.
type gate struct {
	uri string // of the server, through the gate
	to  string

	mu       sync.Mutex
	listener net.Listener  // nil: the server is gone
	open     chan struct{} // closed: everything passes
	conns    []net.Conn
	servers  int // that are lost
}

func newGate(t *testing.T) *gate {
	t.Helper()
	server := os.Getenv("TEST_REDIS_URI")
	if server == "" {
		t.Skip("TEST_REDIS_URI is not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{to: u.Host, open: make(chan struct{})}
	close(g.open)
	for g.listener == nil {
		// Not one of the ports that the system gives away: it is free until the server is back.
		u.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(20000+rand.IntN(10000)))
		if err := g.listen(t.Context(), u.Host); err != nil && !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatal(err)
		}
	}
	g.uri = u.String()
	t.Cleanup(g.leave)
	return g
}

func (g *gate) listen(ctx context.Context, address string) error {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.listener = l
	g.mu.Unlock()
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", g.to)
			if err != nil {
				_ = in.Close()
				continue
			}
			g.mu.Lock()
			g.conns = append(g.conns, in, out)
			server := g.servers
			g.mu.Unlock()
			go g.pass(out, in, server)
			go g.pass(in, out, server)
		}
	}()
	return nil
}

func (g *gate) pass(to, from net.Conn, server int) {
	defer func() { _, _ = to.Close(), from.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if err != nil {
			return
		}
		g.mu.Lock()
		open := g.open
		g.mu.Unlock()
		<-open

		g.mu.Lock()
		lost := server != g.servers
		g.mu.Unlock()
		if lost {
			continue
		}
		if _, err := to.Write(buf[:n]); err != nil {
			return
		}
	}
}

// stop holds everything back. The server accepts who comes and says nothing, as a
// process that is stopped does.
func (g *gate) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = make(chan struct{})
}

// lose is stop, but it is another server that comes back at the address: the
// connections of now say nothing for ever, and nobody closes them.
func (g *gate) lose() {
	g.stop()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.servers++
}

// leave closes the connections and accepts no other.
func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listener != nil {
		_ = g.listener.Close()
		g.listener = nil
	}
	for _, c := range g.conns {
		_ = c.Close()
	}
	g.conns = nil
	select {
	case <-g.open:
	default:
		close(g.open)
	}
}

func (g *gate) back(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	gone := g.listener == nil
	select {
	case <-g.open:
	default:
		close(g.open)
	}
	g.mu.Unlock()
	if gone {
		u, err := url.Parse(g.uri)
		if err == nil {
			err = g.listen(t.Context(), u.Host)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}
