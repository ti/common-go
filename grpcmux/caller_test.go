package grpcmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/grpcmux/mux"
)

const (
	thingActPath   = "/" + restTestService + "/Act"
	thingWatchPath = "/" + restTestService + "/Watch"
)

// outlasted is a service whose calls last until their context ends, or not at
// all when running is nil. What they return then is up to the test.
type outlasted struct {
	running chan struct{} // gets a value when a call has begun
	end     func(ctx context.Context) error
	begins  bool // a stream sends a message first
}

func (o *outlasted) wait(ctx context.Context) error {
	end := o.end // before the test goes on, and with it the next one
	if o.running == nil {
		return end(ctx)
	}
	o.running <- struct{}{}
	<-ctx.Done()
	return end(ctx)
}

func (o *outlasted) unary(ctx context.Context, _ *pbhealth.HealthCheckRequest) (*pbhealth.HealthCheckResponse, error) {
	if err := o.wait(ctx); err != nil {
		return nil, err
	}
	return serving, nil
}

func (o *outlasted) watch(_ *pbhealth.HealthCheckRequest, ss grpc.ServerStream) error {
	if o.begins {
		if err := ss.SendMsg(serving); err != nil {
			return err
		}
	}
	return o.wait(ss.Context())
}

func (o *outlasted) Check(ctx context.Context, _ *validatedRequest) (*pbhealth.HealthCheckResponse, error) {
	return o.unary(ctx, nil)
}

func (o *outlasted) Mutate(ctx context.Context, _ *validatedRequest) (*pbhealth.HealthCheckResponse, error) {
	return o.unary(ctx, nil)
}

// outlastedServer serves o in every way this library knows: a method over
// gRPC, Connect, REST, WithAutoHTTP and generated gateway code, a stream over
// gRPC, Connect (also WebSocket) and REST, a plain route, and a proxy.
func outlastedServer(t *testing.T, o *outlasted, opts ...Option) *Server {
	t.Helper()
	s := newTestServer(t, append([]Option{WithREST(), WithAutoHTTP()}, opts...)...)
	RegisterConnectService(s, &testServiceDesc, o)
	s.RegisterService(&thingServiceDesc, o)
	RegisterConnectStreams(s, &thingServiceDesc, o)
	RegisterConnectStreams(s, &grpc.ServiceDesc{ServiceName: streamServiceName, Streams: []grpc.StreamDesc{{
		StreamName: "Chat", ServerStreams: true, ClientStreams: true,
		Handler: func(_ any, ss grpc.ServerStream) error {
			if err := ss.RecvMsg(&validatedRequest{HealthCheckRequest: &pbhealth.HealthCheckRequest{}}); err != nil {
				return err
			}
			return o.wait(ss.Context())
		},
	}}}, o)
	s.HandleFunc(http.MethodPost, "/generated/act", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
		gw := s.ServeMux()
		inbound, outbound := runtime.MarshalerForRequest(gw, r)
		ctx, err := runtime.AnnotateIncomingContext(r.Context(), gw, r, thingActPath, runtime.WithHTTPPathPattern("/generated/act"))
		if read := inbound.NewDecoder(r.Body).Decode(&pbhealth.HealthCheckRequest{}); read != nil && !errors.Is(read, io.EOF) {
			err = status.Errorf(codes.InvalidArgument, "%v", read)
		}
		if err == nil {
			_, err = o.unary(ctx, nil)
		}
		runtime.HTTPError(ctx, gw, outbound, w, r, err)
	})
	s.Handle("/plain/route", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := o.wait(r.Context()); err != nil {
			http.Error(w, err.Error(), mux.CodeToHTTPStatus(status.Code(err)))
		}
	}))
	s.Handle("/plain/answered", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "broken", http.StatusInternalServerError)
		_ = http.NewResponseController(w).Flush()
		_ = o.wait(r.Context())
	}))
	behind := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _ = o.wait(r.Context()) }))
	t.Cleanup(behind.Close)
	target, _ := url.Parse(behind.URL)
	s.Handle("/plain/proxy", &httputil.ReverseProxy{
		Rewrite:  func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ErrorLog: stdlog.New(io.Discard, "", 0),
	})
	runTestServer(t, s)
	return s
}

// away is a call that its caller gives up. action is what the log calls it.
type away struct {
	name, action string
	call         func(t *testing.T, ctx context.Context, s *Server)
	// service and method are the labels of its metrics; none without.
	service, method string
}

func httpCall(method, path string) func(*testing.T, context.Context, *Server) {
	if method == http.MethodGet {
		return httpCallOf(method, path, "", "")
	}
	return httpCallOf(method, path, "application/json", "{}")
}

func httpCallOf(method, path, contentType, body string) func(*testing.T, context.Context, *Server) {
	return func(_ *testing.T, ctx context.Context, s *Server) {
		req, _ := http.NewRequestWithContext(ctx, method, "http://"+s.opts.httpAddr+path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
}

var (
	awayOnGRPC = []away{
		{"gRPC", thingActPath, func(t *testing.T, ctx context.Context, s *Server) {
			_ = dial(t, s.opts.grpcAddr).Invoke(ctx, thingActPath, &pbhealth.HealthCheckRequest{}, &pbhealth.HealthCheckResponse{})
		}, restTestService, "Act"},
		{"gRPC stream", thingWatchPath, func(t *testing.T, ctx context.Context, s *Server) {
			_, _ = streamProtocols[0].open(t, s, ctx, thingWatchPath, false, &pbhealth.HealthCheckRequest{}).Recv()
		}, restTestService, "Watch"},
	}
	awayOnRPC = []away{
		{"Connect", testCheckPath, httpCall(http.MethodPost, testCheckPath), testServiceName, "Check"},
		{"REST", thingActPath, httpCall(http.MethodPost, "/rt/v1/things/a:act"), restTestService, "Act"},
		{"REST stream", thingWatchPath, httpCall(http.MethodGet, "/rt/v1/things/a:watch"), restTestService, "Watch"},
		{"auto HTTP", thingActPath, httpCall(http.MethodPost, thingActPath), restTestService, "Act"},
		{"generated", "/generated/act", httpCall(http.MethodPost, "/generated/act"), "", ""},
	}
	awayOnRoutes = []away{
		{"a route", "/plain/route", httpCall(http.MethodGet, "/plain/route"), "", ""},
		{"a proxy", "/plain/proxy", httpCall(http.MethodGet, "/plain/proxy"), "", ""},
	}
	connectStream = away{"Connect stream", thingWatchPath,
		httpCallOf(http.MethodPost, thingWatchPath, "application/connect+json", "\x00\x00\x00\x00\x02{}"), restTestService, "Watch"}
	webSocketStream = away{"WebSocket", streamChatPath, webSocketCall, streamServiceName, "Chat"}
)

// giveUp makes the call, cancels it once it runs, and returns its log line.
func giveUp(t *testing.T, s *Server, o *outlasted, a away) map[string]any {
	t.Helper()
	lines := captureLogs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		a.call(t, ctx, s)
	}()
	isRunning(t, o)
	cancel()
	<-returned
	return findLog(t, lines, a.action)
}

func isRunning(t *testing.T, o *outlasted) {
	t.Helper()
	select {
	case <-o.running:
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not reach its handler")
	}
}

// inTime makes a call with a deadline that is soon over, until one gets to its
// handler in time, and returns the log of that one. When the machine stands
// still for a moment, the time of a call is over before its handler begins.
func inTime(t *testing.T, o *outlasted, call func()) (lines func() []map[string]any) {
	t.Helper()
	for range 10 {
		lines = captureLogs(t)
		call()
		select {
		case <-o.running:
			return lines
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Fatal("no call reached its handler in time")
	return nil
}

// logged says what a log line says of the end of a call; -1 is a field that is
// not there.
func logged(l map[string]any) string {
	field := func(name string) int {
		if v, ok := l[name].(float64); ok {
			return int(v)
		}
		return -1
	}
	return fmt.Sprintf("%v status=%d code=%d", l["level"], field("status"), field("code"))
}

// handled counts the calls of a method that have ended, by code.
func handled(t *testing.T, service, method string) map[string]float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "grpc_server_handled_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["grpc_service"] == service && labels["grpc_method"] == method {
				counts[labels["grpc_code"]] += m.GetCounter().GetValue()
			}
		}
	}
	return counts
}

func countedOnce(t *testing.T, as codes.Code, before, after map[string]float64) {
	t.Helper()
	for code := range before {
		after[code] -= before[code]
	}
	maps.DeleteFunc(after, func(_ string, n float64) bool { return n == 0 })
	if want := map[string]float64{as.String(): 1}; !maps.Equal(after, want) {
		t.Errorf("counted as %v, want %v", after, want)
	}
}

// failures are what a handler makes of a context that has ended under it.
var failures = map[string]func(context.Context) error{
	"bare":         func(ctx context.Context) error { return ctx.Err() },
	"wrapped":      func(ctx context.Context) error { return fmt.Errorf("find a thing: %w", ctx.Err()) },
	"as text":      func(ctx context.Context) error { return errors.New("find a thing: " + ctx.Err().Error()) },
	"internal":     func(context.Context) error { return status.Error(codes.Internal, "the store does not answer") },
	"unavailable":  func(context.Context) error { return status.Error(codes.Unavailable, "the store does not answer") },
	"not found":    func(context.Context) error { return status.Error(codes.NotFound, "no such thing") },
	"own deadline": func(context.Context) error { return fmt.Errorf("find a thing: %w", context.DeadlineExceeded) },
}

// A call whose caller has gone is canceled, whatever its handler makes of that:
// no line of the log above INFO, no failure in the metrics, and the status 499
// on the HTTP port.
func TestCallerHasGone(t *testing.T) {
	o := &outlasted{running: make(chan struct{})}
	s := outlastedServer(t, o, WithMetricsAddr(freeAddr(t)), WithConnectWebSocket(WebSocketConfig{}))
	for _, group := range []struct {
		calls []away
		want  string
	}{
		{awayOnGRPC, "INFO status=-1 code=1"},
		{awayOnRPC, "INFO status=499 code=1"},
		{awayOnRoutes, "INFO status=499 code=-1"},
	} {
		for _, a := range group.calls {
			for name, end := range failures {
				t.Run(a.name+", "+name, func(t *testing.T) {
					o.end = end
					before := handled(t, a.service, a.method)
					if got := logged(giveUp(t, s, o, a)); got != group.want {
						t.Errorf("logged as %s, want %s", got, group.want)
					}
					if a.service != "" {
						countedOnce(t, codes.Canceled, before, handled(t, a.service, a.method))
					}
				})
			}
		}
	}

	// The status of a stream over Connect is in its last message. The one in the
	// log is that which the answer began with.
	for a, want := range map[*away]string{
		&connectStream:   "INFO status=200 code=1",
		&webSocketStream: "INFO status=101 code=1",
	} {
		for name, end := range failures {
			t.Run(a.name+", "+name, func(t *testing.T) {
				o.end = end
				before := handled(t, a.service, a.method)
				if got := logged(giveUp(t, s, o, *a)); got != want {
					t.Errorf("logged as %s, want %s", got, want)
				}
				countedOnce(t, codes.Canceled, before, handled(t, a.service, a.method))
			})
		}
	}
}

// Who sends a message that cannot be read has not gone. connect-go ends the
// context of a call over WebSocket for it, and says so with the cause.
func TestCallerSendsWhatCannotBeRead(t *testing.T) {
	o := &outlasted{end: func(context.Context) error { return nil }}
	s := outlastedServer(t, o, WithMetricsAddr(freeAddr(t)), WithConnectWebSocket(WebSocketConfig{}))
	for _, tt := range []struct {
		away
		bidi bool
		opts []connecthttp.Option
		want string
	}{
		{connectStream, false, nil, "INFO status=200 code=3"},
		{webSocketStream, true, []connecthttp.Option{connecthttp.WithWebSocket()}, "INFO status=101 code=3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			protocol := connectProtocolOver(tt.name, http.DefaultClient, append(tt.opts, connecthttp.WithCodecs(writes("{")))...)
			lines, before := captureLogs(t), handled(t, tt.service, tt.method)
			_, err := protocol.open(t, s, t.Context(), tt.action, tt.bidi, &pbhealth.HealthCheckRequest{}).Recv()
			if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
				t.Errorf("answered with %v, want %v", got, connect.CodeInvalidArgument)
			}
			if got := logged(findLog(t, lines, tt.action)); got != tt.want {
				t.Errorf("logged as %s, want %s", got, tt.want)
			}
			countedOnce(t, codes.InvalidArgument, before, handled(t, tt.service, tt.method))
		})
	}
}

// webSocketCall is a stream over WebSocket. Its connection is no longer the
// server's, so only its handler sees that the client goes.
func webSocketCall(_ *testing.T, ctx context.Context, s *Server) {
	cli := connect.NewClient(connecthttp.NewTransport(http.DefaultClient, "http://"+s.opts.httpAddr, connecthttp.WithWebSocket()))
	st, err := cli.CallClientStream(ctx, connect.Spec{Procedure: streamChatPath, StreamType: connect.StreamTypeBidi})
	if err != nil {
		return
	}
	_ = st.Send(&pbhealth.HealthCheckRequest{})
	_ = st.Receive(&pbhealth.HealthCheckResponse{})
	_ = st.Close()
}

// Without the interceptors of the gRPC port a call on the HTTP port ends in the
// same way.
func TestCallerHasGoneWithoutInterceptors(t *testing.T) {
	o := &outlasted{running: make(chan struct{})}
	s := outlastedServer(t, o, WithoutHTTPInterceptors(), WithConnectWebSocket(WebSocketConfig{}))
	for _, a := range append(slices.Clone(awayOnRPC), connectStream, webSocketStream) {
		want := "INFO status=499 code=1"
		switch a.name {
		case connectStream.name:
			want = "INFO status=200 code=1"
		case webSocketStream.name:
			want = "INFO status=101 code=1"
		}
		for name, end := range failures {
			t.Run(a.name+", "+name, func(t *testing.T) {
				o.end = end
				if got := logged(giveUp(t, s, o, a)); got != want {
					t.Errorf("logged as %s, want %s", got, want)
				}
			})
		}
	}
}

// The middleware asks somebody else who the caller is. When the caller leaves
// meanwhile, that is no failure either.
func TestCallerHasGoneBeforeAuthentication(t *testing.T) {
	o := &outlasted{running: make(chan struct{})}
	s := outlastedServer(t, o, WithAuthFunc(func(ctx context.Context) (context.Context, error) { return ctx, o.wait(ctx) }))
	for name, end := range failures {
		t.Run(name, func(t *testing.T) {
			o.end = end
			if got, want := logged(giveUp(t, s, o, awayOnRoutes[0])), "INFO status=499 code=1"; got != want {
				t.Errorf("logged as %s, want %s", got, want)
			}
		})
	}
}

// A deadline that the caller has set is its own: DeadlineExceeded, whatever the
// handler makes of it, and a warning.
func TestCallersDeadline(t *testing.T) {
	o := &outlasted{running: make(chan struct{}, 1)}
	s := outlastedServer(t, o)
	const connectTimeout, grpcTimeout = "Connect-Timeout-Ms", "Grpc-Timeout"
	for _, tt := range []struct {
		name, method, path, action string
		header                     map[string]string
		want                       string
	}{
		{"Connect", http.MethodPost, testCheckPath, testCheckPath,
			map[string]string{connectTimeout: "20"}, "WARN status=504 code=4"},
		{"REST", http.MethodPost, "/rt/v1/things/a:act", thingActPath,
			map[string]string{grpcTimeout: "20m"}, "WARN status=504 code=4"},
		{"REST stream", http.MethodGet, "/rt/v1/things/a:watch", thingWatchPath,
			map[string]string{grpcTimeout: "20m"}, "WARN status=504 code=4"},
		{"generated", http.MethodPost, "/generated/act", "/generated/act",
			map[string]string{grpcTimeout: "20m"}, "WARN status=504 code=4"},
	} {
		for name, end := range failures {
			t.Run(tt.name+", "+name, func(t *testing.T) {
				o.end = end
				body := "{}"
				if tt.method == http.MethodGet {
					body = ""
				}
				var answer httpResult
				lines := inTime(t, o, func() {
					// The client has no deadline of its own: it reads the answer.
					answer, _ = do(t, tt.method, "http://"+s.opts.httpAddr+tt.path, tt.header, body)
				})
				if got := logged(findLog(t, lines, tt.action)); got != tt.want || answer.StatusCode != http.StatusGatewayTimeout {
					t.Errorf("logged as %s and answered with %d, want %s", got, answer.StatusCode, tt.want)
				}
			})
		}
	}

	// On the gRPC port the transport resets a call at its deadline, so there is
	// no answer to read.
	for _, path := range []string{thingActPath, thingWatchPath} {
		for name, end := range failures {
			t.Run("gRPC "+path+", "+name, func(t *testing.T) {
				o.end = end
				lines := inTime(t, o, func() {
					emptyMessage := make([]byte, 5)
					req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+s.opts.grpcAddr+path, bytes.NewReader(emptyMessage))
					req.Header.Set("Content-Type", "application/grpc")
					req.Header.Set("Te", "trailers")
					req.Header.Set(grpcTimeout, "20m")
					if resp, err := h2cClient.Do(req); err == nil {
						_ = resp.Body.Close()
					}
				})
				if got, want := logged(findLog(t, lines, path)), "WARN status=-1 code=4"; got != want {
					t.Errorf("logged as %s, want %s", got, want)
				}
			})
		}
	}
}

// What a caller must not hide by hanging up keeps its code, its status and its
// level: that it was refused, and that a handler panicked. Nor is a call that
// succeeded canceled.
func TestCallerHasGoneAfterTheFact(t *testing.T) {
	refused := func(code codes.Code) func(context.Context) error {
		return func(context.Context) error { return status.Error(code, "no") }
	}
	panics := func(context.Context) error { panic("boom") }
	o := &outlasted{running: make(chan struct{})}
	s, bare := outlastedServer(t, o), outlastedServer(t, o, WithoutHTTPInterceptors())
	onRPC := awayOnRPC[:4] // the generated route ends in runtime.HTTPError in any case
	for _, tt := range []struct {
		name        string
		end         func(context.Context) error
		grpc, onRPC string // the lines on the gRPC port and of a call on the HTTP port
		route       string // and of a plain route
	}{
		{"unauthenticated", refused(codes.Unauthenticated), "INFO status=-1 code=16", "WARN status=401 code=16", "WARN status=401 code=-1"},
		{"forbidden", refused(codes.PermissionDenied), "INFO status=-1 code=7", "WARN status=403 code=7", "WARN status=403 code=-1"},
		{"over its limit", refused(codes.ResourceExhausted), "INFO status=-1 code=8", "WARN status=429 code=8", "WARN status=429 code=-1"},
		{"panic", panics, "ERROR status=-1 code=13", "ERROR status=500 code=13", "ERROR status=500 code=13"},
		{"success", func(context.Context) error { return nil }, "INFO status=-1 code=-1", "INFO status=200 code=-1", "INFO status=200 code=-1"},
	} {
		check := func(s *Server, a away, want string) {
			t.Run(tt.name+", "+a.name, func(t *testing.T) {
				o.end = tt.end
				if got := logged(giveUp(t, s, o, a)); got != want {
					t.Errorf("logged as %s, want %s", got, want)
				}
			})
		}
		for _, a := range awayOnGRPC {
			check(s, a, tt.grpc)
		}
		for _, a := range onRPC {
			check(s, a, tt.onRPC)
		}
		check(s, awayOnRoutes[0], tt.route)
		if tt.name != "panic" {
			continue
		}
		// Without the interceptors these two catch a panic themselves.
		for _, a := range onRPC {
			if a.name == "Connect" || a.name == "REST stream" {
				a.name += " without interceptors"
				check(bare, a, tt.onRPC)
			}
		}
	}
}

// An answer that the client has read is what it was, however soon the client
// closes the connection after it.
func TestCallerLeavesWithItsAnswer(t *testing.T) {
	o := &outlasted{running: make(chan struct{}), end: failures["bare"]}
	s := outlastedServer(t, o)
	lines := captureLogs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.opts.httpAddr+"/plain/answered", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	isRunning(t, o)
	cancel()
	if got, want := logged(findLog(t, lines, "/plain/answered")), "ERROR status=500 code=-1"; got != want {
		t.Errorf("logged as %s, want %s", got, want)
	}
}

// The log of the HTTP port says how a call ended. That is not in the status of a
// stream, which its answer began with, so its line has the level of the code.
func TestLogSaysHowACallEnds(t *testing.T) {
	o := &outlasted{}
	s := outlastedServer(t, o, WithConnectWebSocket(WebSocketConfig{}))
	generated := newTestServer(t) // with a handler of connect-go
	generated.ConnectServer().Register(connect.Method{
		Spec: connect.Spec{Procedure: testCheckPath, StreamType: connect.StreamTypeUnary, Schema: methodDescriptor(testServiceName, "Check")},
		Handler: func(ctx context.Context, _ connect.Spec, stream connect.ServerStream) error {
			if err := o.wait(ctx); err != nil {
				return err
			}
			return stream.Send(serving)
		},
	})
	runTestServer(t, generated)

	for _, tt := range []struct {
		code          codes.Code
		unary, stream string
	}{
		{codes.OK, "INFO status=200 code=-1", "INFO status=200 code=-1"},
		{codes.NotFound, "WARN status=404 code=5", "INFO status=200 code=5"},
		{codes.Aborted, "WARN status=409 code=10", "INFO status=200 code=10"},
		{codes.Unavailable, "ERROR status=503 code=14", "WARN status=200 code=14"},
		{codes.Internal, "ERROR status=500 code=13", "ERROR status=200 code=13"},
	} {
		check := func(s *Server, name string, a away, want string) {
			t.Run(name+", "+tt.code.String(), func(t *testing.T) {
				o.end = func(context.Context) error { return status.Error(tt.code, "the reason") }
				lines := captureLogs(t)
				a.call(t, t.Context(), s)
				l := findLog(t, lines, a.action)
				if got := logged(l); got != want {
					t.Errorf("logged as %s, want %s", got, want)
				}
				if text, _ := l["error"].(string); (text == "the reason") != (tt.code != codes.OK) {
					t.Errorf("logged with the error %q", text)
				}
			})
		}
		for _, a := range awayOnRPC[:4] { // see TestCallerHasGoneAfterTheFact
			check(s, a.name, a, tt.unary)
		}
		check(generated, "connect-go", awayOnRPC[0], tt.unary)
		for _, p := range streamProtocols[1:] { // all that the HTTP port has
			check(s, "stream over "+p.name, away{action: thingWatchPath, call: func(t *testing.T, ctx context.Context, s *Server) {
				_, _ = p.open(t, s, ctx, thingWatchPath, false, &pbhealth.HealthCheckRequest{}).Recv()
			}}, tt.stream)
		}
		check(s, "WebSocket", webSocketStream, strings.Replace(tt.stream, "200", "101", 1))
		o.begins = true
		check(s, "REST stream that has begun", awayOnRPC[2], tt.stream)
		o.begins = false
	}

	// Also of a call that does not come to its handler.
	line := func(s *Server, path string, header map[string]string, body string) string {
		lines := captureLogs(t)
		_, _ = post(t, "http://"+s.opts.httpAddr+path, header, body)
		return logged(findLog(t, lines, path))
	}
	if got, want := line(s, testCheckPath, nil, "{"), "WARN status=400 code=3"; got != want {
		t.Errorf("a request that is no JSON is logged as %s, want %s", got, want)
	}
	unavailable := func(ctx context.Context) (context.Context, error) {
		return ctx, status.Error(codes.Unavailable, "the issuer does not answer")
	}
	for _, tt := range []struct {
		opts []Option
		want string
	}{
		{nil, "ERROR status=503 code=14"},
		{[]Option{WithProtocolErrors()}, "WARN status=200 code=14"},
	} {
		s, _ := streamServer(t, append(tt.opts, WithAuthFunc(unavailable))...)
		if got := line(s, streamWatchPath, map[string]string{"Content-Type": "application/connect+json"}, ""); got != tt.want {
			t.Errorf("a stream that cannot be authenticated is logged as %s, want %s", got, tt.want)
		}
	}
	refused, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{}), WithAuthFunc(denyAll))
	lines := captureLogs(t)
	webSocketCall(t, t.Context(), refused)
	if got, want := logged(findLog(t, lines, streamChatPath)), "INFO status=101 code=16"; got != want {
		t.Errorf("a WebSocket without credentials is logged as %s, want %s", got, want)
	}
}

// answering is a service that answers every call at once, with its error.
type answering struct{ err error }

func (a answering) unary(context.Context, *pbhealth.HealthCheckRequest) (*pbhealth.HealthCheckResponse, error) {
	return nil, a.err
}

func (a answering) watch(*pbhealth.HealthCheckRequest, grpc.ServerStream) error { return a.err }

// While the caller is there nothing is taken for its doing: not a handler that
// gives a call up for a reason of its own, not the deadline of the server, and
// not the end that a server which shuts down makes of a stream.
func TestCallerIsStillThere(t *testing.T) {
	line := func(t *testing.T, s *Server, a away) string {
		lines := captureLogs(t)
		a.call(t, t.Context(), s)
		return logged(findLog(t, lines, a.action))
	}
	unary, stream := awayOnRPC[1], awayOnRPC[2]
	check := func(name string, s *Server, a away, want string) {
		t.Run(name+", "+a.name, func(t *testing.T) {
			if got := line(t, s, a); got != want {
				t.Errorf("logged as %s, want %s", got, want)
			}
		})
	}

	s := newTestServer(t, WithREST())
	s.RegisterService(&thingServiceDesc, answering{status.Error(codes.Canceled, "another call took over")})
	s.HandleFunc(http.MethodGet, "/own/context", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		_, outbound := runtime.MarshalerForRequest(s.ServeMux(), r)
		runtime.HTTPError(ctx, s.ServeMux(), outbound, w, r, status.Error(codes.Internal, "broken"))
	})
	runTestServer(t, s)
	check("a context that the handler has canceled", s,
		away{name: "a route", action: "/own/context", call: httpCall(http.MethodGet, "/own/context")}, "ERROR status=500 code=13")
	check("canceled by the handler", s, awayOnGRPC[0], "INFO status=-1 code=1")
	check("canceled by the handler", s, unary, "WARN status=499 code=1")
	check("canceled by the handler", s, stream, "WARN status=499 code=1")

	o := &outlasted{running: make(chan struct{}, 1)}
	s = outlastedServer(t, o, WithTimeouts(TimeoutConfig{Default: "20ms"}))
	for name, want := range map[string][2]string{
		"bare":     {"WARN status=-1 code=4", "ERROR status=504 code=4"},
		"internal": {"ERROR status=-1 code=13", "ERROR status=500 code=13"},
	} {
		o.end = failures[name]
		for i, a := range []away{awayOnGRPC[0], unary} {
			check("deadline of the server, "+name, s, a, want[i])
			isRunning(t, o)
		}
	}

	for name, want := range map[string]string{
		"bare": "ERROR status=503 code=14", "internal": "ERROR status=500 code=13",
	} {
		t.Run("drained, "+name, func(t *testing.T) {
			o.end = failures[name]
			s := outlastedServer(t, o, WithDrainStreams(0))
			lines := captureLogs(t)
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				stream.call(t, t.Context(), s)
			}()
			isRunning(t, o)
			s.drain.cancelStreams(drainAll)
			<-answered
			if got := logged(findLog(t, lines, stream.action)); got != want {
				t.Errorf("logged as %s, want %s", got, want)
			}
		})
	}
}
