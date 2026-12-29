package grpcmux

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ti/common-go/grpcmux/logging"
	"github.com/ti/common-go/tools/ratelimit"
)

// panickingThings is a thingService that panics in every method.
type panickingThings struct{}

func (panickingThings) unary(context.Context, *pbhealth.HealthCheckRequest) (*pbhealth.HealthCheckResponse, error) {
	panic("boom")
}

func (panickingThings) watch(*pbhealth.HealthCheckRequest, grpc.ServerStream) error { panic("boom") }

// A caller learns that the call failed, on every protocol, and what the
// handler panicked with only where the server says so. The log has it always.
func TestPanicValueStaysInTheLog(t *testing.T) {
	for _, tt := range []struct {
		name    string
		opts    []Option
		details bool
	}{
		{"default", nil, false},
		{"without interceptors", []Option{WithoutHTTPInterceptors()}, false},
		{"details", []Option{WithPanicDetails()}, true},
		{"details, without interceptors", []Option{WithConfig(&Config{PanicDetails: true, DisableHTTPInterceptors: true})}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := captureLogs(t)
			s := newTestServer(t, append([]Option{WithREST()}, tt.opts...)...)
			RegisterConnectService(s, &testServiceDesc, &testService{})
			s.RegisterService(&thingServiceDesc, panickingThings{})
			s.Handle("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
			runTestServer(t, s)

			said := map[string]string{}
			for name, in := range map[string][2]string{
				"connect": {testCheckPath, `{"service": "panic"}`}, "rest": {"/rt/v1/things/a:act", "{}"}, "a route": {"/boom", ""},
			} {
				resp, text := restDo(t, s, http.MethodPost, in[0], in[1])
				if said[name] = text; resp.StatusCode != http.StatusInternalServerError {
					t.Errorf("%s: HTTP %d", name, resp.StatusCode)
				}
			}
			_, said["rest stream"] = restDo(t, s, http.MethodGet, "/rt/v1/things/a:watch", "")

			cc, err := grpc.NewClient(s.opts.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cc.Close() }()
			err = cc.Invoke(t.Context(), "/"+restTestService+"/Act", &pbhealth.HealthCheckRequest{}, &pbhealth.HealthCheckResponse{})
			if said["gRPC"] = err.Error(); status.Code(err) != codes.Internal {
				t.Errorf("gRPC: %v", err)
			}

			for name, text := range said {
				if strings.Contains(text, "boom") != tt.details || strings.Contains(text, "internal error") == tt.details {
					t.Errorf("%s: %s", name, text)
				}
			}
			logged := func() (n int) {
				for _, line := range lines() {
					if strings.Contains(fmt.Sprint(line), "boom") {
						n++
					}
				}
				return n
			}
			if !eventually(func() bool { return logged() >= len(said) }) {
				t.Errorf("%d lines of the log have the value, want one for each of the %d calls: %v", logged(), len(said), lines())
			}
			for _, line := range lines() {
				if strings.Contains(fmt.Sprint(line), "boom") && !testFile.MatchString(fmt.Sprint(line["stack"])) {
					t.Errorf("not the place of the panic: %v", line)
				}
			}
		})
	}
}

// A fault is a panic that is due at one place of a call.
type fault struct {
	due atomic.Value
	saw atomic.Value // the code that the custom interceptor got from the handler
}

func (f *fault) at(place string) {
	if f.due.Load() == place {
		panic("boom " + place)
	}
}

// Take makes it a ratelimit.Store.
func (f *fault) Take(context.Context, string, ratelimit.Limit, int) (ratelimit.Result, error) {
	f.at("the store of the limits")
	return ratelimit.Result{Allowed: true}, nil
}

// in returns a service with the faults of f in its handlers.
func (f *fault) in(desc grpc.ServiceDesc) *grpc.ServiceDesc {
	desc.Methods, desc.Streams = slices.Clone(desc.Methods), slices.Clone(desc.Streams)
	for i, m := range desc.Methods {
		desc.Methods[i].Handler = func(srv any, ctx context.Context, dec func(any) error, chain grpc.UnaryServerInterceptor) (any, error) {
			return m.Handler(srv, ctx, dec, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				handler := func(ctx context.Context, req any) (any, error) {
					f.at("the handler")
					return next(ctx, req)
				}
				if chain == nil {
					return handler(ctx, req)
				}
				return chain(ctx, req, info, handler)
			})
		}
	}
	for i, m := range desc.Streams {
		desc.Streams[i].Handler = func(srv any, ss grpc.ServerStream) error {
			f.at("the handler")
			return m.Handler(srv, ss)
		}
	}
	return &desc
}

// faultyServer has all that a service can bring along to run around its
// handlers. Each of it panics where f says, and so do the handlers.
func faultyServer(t *testing.T, f *fault, opts ...Option) *Server {
	t.Helper()
	s := newTestServer(t, append([]Option{
		WithMetricsAddr(freeAddr(t)), WithREST(), WithProtocolErrors(), WithConnectWebSocket(WebSocketConfig{}),
		WithAuthFunc(func(ctx context.Context) (context.Context, error) {
			f.at("the AuthFunc")
			return ctx, nil
		}),
		WithLoggingOptions(logging.WithDecider(func(ctx context.Context, meta interceptors.CallMeta) *logging.Decision {
			f.at("the access log")
			return logging.DefaultLoggingDecider(ctx, meta)
		})),
		WithRateLimit(ratelimit.Config{Default: &ratelimit.Rule{Rate: "1000/s"}, Rules: []ratelimit.Rule{{Match: "/*", Rate: "1000/s", Key: ratelimit.KeyIP}}}),
		WithRateLimitStore(f),
		WithRateLimitSubject(func(context.Context) string {
			f.at("the subject of a limit")
			return "somebody"
		}),
		WithGRPCUnaryServerInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			f.at("an interceptor, before the handler")
			resp, err := handler(ctx, req)
			f.saw.Store(status.Code(err))
			f.at("an interceptor, after the handler")
			return resp, err
		}),
		WithGRPCStreamServerInterceptors(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			f.at("an interceptor, before the handler")
			err := handler(srv, ss)
			f.saw.Store(status.Code(err))
			f.at("an interceptor, after the handler")
			return err
		}),
	}, opts...)...)
	RegisterConnectService(s, f.in(thingServiceDesc), &thingService{})
	s.RegisterService(f.in(testServiceDesc), &testService{})
	s.ConnectServer().Register(connect.Method{
		Spec: connect.Spec{Procedure: testCheckPath, StreamType: connect.StreamTypeUnary, Schema: methodDescriptor(testServiceName, "Check")},
		Handler: func(_ context.Context, _ connect.Spec, stream connect.ServerStream) error {
			if err := stream.Receive(&pbhealth.HealthCheckRequest{}); err != nil {
				return err
			}
			f.at("the handler")
			return stream.Send(serving)
		},
	})
	s.RegisterService(f.in(streamServiceDesc), &streamService{})
	RegisterConnectStreams(s, f.in(streamServiceDesc), &streamService{})
	runTestServer(t, s)
	return s
}

// A wayIn is a way to call a server. end calls it and says how the call ended.
type wayIn struct {
	name, port      string
	service, method string
	end             func(ctx context.Context, t *testing.T, s *Server) string
}

func waysIn() []wayIn {
	unary := func(conn func(*testing.T, *Server) *grpc.ClientConn) func(context.Context, *testing.T, *Server) string {
		return func(ctx context.Context, t *testing.T, s *Server) string {
			return streamCode(conn(t, s).Invoke(ctx, testCheckPath, &pbhealth.HealthCheckRequest{}, &pbhealth.HealthCheckResponse{}))
		}
	}
	overConnect := func(path string) func(context.Context, *testing.T, *Server) string {
		return func(ctx context.Context, _ *testing.T, s *Server) string {
			_, _, err := connectClient(s, path).call(ctx, &pbhealth.HealthCheckRequest{})
			return streamCode(err)
		}
	}
	overREST := func(path string) func(context.Context, *testing.T, *Server) string {
		return func(_ context.Context, t *testing.T, s *Server) string {
			t.Helper()
			resp, body := restDo(t, s, http.MethodGet, path, "")
			switch {
			case resp.StatusCode == http.StatusInternalServerError:
				return codes.Internal.String()
			case resp.StatusCode != http.StatusOK:
				return resp.Header.Get("Content-Type") + body
			}
			for _, line := range readLines(t, body) {
				if line.Error != nil { // the end of a stream that has begun
					return codes.Code(line.Error.Code).String()
				}
			}
			return codes.OK.String()
		}
	}
	ways := []wayIn{
		{"gRPC", "gRPC", testServiceName, "Check", unary(func(t *testing.T, s *Server) *grpc.ClientConn {
			cc, err := grpc.NewClient(s.opts.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cc.Close() })
			return cc
		})},
		{"in memory", "memory", testServiceName, "Check", unary(func(_ *testing.T, s *Server) *grpc.ClientConn { return s.Conn() })},
		{"Connect", "HTTP", restTestService, "Act", overConnect(thingActPath)},
		{"connect-go", "HTTP", testServiceName, "Check", overConnect(testCheckPath)},
		{"REST", "HTTP", restTestService, "Get", overREST("/rt/v1/things/a")},
		{"REST stream", "HTTP", restTestService, "Watch", overREST("/rt/v1/things/a:watch")},
	}
	for _, p := range append(slices.Clone(streamProtocols), webSocketProtocol) {
		way := wayIn{name: "stream over " + p.name, port: "HTTP", service: streamServiceName, method: "Watch"}
		bidi := p.name == webSocketProtocol.name
		if bidi {
			way.method = "Chat"
		}
		if p.name == "grpc" {
			way.port = "gRPC"
		}
		way.end = func(ctx context.Context, t *testing.T, s *Server) string {
			st := p.open(t, s, ctx, "/"+way.service+"/"+way.method, bidi, &pbhealth.HealthCheckRequest{Service: "header"})
			if c, ok := st.(interface{ CloseSend() error }); ok {
				_ = c.CloseSend()
			}
			for {
				if _, err := st.Recv(); err != nil {
					return streamCode(err)
				}
			}
		}
		ways = append(ways, way)
	}
	return ways
}

var testFile = regexp.MustCompile(`grpcmux/\w+_test\.go:\d+ `)

// recoveredPanics is the counter of the panics that a server has recovered.
func recoveredPanics(t *testing.T) (n float64) {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "grpc_req_panics_recovered_total" {
			n += f.GetMetric()[0].GetCounter().GetValue()
		}
	}
	return n
}

// panicIsLogged checks that the log has one line with the value of a panic, and
// that it says of which call, and where in the tests.
func panicIsLogged(t *testing.T, lines func() []map[string]any, action, value string) {
	t.Helper()
	var logged []map[string]any
	eventually(func() bool {
		logged = slices.DeleteFunc(lines(), func(l map[string]any) bool { return !strings.Contains(fmt.Sprint(l), "boom") })
		return len(logged) > 0
	})
	if len(logged) != 1 {
		t.Errorf("%d lines of the log have the panic, want one: %v", len(logged), logged)
		return
	}
	l := logged[0]
	if l["level"] != "ERROR" || l["code"] != float64(codes.Internal) || l["error"] != "internal error" || l["action"] != action ||
		l["panic"] != value || !testFile.MatchString(fmt.Sprint(l["stack"])) {
		t.Errorf("logged as %v", l)
	}
}

// Whatever runs in a call can panic, the handler and all that a service brings
// along to run around it. That ends the call and nothing else: the caller gets
// INTERNAL, the panic is counted once and is in the log once, and the server
// answers the next call.
func TestPanicEndsItsCall(t *testing.T) {
	everywhere := []string{"gRPC", "memory", "HTTP"}
	f := &fault{}
	for _, on := range []struct {
		server string
		opts   []Option
		places []faultyPlace
	}{
		{"", nil, []faultyPlace{
			{"the AuthFunc", everywhere, []string{"gRPC", "memory"}},
			{"the subject of a limit", []string{"gRPC"}, []string{"gRPC"}},
			{"an interceptor, before the handler", everywhere, everywhere},
			{"an interceptor, after the handler", everywhere, everywhere},
			{"the handler", everywhere, everywhere},
			{"the store of the limits", []string{"gRPC"}, nil},
			{"the access log", []string{"gRPC", "memory"}, nil},
		}},
		{"without interceptors on the HTTP port, ", []Option{WithoutHTTPInterceptors()}, []faultyPlace{
			{"the AuthFunc", []string{"HTTP"}, nil},
			{"the handler", []string{"HTTP"}, nil},
		}},
	} {
		s := faultyServer(t, f, on.opts...)
		for _, tt := range on.places {
			for _, way := range waysIn() {
				if !slices.Contains(tt.ports, way.port) {
					continue
				}
				t.Run(on.server+tt.place+"/"+way.name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					lines, panics, ended := captureLogs(t), recoveredPanics(t), handled(t, way.service, way.method)

					want := codes.Internal
					if way.name == "connect-go" && tt.place == "an interceptor, after the handler" {
						want = codes.OK // the handler has sent its answer itself
					}
					f.due.Store(tt.place)
					if got := way.end(ctx, t, s); got != want.String() {
						t.Errorf("the call ended with %s, want %s", got, want)
					}
					if saw := f.saw.Load(); tt.place == "the handler" && on.opts == nil && saw != codes.Internal {
						t.Errorf("the custom interceptor saw %v, want %s", saw, codes.Internal)
					}
					f.due.Store("")
					if n := recoveredPanics(t) - panics; n != 1 {
						t.Errorf("counted %v times, want once", n)
					}
					if slices.Contains(tt.inMetrics, way.port) {
						countedOnce(t, codes.Internal, ended, handled(t, way.service, way.method))
					}
					if got := way.end(ctx, t, s); got != codes.OK.String() {
						t.Errorf("the next call ended with %s, want %s", got, codes.OK)
					}
					panicIsLogged(t, lines, "/"+way.service+"/"+way.method, "boom "+tt.place)
				})
			}
		}
	}
}

// A faultyPlace is where a call panics.
type faultyPlace struct {
	place     string
	ports     []string // where it runs, or where only the server of this package recovers it
	inMetrics []string // the ports on which it runs inside the metrics
}

// brokenAnswer panics when it is written.
type brokenAnswer struct{ *pbhealth.HealthCheckResponse }

func (brokenAnswer) ProtoReflect() protoreflect.Message { panic("boom") }

// A message can panic too: the Validate method of a request, before the handler
// has it, and an answer that is written, after the chain.
func TestPanicOfAMessage(t *testing.T) {
	s := newTestServer(t)
	desc := testServiceDesc
	desc.Methods = slices.Clone(desc.Methods)
	mutate := slices.IndexFunc(desc.Methods, func(m grpc.MethodDesc) bool { return m.MethodName == "Mutate" })
	desc.Methods[mutate].Handler = func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error) {
		return brokenAnswer{}, nil
	}
	RegisterConnectService(s, &desc, &testService{})
	runTestServer(t, s)
	request := &pbhealth.HealthCheckRequest{Service: "panic in Validate"}
	overConnect := func(path string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, _, err := connectClient(s, path).call(ctx, request)
			return err
		}
	}
	for _, tt := range []struct {
		name, path string
		call       func(context.Context) error
	}{
		{"request, gRPC", testCheckPath, func(ctx context.Context) error {
			return s.Conn().Invoke(ctx, testCheckPath, request, &pbhealth.HealthCheckResponse{})
		}},
		{"request, Connect", testCheckPath, overConnect(testCheckPath)},
		{"answer, Connect", testMutatePath, overConnect(testMutatePath)},
	} {
		lines := captureLogs(t)
		if got := streamCode(tt.call(t.Context())); got != codes.Internal.String() {
			t.Errorf("%s: the call ended with %s", tt.name, got)
		}
		panicIsLogged(t, lines, tt.path, "boom")
	}
}

// A call can have no line in the log: the decider does not want one, and calls of
// the health service never have one. When it panics it gets one.
func TestPanicOfACallThatIsNotLogged(t *testing.T) {
	s := newTestServer(t, WithLoggingOptions(logging.WithDecider(func(context.Context, interceptors.CallMeta) *logging.Decision {
		return &logging.Decision{}
	})))
	s.RegisterService(&testServiceDesc, &testService{})
	s.AddHealthChecker(func(context.Context) error { panic("boom") })
	runTestServer(t, s)
	for path, want := range map[string]codes.Code{
		pbhealth.Health_Check_FullMethodName: codes.Internal,
		testCheckPath:                        codes.OK,
	} {
		lines := captureLogs(t)
		if err := s.Conn().Invoke(t.Context(), path, &pbhealth.HealthCheckRequest{}, &pbhealth.HealthCheckResponse{}); status.Code(err) != want {
			t.Errorf("%s ended with %v, want %s", path, err, want)
		}
		if want == codes.Internal {
			panicIsLogged(t, lines, path, "boom")
		} else if got := lines(); len(got) > 0 {
			t.Errorf("%s is logged as %v", path, got)
		}
	}
}

// PANIC_RECOVERY=false is for whoever wants to see the process end.
func TestPanicWithoutRecovery(t *testing.T) {
	noRecovery = true
	t.Cleanup(func() { noRecovery = false })
	for _, place := range []string{"the AuthFunc", "the interceptor", "the handler"} {
		at := func(here string) {
			if here == place {
				panic(here)
			}
		}
		unary, stream := NewFullMiddleWare(WithMetricsAddr(""),
			WithAuthFunc(func(ctx context.Context) (context.Context, error) {
				at("the AuthFunc")
				return ctx, nil
			}),
			WithGRPCUnaryServerInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				at("the interceptor")
				return handler(ctx, req)
			}),
			WithGRPCStreamServerInterceptors(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
				at("the interceptor")
				return handler(srv, ss)
			}))
		for kind, call := range map[string]func() error{
			"unary": func() error {
				_, err := chainUnaryInterceptors(unary)(t.Context(), &pbhealth.HealthCheckRequest{}, &grpc.UnaryServerInfo{FullMethod: testCheckPath},
					func(context.Context, any) (any, error) { at("the handler"); return serving, nil })
				return err
			},
			"stream": func() error {
				return chainStreamInterceptors(stream)(nil, &restServerStream{ctx: t.Context()}, &grpc.StreamServerInfo{FullMethod: streamWatchPath},
					func(any, grpc.ServerStream) error { at("the handler"); return nil })
			},
		} {
			func() {
				defer func() {
					if p := recover(); p != place {
						t.Errorf("%s, %s: recovered %v", kind, place, p)
					}
				}()
				t.Errorf("%s, %s: the call ended with %v", kind, place, call())
			}()
		}
	}
}
