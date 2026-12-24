package http

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// attempts is a RoundTripper that answers from a function and notes when it was
// asked. It panics after 100 calls: under synctest a loop without an end does
// not wait, so it would run until the memory is used up.
type attempts struct {
	answer func(n int, req *http.Request) (*http.Response, error)

	mu sync.Mutex
	at []time.Time
}

func (a *attempts) RoundTrip(req *http.Request) (*http.Response, error) {
	a.mu.Lock()
	a.at = append(a.at, time.Now())
	n := len(a.at)
	a.mu.Unlock()
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	if n > 100 {
		panic("more than 100 attempts")
	}
	return a.answer(n, req)
}

// gaps returns the time between the attempts.
func (a *attempts) gaps() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	var gaps []time.Duration
	for i := 1; i < len(a.at); i++ {
		gaps = append(gaps, a.at[i].Sub(a.at[i-1]))
	}
	return gaps
}

func (a *attempts) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.at)
}

func answer(code int, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader("ok"))}
}

func errDial() error { return &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")} }

// uriClient is a client with these URI parameters on rt.
func uriClient(t *testing.T, query string, rt http.RoundTripper) *HTTP {
	t.Helper()
	return newTestClient(t, "http://users.invalid?metrics=false&"+query, WithHTTPClient(&http.Client{Transport: rt}))
}

// What is repeated, for the client with try=2 and for an http.Client of the
// caller with Retry.
func TestRetryRules(t *testing.T) {
	for _, tt := range []struct {
		name   string
		method string
		key    bool
		code   int
		err    error
		want   int
	}{
		{"GET 502", http.MethodGet, false, 502, nil, 3},
		{"GET 503", http.MethodGet, false, 503, nil, 3},
		{"PUT 504", http.MethodPut, false, 504, nil, 3},
		{"GET 500", http.MethodGet, false, 500, nil, 1},
		{"GET 429", http.MethodGet, false, 429, nil, 1},
		{"POST 503", http.MethodPost, false, 503, nil, 1},
		{"POST 503 with a key", http.MethodPost, true, 503, nil, 3},
		{"PATCH 502", http.MethodPatch, false, 502, nil, 1},
		{"DELETE reset", http.MethodDelete, false, 0, io.ErrUnexpectedEOF, 3},
		{"POST reset", http.MethodPost, false, 0, io.ErrUnexpectedEOF, 1},
		{"POST reset with a key", http.MethodPost, true, 0, io.ErrUnexpectedEOF, 3},
		{"POST dial", http.MethodPost, false, 0, errDial(), 3},
		{"GET canceled", http.MethodGet, false, 0, context.Canceled, 1},
		{"GET timeout", http.MethodGet, false, 0, context.DeadlineExceeded, 1},
	} {
		send := map[string]func(t *testing.T, rt http.RoundTripper, header http.Header){
			"try": func(t *testing.T, rt http.RoundTripper, header http.Header) {
				_ = uriClient(t, "try=2", rt).Request(t.Context(), tt.method, "/", header, "x", nil)
			},
			"Retry": func(t *testing.T, rt http.RoundTripper, header http.Header) {
				req, err := http.NewRequestWithContext(t.Context(), tt.method, "http://users.invalid/", strings.NewReader("x"))
				if err != nil {
					t.Fatal(err)
				}
				req.Header = header
				if resp, err := (&http.Client{Transport: Retry(rt, 2, 0)}).Do(req); err == nil {
					_ = resp.Body.Close()
				}
			},
		}
		for way, do := range send {
			t.Run(way+"/"+tt.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					rt := &attempts{answer: func(_ int, req *http.Request) (*http.Response, error) {
						if b, err := io.ReadAll(req.Body); err != nil || string(b) != "x" {
							t.Errorf("body = %q, %v", b, err)
						}
						if tt.err != nil {
							return nil, tt.err
						}
						return answer(tt.code), nil
					}}
					header := http.Header{}
					if tt.key {
						header.Set("Idempotency-Key", "k1")
					}
					do(t, rt, header)
					if got := rt.count(); got != tt.want {
						t.Fatalf("%d attempts, want %d", got, tt.want)
					}
				})
			})
		}
	}
}

// However much is configured, there is an end, and a pause before each attempt.
func TestRetryHasAnEnd(t *testing.T) {
	for query, least := range map[string]time.Duration{ // half of the backoff: the rest is jitter
		"try=1000000&backoff=1ns": 500 * time.Microsecond,
		"try=1000000&backoff=0s":  50 * time.Millisecond,
		"try=1000000&backoff=-1s": 50 * time.Millisecond,
	} {
		t.Run(query, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &attempts{answer: func(int, *http.Request) (*http.Response, error) {
					return answer(503, "Retry-After", "0"), nil
				}}
				if err := uriClient(t, query, rt).Request(t.Context(), http.MethodGet, "/", nil, nil, nil); err == nil {
					t.Fatal("want an error")
				}
				if got := rt.count(); got != 11 {
					t.Errorf("%d attempts, want 11", got)
				}
				for _, gap := range rt.gaps() {
					if gap < least {
						t.Errorf("a pause of %v, want at least %v", gap, least)
					}
				}
			})
		})
	}
}

// Retry-After is waited for, unless the caller would be gone by then.
func TestRetryAfter(t *testing.T) {
	const none = -1
	for _, tt := range []struct {
		name    string
		header  func() string
		query   string
		timeout time.Duration // of the context
		min     time.Duration // none: the first answer is returned at once
		max     time.Duration
	}{
		{name: "seconds", header: func() string { return "7" }, min: 7 * time.Second, max: 7 * time.Second},
		{name: "date", header: func() string { return time.Now().Add(9 * time.Second).UTC().Format(http.TimeFormat) }, min: 8 * time.Second, max: 9 * time.Second},
		{name: "past date", header: func() string { return time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat) }, max: time.Second},
		{name: "zero", header: func() string { return "0" }, max: time.Second},
		{name: "not valid", header: func() string { return "soon" }, max: time.Second},
		{name: "a day", header: func() string { return "86400" }, min: none},
		{name: "more than fits", header: func() string { return "9223372036854775807" }, min: none},
		{name: "more than a number", header: func() string { return "99999999999999999999999" }, min: none},
		{name: "after the deadline", header: func() string { return "7" }, timeout: 5 * time.Second, min: none},
		{name: "longer than the timeout", header: func() string { return "7" }, query: "&timeout=5s", min: none},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if tt.timeout > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.timeout)
					defer cancel()
				}
				rt := &attempts{answer: func(n int, _ *http.Request) (*http.Response, error) {
					if n == 1 {
						return answer(503, "Retry-After", tt.header()), nil
					}
					return answer(200), nil
				}}
				start := time.Now()
				err := uriClient(t, "try=1"+tt.query, rt).Request(ctx, http.MethodGet, "/", nil, nil, nil)
				waited := time.Since(start)
				if tt.min == none {
					if err == nil || rt.count() != 1 || waited != 0 {
						t.Fatalf("err = %v after %d attempts and %v, want the first answer at once", err, rt.count(), waited)
					}
					return
				}
				if err != nil || rt.count() != 2 || waited < tt.min || waited > tt.max || waited == 0 {
					t.Fatalf("err = %v after %d attempts and %v, want a wait of %v to %v", err, rt.count(), waited, tt.min, tt.max)
				}
			})
		})
	}
}

// The timeout of an http.Client is for all attempts of its transport: an answer
// that is there is better than a timeout.
func TestRetryWithinClientTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &attempts{answer: func(int, *http.Request) (*http.Response, error) {
			return answer(503, "Retry-After", "2"), nil
		}}
		client := &http.Client{Timeout: 5 * time.Second, Transport: Retry(rt, 5, 0)}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://users.invalid/", nil)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || rt.count() != 3 || time.Since(start) != 4*time.Second {
			t.Fatalf("status %d after %d attempts and %v", resp.StatusCode, rt.count(), time.Since(start))
		}
	})
}

// The end of the context ends the wait.
func TestRetryWaitEndsWithContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(3*time.Second, cancel)
		rt := &attempts{answer: func(int, *http.Request) (*http.Response, error) {
			return answer(503, "Retry-After", "20"), nil
		}}
		start := time.Now()
		err := uriClient(t, "try=2", rt).Request(ctx, http.MethodGet, "/", nil, nil, nil)
		if !errors.Is(err, context.Canceled) || time.Since(start) != 3*time.Second || rt.count() != 1 {
			t.Fatalf("err = %v after %v and %d attempts", err, time.Since(start), rt.count())
		}
	})
}

// onceBody is a body that http.NewRequest knows no GetBody for.
type onceBody struct {
	io.Reader
	closed atomic.Int32
}

func (b *onceBody) Close() error { b.closed.Add(1); return nil }

// A body that can be taken only once is sent once. It is still there for the
// next attempt when the one before had no connection.
func TestRetryBodyWithoutGetBody(t *testing.T) {
	for _, tt := range []struct {
		name  string
		first func(req *http.Request) (*http.Response, error)
		want  int
	}{
		{"not sent", func(*http.Request) (*http.Response, error) { return nil, errDial() }, 2},
		{"sent, 503", func(req *http.Request) (*http.Response, error) {
			_, _ = io.Copy(io.Discard, req.Body)
			return answer(503), nil
		}, 1},
		{"sent, not read, 503", func(*http.Request) (*http.Response, error) { return answer(503), nil }, 1},
		{"sent, reset", func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }, 1},
		{"read by a transport before the dial", func(req *http.Request) (*http.Response, error) {
			_, _ = io.Copy(io.Discard, req.Body)
			return nil, errDial()
		}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				body := &onceBody{Reader: strings.NewReader("whole")}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://users.invalid/", body)
				if err != nil {
					t.Fatal(err)
				}
				rt := &attempts{answer: func(n int, req *http.Request) (*http.Response, error) {
					if n == 1 {
						return tt.first(req)
					}
					if b, err := io.ReadAll(req.Body); err != nil || string(b) != "whole" {
						t.Errorf("body = %q, %v", b, err)
					}
					return answer(200), nil
				}}
				resp, err := Retry(rt, 2, 0).RoundTrip(req)
				if err == nil {
					_ = resp.Body.Close()
				}
				if rt.count() != tt.want {
					t.Errorf("%d attempts, want %d", rt.count(), tt.want)
				}
				if n := body.closed.Load(); n != 1 {
					t.Errorf("the body was closed %d times, want once", n)
				}
			})
		})
	}
}

// refuseFirst closes the first connections as soon as something arrives on them.
type refuseFirst struct {
	net.Listener
	left atomic.Int32
}

func (l *refuseFirst) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || l.left.Add(-1) < 0 {
			return c, err
		}
		_, _ = c.Read(make([]byte, 1))
		_ = c.Close()
	}
}

// A TLS handshake that fails has sent nothing of the request: a POST is
// repeated too, also one with a body that can be taken only once.
func TestRetryTLSHandshake(t *testing.T) {
	newServer := func(t *testing.T) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = io.Copy(w, r.Body)
		}))
		l := &refuseFirst{Listener: srv.Listener}
		l.left.Store(2)
		srv.Listener = l
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv, &calls
	}
	t.Run("try", func(t *testing.T) {
		srv, calls := newServer(t)
		h := newTestClient(t, srv.URL+"?try=2&backoff=1ms", WithHTTPClient(srv.Client()))
		var body string
		if err := h.Request(t.Context(), http.MethodPost, "/", nil, "x", &body); err != nil || body != "x" || calls.Load() != 1 {
			t.Fatalf("err = %v, body = %q, %d calls", err, body, calls.Load())
		}
	})
	t.Run("Retry", func(t *testing.T) {
		srv, calls := newServer(t)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, &onceBody{Reader: strings.NewReader("stream")})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := Retry(srv.Client().Transport, 2, time.Millisecond).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "stream" || calls.Load() != 1 {
			t.Fatalf("err = %v, body = %q, %d calls", err, b, calls.Load())
		}
	})
}

// A POST on a kept connection that the server closes may have been handled.
func TestRetryResetOnKeptConnection(t *testing.T) {
	var calls atomic.Int32
	srv, conns := countingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 2 {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte("ok"))
	})
	h := newTestClient(t, srv.URL+"?try=2&backoff=1ms")
	post := func(header http.Header) error {
		return h.Request(t.Context(), http.MethodPost, "/", header, "x", nil)
	}
	if err := post(nil); err != nil {
		t.Fatal(err)
	}
	if err := post(nil); err == nil || calls.Load() != 2 || conns.Load() != 1 {
		t.Fatalf("err = %v, %d calls on %d connections, want an error after 2 on 1", err, calls.Load(), conns.Load())
	}
	calls.Store(1)
	if err := post(http.Header{"Idempotency-Key": {"k1"}}); err != nil || calls.Load() != 3 {
		t.Fatalf("with a key: err = %v, %d calls", err, calls.Load())
	}
}

// The request before a redirect was handled, so a target that cannot be reached
// is no reason to send it again.
func TestRetryNotAfterRedirect(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	var calls atomic.Int32
	srv, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, gone.URL, http.StatusSeeOther)
	})
	h := newTestClient(t, srv.URL+"?try=2&backoff=1ms")
	if err := h.Request(t.Context(), http.MethodPost, "/", nil, "x", nil); err == nil {
		t.Fatal("want an error")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("the POST was sent %d times, want once", n)
	}
}

// The body of an answer that is dropped costs neither time nor memory, and a
// short one not its connection.
func TestRetryDropsBody(t *testing.T) {
	const enough = 64 << 20
	for _, tt := range []struct {
		name  string
		body  func(w http.ResponseWriter, r *http.Request)
		conns int32
	}{
		{"short", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "try later") }, 1},
		{"never ends", func(w http.ResponseWriter, _ *http.Request) {
			b := make([]byte, 32<<10)
			for sent := 0; sent < enough; sent += len(b) {
				if _, err := w.Write(b); err != nil {
					return
				}
			}
			t.Errorf("the client took %d MiB of a dropped answer", enough>>20)
		}, 2},
		{"never comes", func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv, conns := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					tt.body(w, r)
					return
				}
				_, _ = w.Write([]byte("ok"))
			})
			h := newTestClient(t, srv.URL+"?try=1&backoff=1ms&timeout=20s")
			start := time.Now()
			var body string
			if err := h.Request(t.Context(), http.MethodGet, "/", nil, nil, &body); err != nil || body != "ok" {
				t.Fatalf("err = %v, body = %q", err, body)
			}
			if n := conns.Load(); n != tt.conns {
				t.Errorf("%d connections, want %d", n, tt.conns)
			}
			if waited := time.Since(start); waited >= 20*time.Second {
				t.Errorf("the retry came after %v: it waited for the timeout of the dropped answer", waited)
			}
		})
	}
}

// The dialer's timeout is a failed attempt; that of the client is the end.
func TestRetryDialTimeout(t *testing.T) {
	for _, tt := range []struct {
		name   string
		dialer time.Duration
		client string
		want   int32
	}{
		{"of the dialer", time.Second, "10s", 3},
		{"of the client", 10 * time.Second, "1s", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var dials atomic.Int32
				tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					dials.Add(1)
					ctx, cancel := context.WithTimeout(ctx, tt.dialer)
					defer cancel()
					<-ctx.Done()
					return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
				}}
				h := uriClient(t, "try=2&timeout="+tt.client, tr)
				if err := h.Request(t.Context(), http.MethodPost, "/", nil, "x", nil); err == nil {
					t.Fatal("want an error")
				}
				if n := dials.Load(); n != tt.want {
					t.Fatalf("%d attempts, want %d", n, tt.want)
				}
			})
		})
	}
}

// Download is a GET, and nothing was written before its answer is accepted.
func TestRetryDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &attempts{answer: func(n int, _ *http.Request) (*http.Response, error) {
			if n < 3 {
				return answer(503), nil
			}
			return answer(200), nil
		}}
		var out strings.Builder
		if _, err := uriClient(t, "try=2", rt).Download(t.Context(), "/f", &out); err != nil || out.String() != "ok" {
			t.Fatalf("err = %v, wrote %q", err, out.String())
		}
	})
}

// Each attempt has the cookies of the jar once.
func TestRetryCookies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		jar.SetCookies(&url.URL{Scheme: "http", Host: "users.invalid"}, []*http.Cookie{{Name: "a", Value: "1"}})
		rt := &attempts{answer: func(_ int, req *http.Request) (*http.Response, error) {
			if got := req.Header.Get("Cookie"); got != "a=1" {
				t.Errorf("Cookie = %q", got)
			}
			return answer(503), nil
		}}
		h := newTestClient(t, "http://users.invalid?try=2&metrics=false", WithHTTPClient(&http.Client{Transport: rt, Jar: jar}))
		_ = h.Request(t.Context(), http.MethodGet, "/", nil, nil, nil)
		if rt.count() != 3 {
			t.Fatalf("%d attempts, want 3", rt.count())
		}
	})
}

type idleCloser struct {
	http.RoundTripper
	closed int
}

func (c *idleCloser) CloseIdleConnections() { c.closed++ }

// Off without tries, and idle connections are closed through it.
func TestRetryWraps(t *testing.T) {
	next := &idleCloser{RoundTripper: http.DefaultTransport}
	if got := Retry(next, 0, time.Second); got != http.RoundTripper(next) {
		t.Fatalf("Retry with 0 tries = %T, want the RoundTripper it was given", got)
	}
	(&http.Client{Transport: Retry(next, 1, 0)}).CloseIdleConnections()
	if next.closed != 1 {
		t.Fatalf("idle connections were closed %d times, want once", next.closed)
	}
	if got := Retry(nil, 1, 0).(*retryTransport).next; got != http.DefaultTransport {
		t.Fatalf("Retry(nil) uses %T", got)
	}
}
