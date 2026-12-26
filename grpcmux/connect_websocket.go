package grpcmux

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/grpc/metadata"

	"github.com/ti/common-go/grpcmux/mux"
)

// isWebSocketUpgrade reports whether r is a WebSocket handshake, by the test
// connect-go applies before it serves a procedure over WebSocket.
func isWebSocketUpgrade(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		headerHasToken(r.Header, "Connection", "upgrade") &&
		headerHasToken(r.Header, "Upgrade", "websocket")
}

func headerHasToken(h http.Header, key, token string) bool {
	for _, value := range h.Values(key) {
		for field := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(field), token) {
				return true
			}
		}
	}
	return false
}

// opensWebSocketCall reports whether r is a WebSocket handshake that the HTTP
// mux routes to a procedure of the connect-go server.
//
// It tells the HTTP middleware (mux.WithDeferredAuth) which requests it must
// leave to deferredAuthInterceptor. Every call on that server runs the
// interceptor, so no such request is served without authentication; every
// other request, including a WebSocket handshake for any other route, is
// authenticated by the middleware.
func (s *Server) opensWebSocketCall(r *http.Request) bool {
	if !isWebSocketUpgrade(r) || s.httpServerMux == nil {
		return false
	}
	_, pattern := s.httpServerMux.Handler(r)
	return s.wsProcedures[pattern]
}

// overWebSocket reports whether the streaming call in ctx came in over
// WebSocket: no other stream begins with a GET.
func overWebSocket(ctx context.Context) bool {
	info, ok := connecthttp.ServerInfoForContext(ctx)
	return ok && info.HTTPMethod() == http.MethodGet
}

// webSocketCalls are the calls that are open over WebSocket. A handshake takes
// the connection away from net/http, whose Shutdown does not wait for it and
// whose Close does not cut it, so the server does both.
type webSocketCalls struct {
	mu   sync.Mutex
	open map[*http.ResponseController]struct{}
	none chan struct{} // set by wait, closed when the last call has ended
}

// begin adds a call; the function it returns ends it.
func (c *webSocketCalls) begin(conn *http.ResponseController) (end func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open == nil {
		c.open = map[*http.ResponseController]struct{}{}
	}
	c.open[conn] = struct{}{}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.open, conn)
		if len(c.open) == 0 && c.none != nil {
			close(c.none)
			c.none = nil
		}
	}
}

// wait returns when no call is open. If ctx ends first, it cuts the
// connections that are left and returns the error of ctx.
func (c *webSocketCalls) wait(ctx context.Context) error {
	c.mu.Lock()
	if len(c.open) == 0 {
		c.mu.Unlock()
		return nil
	}
	if c.none == nil {
		c.none = make(chan struct{})
	}
	none := c.none
	c.mu.Unlock()
	select {
	case <-none:
		return nil
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for conn := range c.open {
		_ = conn.SetReadDeadline(time.Now())
		_ = conn.SetWriteDeadline(time.Now())
	}
	return ctx.Err()
}

// deferredAuthInterceptor authenticates the calls whose authentication the
// HTTP middleware deferred. The request headers of a WebSocket call are the
// handshake's, overridden by the ones the client sent in the first message;
// the AuthFunc reads them as incoming metadata, as it does for every call.
func (s *Server) deferredAuthInterceptor() connect.ServerInterceptor {
	authFunc := s.opts.authFunction
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if !mux.AuthDeferred(ctx) {
				return next(ctx, spec, stream)
			}
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeUnauthenticated, "no call information to authenticate")
			}
			header := http.Header{}
			for key, values := range info.RequestHeader().All() {
				header[http.CanonicalHeaderKey(key)] = values
			}
			var host string
			if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get("host")) > 0 {
				host = md.Get("host")[0] // the handshake's, set by the middleware
			}
			authCtx, err := authFunc(mux.IncomingMetadataContext(ctx, header, host))
			if err != nil {
				return err
			}
			return next(authCtx, spec, stream)
		}
	}
}
