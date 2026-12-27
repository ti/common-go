// Package caller says how a call ends whose caller no longer waits for it: it
// has gone, or the time is over that it gave the call.
//
// The layers of a server share what they know of the caller through the context
// of the call. So its answer, its metrics and its line in the log agree, and
// none of them takes for the caller's doing what a handler has canceled.
package caller

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// StatusGone is the status in the access log of a request whose client has
// gone. HTTP has none for it; this is the one that proxies use.
const StatusGone = 499

type caller struct {
	ctx      context.Context // ends when the caller goes; no other context of the call says so
	deadline time.Time       // the one the caller has set, or zero
	settled  atomic.Bool     // the caller has nothing to do with how the call ends
}

type contextKey struct{}

func from(ctx context.Context) *caller {
	c, _ := ctx.Value(contextKey{}).(*caller)
	return c
}

// NewContext returns a context that knows the caller of a call. ctx is the
// context of the transport, which has the deadline of the caller and no other.
// It is returned as it is when it knows the caller already.
func NewContext(ctx context.Context) context.Context {
	if from(ctx) != nil {
		return ctx
	}
	deadline, _ := ctx.Deadline()
	return context.WithValue(ctx, contextKey{}, &caller{ctx: ctx, deadline: deadline})
}

// NewRequest returns r with a context that knows its caller. The deadline is
// the one of the headers: which handler applies it, and when, is not known yet.
//
// A WebSocket is left to the handler that takes it over. The server no longer
// sees when its client goes.
func NewRequest(r *http.Request) *http.Request {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return r
	}
	c := &caller{ctx: r.Context()}
	if d := timeout(r.Header); d > 0 {
		c.deadline = time.Now().Add(d)
	}
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, c))
}

// grpcUnits are the units of a Grpc-Timeout.
var grpcUnits = map[byte]time.Duration{
	'H': time.Hour, 'M': time.Minute, 'S': time.Second,
	'm': time.Millisecond, 'u': time.Microsecond, 'n': time.Nanosecond,
}

// timeout is the time a request gives its call, or 0.
func timeout(h http.Header) time.Duration {
	v, unit := h.Get("Connect-Timeout-Ms"), time.Millisecond
	if v == "" {
		if v = h.Get("Grpc-Timeout"); v == "" {
			return 0
		}
		last := len(v) - 1
		v, unit = v[:last], grpcUnits[v[last]]
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 || unit == 0 || n > math.MaxInt64/int64(unit) {
		return 0
	}
	return time.Duration(n) * unit
}

// Panicked notes that the handler of the call panicked. That is a fault,
// whether or not somebody waits for the answer.
func Panicked(ctx context.Context) {
	if c := from(ctx); c != nil {
		c.settled.Store(true)
	}
}

// EndedByServer returns the error of a call that the server has ended with
// end, whatever its handler has made of it (err): end, unless the handler has
// succeeded or panicked. The server may have closed the connection for it, so
// that no longer says that the caller has gone.
func EndedByServer(ctx context.Context, end, err error) error {
	if c := from(ctx); err == nil || c != nil && c.settled.Swap(true) {
		return err
	}
	return end
}

// ended returns Canceled when the caller has gone, DeadlineExceeded when its
// deadline is over, and OK while it waits.
//
// The deadline comes first: at that moment the gRPC transport cancels the
// context, mostly before the context's own timer does, and a client that sent
// the deadline closes its connection.
func (c *caller) ended() codes.Code {
	switch {
	case c == nil || c.settled.Load():
		return codes.OK
	case !c.deadline.IsZero() && !time.Now().Before(c.deadline):
		return codes.DeadlineExceeded
	case c.ctx.Err() != nil && !c.unreadable():
		return codes.Canceled
	}
	return codes.OK
}

// unreadable reports whether the transport has ended the call because it could
// not read a message of the caller, who still waits for the answer. connect-go
// does that with a call over WebSocket: the cause is the error of the message.
func (c *caller) unreadable() bool {
	return connect.CodeOf(context.Cause(c.ctx)) == connect.CodeInvalidArgument
}

// Outcome returns the error a call ends with. When its caller no longer waits,
// that is Canceled or DeadlineExceeded with the message of err, whatever a
// handler has made of its context: a driver may have said that it lost its
// connection.
//
// A refusal stays one. Who is turned away must not keep that out of the log by
// hanging up.
func Outcome(ctx context.Context, err error) error {
	code := from(ctx).ended()
	if err == nil || code == codes.OK {
		return err
	}
	switch status.Code(err) {
	case code, codes.Unauthenticated, codes.PermissionDenied, codes.ResourceExhausted:
		return err
	default:
		return status.Error(code, status.Convert(err).Message())
	}
}

// HTTPStatus is [Outcome] for an answer that is known by its status only. It
// returns the status for the log and whether the caller is the reason for it.
//
// Ask it when the answer is sent. A client may leave as soon as it has read it.
func HTTPStatus(ctx context.Context, sent int) (logged int, theirs bool) {
	switch sent {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return sent, false
	}
	if sent < http.StatusBadRequest {
		return sent, false
	}
	c := from(ctx)
	switch code := c.ended(); {
	case code == codes.Canceled:
		return StatusGone, true
	case code == codes.DeadlineExceeded && (sent == http.StatusGatewayTimeout || c.ctx.Err() != nil):
		return http.StatusGatewayTimeout, true
	default: // who is still there has received what was sent
		return sent, false
	}
}
