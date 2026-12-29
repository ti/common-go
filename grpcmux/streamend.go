package grpcmux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/tools/stacktrace"
)

// A serverEnd is why the server itself ends a stream: it drains (drain.go), or
// the stream has come to a limit (streamlimit.go). It is the cause with which
// the context of the stream is canceled, and has the status the stream gets.
type serverEnd struct{ status *status.Status }

func (e *serverEnd) Error() string { return "grpcmux: " + e.status.Message() }

// endOf returns the status with which the server ends the stream of ctx, and
// nil while it does not.
func endOf(ctx context.Context) error {
	if end, ok := errors.AsType[*serverEnd](context.Cause(ctx)); ok {
		return end.status.Err()
	}
	return nil
}

// untilEnd runs a call of the transport that nothing can interrupt in a
// goroutine of its own, and returns as soon as the server ends the stream of
// ctx: the call then ends with the stream. A panic in the call (the Validate
// method of a message) goes on where the handler waits, and is recovered there.
func untilEnd(ctx context.Context, call func() error) error {
	if end := endOf(ctx); end != nil {
		return end
	}
	var (
		err      error
		panicked string
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if p := recover(); p != nil {
				panicked = fmt.Sprintf("%v (at %s)", p, stacktrace.PanicSite())
			}
		}()
		err = call()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if end := endOf(ctx); end != nil {
			return end
		}
		// The call itself ended (client gone, deadline): the transport
		// returns its own error.
		<-done
	}
	if panicked != "" {
		panic(panicked)
	}
	return err
}

// responseControllerKey carries the http.ResponseController of an HTTP
// request to what ends its stream ([WithDrainStreams], [WithStreamLimits]) and
// to the readers of counted bodies (InFlightBodies). It is set when one of them
// is on.
type responseControllerKey struct{}

// connection is the connection of a stream on the HTTP port, for what ends the
// stream while its handler reads or writes. On the gRPC port there is none, and
// its methods do nothing.
type connection struct {
	mu sync.Mutex
	rc *http.ResponseController
}

func connectionOf(ctx context.Context) *connection {
	rc, _ := ctx.Value(responseControllerKey{}).(*http.ResponseController)
	return &connection{rc: rc}
}

func (c *connection) readUntil(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rc != nil {
		_ = c.rc.SetReadDeadline(t)
	}
}

func (c *connection) writeUntil(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rc != nil {
		_ = c.rc.SetWriteDeadline(t)
	}
}

// release lets go of the connection. The handler has returned, and the next
// request may have it.
func (c *connection) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rc = nil
}

// endableStream is a connect stream whose Receive returns when the server ends
// the stream.
type endableStream struct {
	connect.ServerStream
	ctx  context.Context
	conn *connection
	// webSocket: connect-go reads the connection on its own there, and takes
	// a read that fails for a client that has gone, to which it sends no
	// status. So the read deadline is left alone, and Receive waits for the
	// end itself.
	webSocket bool
	receiving atomic.Bool
}

func newEndableStream(ctx context.Context, stream connect.ServerStream, conn *connection) *endableStream {
	return &endableStream{ServerStream: stream, ctx: ctx, conn: conn, webSocket: overWebSocket(ctx)}
}

// wake is called when ctx has been canceled. A handler blocked reading the
// request body does not see that; expiring the read deadline wakes it.
func (s *endableStream) wake() {
	if !s.webSocket && s.receiving.Load() {
		s.conn.readUntil(time.Now())
	}
}

func (s *endableStream) Receive(msg any) error {
	// Order matters: the flag is set before the context is checked, and the
	// server cancels before it reads the flag, so one of the two always sees
	// the other.
	s.receiving.Store(true)
	defer s.receiving.Store(false)
	if end := endOf(s.ctx); end != nil {
		return statusToConnect(end)
	}
	receive := func() error { return s.ServerStream.Receive(msg) }
	var err error
	if s.webSocket {
		err = untilEnd(s.ctx, receive)
	} else {
		err = receive()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if end := endOf(s.ctx); end != nil {
			return statusToConnect(end)
		}
	}
	return err
}
