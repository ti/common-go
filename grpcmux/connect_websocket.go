package grpcmux

import (
	"context"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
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

// deferWebSocketAuth tells the HTTP middleware (mux.WithDeferredAuth) which
// requests it must leave to deferredAuthInterceptor: WebSocket handshakes
// that the HTTP mux routes to a procedure of the connect-go server. Every
// call on that server runs the interceptor, so no such request is served
// without authentication; every other request, including a WebSocket
// handshake for any other route, is authenticated by the middleware.
func (s *Server) deferWebSocketAuth(r *http.Request) bool {
	if !isWebSocketUpgrade(r) || s.httpServerMux == nil {
		return false
	}
	_, pattern := s.httpServerMux.Handler(r)
	return s.wsProcedures[pattern]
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
