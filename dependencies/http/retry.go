package http

import (
	"context"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxTries bounds the retries of one request, whatever is configured.
	maxTries = 10
	// defaultBackoff is the delay before the first retry, minBackoff the
	// smallest one that can be set: retries never follow without a pause.
	defaultBackoff = 100 * time.Millisecond
	minBackoff     = time.Millisecond
	// maxRetryAfter is the longest Retry-After that is waited for.
	maxRetryAfter = 30 * time.Second
)

// Retry returns a RoundTripper that sends a request through next and, when the
// attempt fails, up to tries more times (at most 10). It is try=N of the URI
// for an [http.Client] of your own:
//
//	client := &http.Client{
//		Timeout:   10 * time.Second, // for all attempts together
//		Transport: dephttp.Retry(http.DefaultTransport, 2, 0),
//	}
//
// What is repeated:
//
//   - a request that was not sent, because no connection came about (dial, TLS
//     handshake, proxy): with every method;
//   - another transport error, or a 502, 503 or 504: only if the method is
//     idempotent or the request has an Idempotency-Key header, and only if it
//     has no body or a GetBody to take it from again. [http.NewRequest] sets
//     GetBody for a bytes.Reader, a bytes.Buffer and a strings.Reader.
//
// The delay is backoff (0: 100ms), doubled for each attempt, with jitter, or
// the Retry-After of the answer when that is longer. Where the context ends
// before the delay does, or Retry-After is more than 30s, the last answer or
// error is returned at once.
//
// A nil next is [http.DefaultTransport]. With tries <= 0 Retry returns next.
func Retry(next http.RoundTripper, tries int, backoff time.Duration) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	if tries <= 0 {
		return next
	}
	return &retryTransport{next: next, retry: newRetrier(tries, backoff)}
}

type retryTransport struct {
	next  http.RoundTripper
	retry retrier
}

// RoundTrip implements [http.RoundTripper].
func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, _, err := t.retry.do(req, t.next.RoundTrip)
	return resp, err
}

// CloseIdleConnections is what [http.Client.CloseIdleConnections] calls.
func (t *retryTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// retrier repeats failed attempts. The zero value sends once.
type retrier struct {
	tries         int
	backoff       time.Duration
	maxRetryAfter time.Duration
	nonIdempotent bool // repeat every method after the request may have been sent
}

func newRetrier(tries int, backoff time.Duration) retrier {
	if backoff <= 0 {
		backoff = defaultBackoff
	}
	return retrier{
		tries:         min(max(tries, 0), maxTries),
		backoff:       max(backoff, minBackoff),
		maxRetryAfter: maxRetryAfter,
	}
}

// do sends req until an attempt succeeds, fails for good, or none is left. It
// returns the last answer or error, and the number of attempts.
func (r retrier) do(req *http.Request, send func(*http.Request) (*http.Response, error)) (*http.Response, int, error) {
	if r.tries <= 0 {
		resp, err := send(req)
		return resp, 1, err
	}
	ctx := req.Context()
	body := req.Body
	var held *heldBody
	if body != nil && body != http.NoBody && req.GetBody == nil {
		held = &heldBody{ReadCloser: body}
		defer held.release()
		body = held
	}
	for attempt := 1; ; attempt++ {
		var conn connTrace
		// A copy with headers of its own: http.Client adds its cookies to them.
		out := req.Clone(httptrace.WithClientTrace(ctx, conn.hooks()))
		out.Body = body
		resp, err := send(out)
		if attempt > r.tries || ctx.Err() != nil || !r.repeats(req, held, resp, err, conn.unsent(err)) {
			return resp, attempt, err
		}
		delay, ok := r.delay(ctx, attempt, resp)
		if !ok {
			return resp, attempt, err
		}
		if resp != nil && resp.Body != nil {
			// The transport reads what is left of a short body, so that the
			// connection can be used again, and gives up on a long or slow one.
			_ = resp.Body.Close()
		}
		if err = sleepCtx(ctx, delay); err != nil {
			return nil, attempt, err
		}
		if req.GetBody != nil {
			if body, err = req.GetBody(); err != nil {
				return nil, attempt, err
			}
		}
	}
}

// repeats reports whether the outcome of an attempt is worth another one.
func (r retrier) repeats(req *http.Request, held *heldBody, resp *http.Response, err error, unsent bool) bool {
	if held != nil && (!unsent || held.used.Load()) {
		return false // the body cannot be taken again
	}
	repeatable := r.nonIdempotent || isIdempotent(req.Method) || req.Header.Get("Idempotency-Key") != ""
	if err == nil {
		switch resp.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return repeatable
		}
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// The timeout of the dialer is one of these too, and leaves the
		// request unsent. That of an http.Client is the end of the request.
		_, dial := errors.AsType[*net.OpError](err)
		return unsent && dial
	}
	return unsent || repeatable
}

// delay returns how long to wait after the attempt with this number, and false
// when it is not worth waiting.
func (r retrier) delay(ctx context.Context, attempt int, resp *http.Response) (time.Duration, bool) {
	d := retryDelay(r.backoff, attempt-1)
	if resp != nil {
		after := retryAfter(resp.Header.Get("Retry-After"))
		if after > r.maxRetryAfter {
			return 0, false
		}
		d = max(d, after)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d {
		return 0, false
	}
	return d, true
}

// retryAfter reads a Retry-After header: seconds or a date (RFC 9110 §10.2.3).
// It is 0 for one that is missing, past or not valid.
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	seconds, err := strconv.ParseUint(v, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		if seconds > uint64(math.MaxInt64/time.Second) {
			return math.MaxInt64
		}
		return time.Duration(seconds) * time.Second
	}
	date, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	return max(time.Until(date), 0)
}

// isIdempotent reports whether a request with this method can be repeated
// safely (RFC 9110 §9.2.2).
func isIdempotent(method string) bool {
	switch method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace,
		http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// retryDelay is exponential backoff with jitter: base·2^attempt, capped at
// max(2s, base), randomized to the upper half so retries don't synchronize.
func retryDelay(base time.Duration, attempt int) time.Duration {
	limit := max(2*time.Second, base)
	d := base << min(attempt, 16)
	if d <= 0 || d > limit {
		d = limit
	}
	half := d / 2
	return half + rand.N(half+1)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// connTrace notes whether an attempt got a connection.
type connTrace struct{ asked, got atomic.Bool }

func (c *connTrace) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn: func(string) { c.asked.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { c.got.Store(true) },
	}
}

// unsent reports whether nothing of the request was sent before err. A redirect
// counts as sent: the request before it has got a connection.
func (c *connTrace) unsent(err error) bool {
	if err == nil || c.got.Load() {
		return false
	}
	if c.asked.Load() {
		return true
	}
	// A RoundTripper that does not report its connections.
	opErr, ok := errors.AsType[*net.OpError](err)
	return ok && opErr.Op == "dial"
}

// heldBody is a body that can be taken only once. A transport closes the body
// of a request that it could not send; this one stays open until release, for
// the next attempt.
type heldBody struct {
	io.ReadCloser
	used atomic.Bool

	mu               sync.Mutex
	closed, released bool
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.used.Store(true)
	return b.ReadCloser.Read(p)
}

func (b *heldBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.released {
		return b.ReadCloser.Close()
	}
	return nil
}

func (b *heldBody) release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released = true
	if b.closed {
		_ = b.ReadCloser.Close()
	}
}
