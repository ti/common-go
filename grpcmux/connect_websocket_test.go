package grpcmux

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/grpc/codes"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// headerClient adds headers to every request, as a browser adds Origin to a
// WebSocket handshake.
type headerClient map[string]string

func (h headerClient) Do(r *http.Request) (*http.Response, error) {
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return http.DefaultClient.Do(r)
}

// wsChat opens the Chat stream over WebSocket, sends one message and returns
// the error of the exchange. header is sent the way a browser sends request
// headers: in the first WebSocket message.
func wsChat(t *testing.T, s *Server, client connecthttp.HTTPClient, header map[string]string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx, info := connect.NewClientContext(ctx)
	for k, v := range header {
		info.RequestHeader().Set(k, v)
	}
	cli := connect.NewClient(connecthttp.NewTransport(client, "http://"+s.opts.httpAddr, connecthttp.WithWebSocket()))
	st, err := cli.CallClientStream(ctx, connect.Spec{Procedure: streamChatPath, StreamType: connect.StreamTypeBidi})
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	// A Send on a call the server already refused reports io.EOF; the
	// status comes from Receive.
	_ = st.Send(&pbhealth.HealthCheckRequest{})
	out := &pbhealth.HealthCheckResponse{}
	if err := st.Receive(out); err != nil {
		return err
	}
	if out.GetStatus() != pbhealth.HealthCheckResponse_SERVING {
		t.Errorf("echo = %v", out)
	}
	return nil
}

// tokenAuth admits "Bearer good" and counts the calls it authenticated.
type tokenAuth struct{ admitted atomic.Int32 }

func (a *tokenAuth) authFunc(ctx context.Context) (context.Context, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer good" {
		return nil, status.Error(codes.Unauthenticated, "bad token")
	}
	a.admitted.Add(1)
	return ctx, nil
}

// A bidirectional stream works over WebSocket when the option is on, also
// behind the tracing handler and next to a HandleWebSocket route, and is
// refused when it is off.
func TestConnectWebSocket(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		s, _ := streamServer(t)
		if err := wsChat(t, s, http.DefaultClient, nil); err == nil {
			t.Fatal("WebSocket call succeeded without WithConnectWebSocket")
		}
	})
	t.Run("on", func(t *testing.T) {
		s, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{}), WithTracing())
		if err := wsChat(t, s, http.DefaultClient, nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("next to HandleWebSocket", func(t *testing.T) {
		s := newTestServer(t, WithConnectWebSocket(WebSocketConfig{}))
		svc := &streamService{}
		s.RegisterService(&streamServiceDesc, svc)
		RegisterConnectStreams(s, &streamServiceDesc, svc)
		var custom atomic.Bool
		s.HandleWebSocket("/ws/custom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { custom.Store(true) }))
		runTestServer(t, s)
		if err := wsChat(t, s, http.DefaultClient, nil); err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+s.opts.httpAddr+"/ws/custom", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if !custom.Load() {
			t.Error("the HandleWebSocket route was not served")
		}
	})
}

// Pages on other origins are refused unless their origin is listed.
func TestConnectWebSocketOrigins(t *testing.T) {
	s, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{AllowedOrigins: []string{"https://app.example.com"}}))
	if err := wsChat(t, s, headerClient{"Origin": "https://app.example.com"}, nil); err != nil {
		t.Errorf("listed origin: %v", err)
	}
	if err := wsChat(t, s, headerClient{"Origin": "https://evil.example.com"}, nil); err == nil {
		t.Error("an origin that is not listed opened a WebSocket")
	}
}

// With an AuthFunc, a WebSocket call is authenticated with the request
// headers of its first message, and nothing runs without valid credentials.
func TestConnectWebSocketAuth(t *testing.T) {
	auth := &tokenAuth{}
	s, svc := streamServer(t, WithConnectWebSocket(WebSocketConfig{}), WithAuthFunc(auth.authFunc))
	_ = svc

	if err := wsChat(t, s, http.DefaultClient, map[string]string{"Authorization": "Bearer good"}); err != nil {
		t.Fatalf("valid token in the first message: %v", err)
	}
	if got := auth.admitted.Load(); got != 1 {
		t.Errorf("AuthFunc admitted %d calls, want 1", got)
	}
	// The handshake may carry the credentials too (non-browser clients).
	if err := wsChat(t, s, headerClient{"Authorization": "Bearer good"}, nil); err != nil {
		t.Errorf("valid token on the handshake: %v", err)
	}
	for name, header := range map[string]map[string]string{
		"no token":  nil,
		"bad token": {"Authorization": "Bearer bad"},
	} {
		err := wsChat(t, s, http.DefaultClient, header)
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Errorf("%s: %v, want unauthenticated", name, err)
		}
	}
	// A valid handshake token does not cover a different one in the message.
	err := wsChat(t, s, headerClient{"Authorization": "Bearer good"}, map[string]string{"Authorization": "Bearer bad"})
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("handshake good, message bad: %v, want unauthenticated", err)
	}

	// Only handshakes for Connect procedures are deferred: every other
	// request with WebSocket upgrade headers is authenticated by the
	// middleware, whatever its method or path.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, testCheckPath},             // a bridged unary method
		{http.MethodGet, "/v1/anything"},            // no Connect procedure
		{http.MethodPost, streamChatPath},           // not a handshake
		{http.MethodGet, streamChatPath + "/extra"}, // not the procedure
	} {
		req, _ := http.NewRequestWithContext(t.Context(), tc.method, "http://"+s.opts.httpAddr+tc.path, strings.NewReader("{}"))
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s with upgrade headers and no token: status %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}
}

// Exempt methods stay exempt over WebSocket.
func TestConnectWebSocketNoAuthMethod(t *testing.T) {
	auth := &tokenAuth{}
	s, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{}), WithAuthFunc(auth.authFunc), WithNoAuthMethods(streamChatPath))
	if err := wsChat(t, s, http.DefaultClient, nil); err != nil {
		t.Fatal(err)
	}
}

// With WithDrainStreams a WebSocket stream whose handler is blocked waiting
// for the next message ends when the server drains, and does not hold Close.
func TestConnectWebSocketDrain(t *testing.T) {
	t.Setenv("PRE_STOP", "100ms")
	s, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{}), WithDrainStreams(0))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cli := connect.NewClient(connecthttp.NewTransport(http.DefaultClient, "http://"+s.opts.httpAddr, connecthttp.WithWebSocket()))
	st, err := cli.CallClientStream(ctx, connect.Spec{Procedure: streamChatPath, StreamType: connect.StreamTypeBidi})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Send(&pbhealth.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Receive(&pbhealth.HealthCheckResponse{}); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- st.Receive(&pbhealth.HealthCheckResponse{}) }()

	start := time.Now()
	closeCtx, closeCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer closeCancel()
	if err := s.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Close took %s; the WebSocket stream held the shutdown", took)
	}
	select {
	case err := <-ended:
		if connect.CodeOf(err) != connect.CodeUnavailable {
			t.Errorf("stream ended with %v, want unavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the WebSocket stream did not end when the server drained")
	}
}
