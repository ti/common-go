// Package grpcmux serves one gRPC service implementation over native gRPC,
// grpc-gateway REST, ConnectRPC and plain HTTP, with logging, metrics,
// tracing, auth, health and graceful shutdown built in.
//
// Ports (all configurable): HTTP on :8080 (HTTP/1.1 + h2c, or TLS), native
// gRPC on :8081, Prometheus metrics on :9090.
package grpcmux

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"

	"github.com/ti/common-go/graceful"
	"github.com/ti/common-go/grpcmux/mux"
	"github.com/ti/common-go/log"
	"github.com/ti/common-go/tools/ratelimit"
)

// NewServer creates a server with the default middleware. Register services
// on it, then call [Server.Start].
func NewServer(opts ...Option) *Server {
	o := evaluateOptions(opts)
	if o.logger == nil {
		o.logger = interceptorLogger()
	}
	o.drain = newDrainer()
	chains := buildInterceptors(o)
	serverOpts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(chains.grpcUnary...),
		grpc.ChainStreamInterceptor(chains.grpcStream...),
	}
	if !o.withOutKeepAliveOpts {
		serverOpts = append(serverOpts,
			grpc.KeepaliveParams(o.keepaliveParams),
			grpc.KeepaliveEnforcementPolicy(o.keepalivePolicy))
	}
	serverOpts = append(serverOpts, o.grpcServerOpts...)
	if o.tracing {
		// Health probes are neither logged nor traced.
		serverOpts = append(serverOpts, grpc.StatsHandler(otelgrpc.NewServerHandler(
			otelgrpc.WithFilter(func(info *stats.RPCTagInfo) bool {
				return !strings.HasPrefix(info.FullMethodName, "/"+pbhealth.Health_ServiceDesc.ServiceName+"/")
			}),
		)))
	}

	s := &Server{
		Logger:     o.logger,
		opts:       o,
		grpcServer: grpc.NewServer(serverOpts...),
		health:     newHealthServer(o.healthCheckers),
		drain:      o.drain,
		bodies:     o.bodyLimits(),
		ctx:        log.NewContextWithLogger(context.Background(), log.Default(false)),
	}
	if !o.withoutHTTPInterceptors {
		s.httpUnary = chainUnaryInterceptors(chains.httpUnary)
		s.httpStream = chainStreamInterceptors(chains.httpStream)
	}
	s.initMemConn(serverOpts...)
	s.registerGRPC(&pbhealth.Health_ServiceDesc, s.health)

	muxOpts := []mux.Option{
		mux.WithAuthFunc(o.authFunction),
		mux.WithNoAuthPrefixes(o.noAuthPrefix...),
		mux.WithNoAuthMethods(o.noAuthMethods...),
		mux.WithClientIP(o.trustedProxies().FromRequest),
	}
	if o.webSocket != nil && o.authFunction != nil {
		muxOpts = append(muxOpts, mux.WithDeferredAuth(s.opensWebSocketCall))
	}
	if o.platform.rest {
		muxOpts = append(muxOpts, mux.WithRouteResolver(s.resolveREST), mux.WithNotFoundStatus())
	}
	if o.platform.rest || o.platform.typedErrors {
		// REST is a new surface, so it starts with the typed form.
		muxOpts = append(muxOpts, mux.WithTypedErrorDetails())
	}
	var middleWares []func(http.Handler) http.Handler
	if o.rateLimiter() != nil {
		// Client-IP rules before authentication, subject rules after it and
		// before the application's own middleware.
		muxOpts = append(muxOpts, mux.WithPreAuth(func(w http.ResponseWriter, r *http.Request) int {
			return s.limitHTTP(w, r, ratelimit.PreAuth)
		}))
		middleWares = append(middleWares, s.rateLimitMiddleware)
	}
	// A call over its rate limit takes no place, and the application's own
	// middleware may read the body.
	middleWares = append(middleWares, s.limitBodies)
	muxOpts = append(muxOpts, mux.WithMiddleWares(append(middleWares, o.httpMiddleWares...)...))
	if o.protocolErrors {
		muxOpts = append(muxOpts, mux.WithProtocolErrors())
	}
	if o.panicDetails {
		muxOpts = append(muxOpts, mux.WithPanicDetails())
	}
	if o.metricsAddr != "" {
		muxOpts = append(muxOpts, mux.WithPanicCounter(panicsCounter().Inc))
	}
	if o.withoutQueryAccessToken {
		muxOpts = append(muxOpts, mux.WithoutQueryAccessToken())
	}
	if o.withoutMethodOverride {
		muxOpts = append(muxOpts, mux.WithoutMethodOverride())
	}
	if len(o.preHTTPMiddleWares) > 0 {
		muxOpts = append(muxOpts, mux.WithPreMiddleWares(o.preHTTPMiddleWares...))
	}
	if o.logBody {
		muxOpts = append(muxOpts, mux.WithLogBody())
	}
	if noRecovery {
		muxOpts = append(muxOpts, mux.WithoutRecovery())
	}
	if o.useCamelCase {
		muxOpts = append(muxOpts, mux.WithUseCamelCase())
	}
	if o.cors != nil {
		muxOpts = append(muxOpts, mux.WithCORS(*o.cors))
	}
	s.mux = mux.NewServeMux(muxOpts...)
	runtime.WithMiddlewares(handOverForm)(s.mux.ServeMux()) // before it has a route
	runtime.WithMetadata(s.limitGenerated)(s.mux.ServeMux())
	if o.reflection {
		s.registerReflection()
	}
	return s
}

var noRecovery = os.Getenv("PANIC_RECOVERY") == "false"

// Server serves gRPC, HTTP (REST, ConnectRPC, custom handlers) and metrics.
type Server struct {
	// Logger is the logger used for server lifecycle and gRPC access logs.
	Logger logging.Logger
	// HTTPServer is the running HTTP server. It is nil until Start has
	// created it; do not replace it.
	HTTPServer *http.Server

	opts          *options
	mux           *mux.ServeMux
	httpServerMux *http.ServeMux // custom handlers registered with Handle
	wsServeMux    *http.ServeMux // WebSocket handlers
	// wsProcedures are the Connect procedures mounted with WebSocket support
	// (mountConnect); written before the server starts.
	wsProcedures map[string]bool
	wsCalls      webSocketCalls
	health       *simpleHealthServer
	grpcServer   *grpc.Server
	// httpUnary is the interceptor chain run by the HTTP bridges; nil when
	// disabled with WithoutHTTPInterceptors.
	httpUnary grpc.UnaryServerInterceptor
	// httpStream is the same for streaming procedures of the connect-go
	// server.
	httpStream grpc.StreamServerInterceptor
	// drain is the draining signal and the registry of open streams.
	drain *drainer
	// leaving is set when the server begins to close (see leave).
	leaving atomic.Bool
	// bodies are the limits of request bodies on the HTTP port.
	bodies *bodyLimits
	// managed is set by Start: the server runs under graceful and drives
	// the process-wide drain signal.
	managed atomic.Bool
	// releaseDrain releases this server's hold on graceful.Draining
	// (graceful.DeferDrain); nil when the server is not run under graceful.
	releaseDrain atomic.Pointer[func()]
	// restRouter matches the REST routes of WithREST; nil without any.
	restRouter *runtime.ServeMux
	// connectProcs are the Connect procedures of the HTTP port, and streams
	// says of each which side sends more than one message.
	connectProcs     map[string]bool
	streams          map[string]connect.StreamType
	connectProcsOnce sync.Once
	// autoHTTPMethods are the methods served by WithAutoHTTP.
	autoHTTPMethods map[string]bool
	// bridgedServices are the "/pkg.Service/" prefixes whose streams were
	// registered with RegisterConnectStreams.
	bridgedServices map[string]bool

	// In-memory gRPC server and client connection (see Conn).
	bufServer   *grpc.Server
	bufListener *listener
	memConn     *grpc.ClientConn

	handlerOnce sync.Once
	handler     http.Handler

	connectOnce   sync.Once
	connectServer *connect.Server // connect-go v2 handlers, see ConnectServer

	ctx context.Context // carries the server logger

	mu            sync.Mutex // guards HTTPServer and metricsServer, set by the start functions
	metricsServer *http.Server
}

// Start runs the gRPC, HTTP and metrics servers and blocks until the process
// is asked to stop (SIGINT/SIGTERM, graceful.Close, or a server failing to
// start). It then calls [Server.Close] and every other closer registered with
// graceful.AddCloser, and returns.
//
// Start does not say whether a server failed: a main that ends with it exits
// with status 0 even when a port could not be bound. Prefer [Server.Run].
func (s *Server) Start() {
	_ = s.Run()
}

// Run is [Server.Start] that reports a failure: it returns an error when a
// server could not start or stopped serving unexpectedly (the port is in
// use, a TLS file is missing), and nil after a requested shutdown. In both
// cases the shutdown sequence has completed.
//
//	if err := gs.Run(); err != nil {
//		log.Action("Server").Fatal(err.Error()) // exit status 1
//	}
func (s *Server) Run() error {
	graceful.AddCloser(s.Close)
	// The process-wide drain signal (graceful.Draining, which background work
	// watches) fires together with this server's: after the PRE_STOP wait,
	// when the server stops accepting, not when the signal arrives.
	release := graceful.DeferDrain() // must follow AddCloser(s.Close): it is tied to that closer
	s.releaseDrain.Store(&release)
	s.managed.Store(true)
	return graceful.Run(s.ctx,
		s.startGRPC,
		s.startMetrics,
		s.startHTTP,
	)
}

// RegisterService registers a service on the gRPC server (and the in-memory
// connection). With [WithAutoHTTP] each unary method is also served as
// POST /{package.Service}/{Method} with a JSON body.
//
// It implements grpc.ServiceRegistrar, so generated pb.RegisterXxxServer(gs, impl)
// functions call it.
func (s *Server) RegisterService(desc *grpc.ServiceDesc, serviceImpl any) {
	s.registerGRPC(desc, serviceImpl)
	if !s.opts.autoHTTP {
		return
	}
	if s.autoHTTPMethods == nil {
		s.autoHTTPMethods = map[string]bool{}
	}
	for _, m := range desc.Methods {
		fullMethod := "/" + desc.ServiceName + "/" + m.MethodName
		s.autoHTTPMethods[fullMethod] = true
		s.Logger.Log(s.ctx, logging.LevelDebug, "handled", "path", fullMethod)
		s.mux.Handle(http.MethodPost, fullMethod, s.newAutoHTTPHandler(serviceImpl, fullMethod, m))
	}
}

// registerGRPC registers a service on both gRPC servers.
func (s *Server) registerGRPC(desc *grpc.ServiceDesc, serviceImpl any) {
	s.health.addService(desc.ServiceName)
	s.registerREST(desc, serviceImpl)
	s.grpcServer.RegisterService(desc, serviceImpl)
	s.bufServer.RegisterService(desc, serviceImpl)
}

// newAutoHTTPHandler serves one unary method as a JSON POST route on the
// grpc-gateway mux, running the HTTP interceptor chain.
func (s *Server) newAutoHTTPHandler(server any, fullMethod string, m grpc.MethodDesc) runtime.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request, _ map[string]string) {
		ctx, cancel := context.WithCancel(req.Context())
		defer cancel()
		serverMux := s.ServeMux()
		inbound, outbound := runtime.MarshalerForRequest(serverMux, req)
		dec := func(v any) error {
			body, st := receiveBody(req.Body, req.ContentLength, s.bodies.of(fullMethod, fullMethod).Bytes, false)
			if st != nil {
				return st.Err()
			}
			if err := inbound.NewDecoder(bytes.NewReader(body)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
				return invalidArgument(ctx, err)
			}
			return nil
		}
		resp, stream, err := s.invokeUnary(ctx, req, server, fullMethod, m, dec)
		if err != nil {
			runtime.HTTPError(ctx, serverMux, outbound, w, req, err)
			return
		}
		header, trailer := stream.metadata()
		ctx = runtime.NewServerMetadataContext(ctx, runtime.ServerMetadata{HeaderMD: header, TrailerMD: trailer})
		runtime.ForwardResponseMessage(ctx, serverMux, outbound, w, req, resp,
			serverMux.GetForwardResponseOptions()...)
	}
}

// Conn returns an in-memory client connection to this server's services. It
// goes through the full gRPC interceptor chain (including auth), without a
// network hop. Typical use: serve grpc-gateway routes with interceptors,
//
//	pb.RegisterXxxHandlerClient(ctx, gs.ServeMux(), pb.NewXxxClient(gs.Conn()))
func (s *Server) Conn() *grpc.ClientConn {
	return s.memConn
}

func (s *Server) initMemConn(opts ...grpc.ServerOption) {
	s.bufListener = newListener()
	conn, err := grpc.NewClient("passthrough:///buf",
		grpc.WithContextDialer(s.bufListener.DialContext),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		panic(errors.New("grpcmux: in-memory connection: " + err.Error()))
	}
	s.memConn = conn
	s.bufServer = grpc.NewServer(opts...)
}

// HandleFunc registers a route on the grpc-gateway mux (supports
// path templates such as /v1/items/{id}).
func (s *Server) HandleFunc(method, path string, h runtime.HandlerFunc) {
	s.mux.Handle(method, path, h)
}

// AddHealthChecker registers a custom health check function. All checkers
// run on every health Check (gRPC health and HTTP /readyz); any error reports
// NOT_SERVING. Safe to call at any time.
func (s *Server) AddHealthChecker(checker HealthChecker) {
	s.health.addChecker(checker)
}

// Handle registers a custom HTTP handler (net/http ServeMux pattern). It runs
// behind the same middleware as gateway routes: CORS, request ID, logging,
// auth and recovery. Register handlers before Start.
func (s *Server) Handle(pattern string, handler http.Handler) {
	if s.httpServerMux == nil {
		s.httpServerMux = http.NewServeMux()
	}
	s.httpServerMux.Handle(pattern, handler)
}

// HandleWebSocket registers a WebSocket handler for the given pattern.
// Unlike Handle/HandleFunc, WebSocket handlers registered here are served
// by a dedicated mux that intercepts upgrade requests before the main handler.
// This ensures WebSocket upgrade requests bypass HTTP/2 routing.
//
// The handler receives plain HTTP/1.1 upgrade requests and should perform
// the WebSocket handshake itself (e.g. via gorilla/websocket Upgrader).
//
// Auth middleware is NOT applied to these handlers — add your own auth logic
// inside the handler if needed.
func (s *Server) HandleWebSocket(pattern string, handler http.Handler) {
	if s.wsServeMux == nil {
		s.wsServeMux = http.NewServeMux()
	}
	s.wsServeMux.Handle(pattern, handler)
}

// ServeMux returns the grpc-gateway mux, for pb.RegisterXxxHandlerServer.
func (s *Server) ServeMux() *runtime.ServeMux {
	return s.mux.ServeMux()
}

// GrpcServer returns the native *grpc.Server.
func (s *Server) GrpcServer() *grpc.Server {
	return s.grpcServer
}

// httpHandler builds the HTTP handler once: built-in routes, custom handlers
// with the gateway mux as fallback, WebSocket dispatch and tracing.
func (s *Server) httpHandler() http.Handler {
	s.handlerOnce.Do(func() {
		// Liveness: the process is up and serving HTTP. Never fails because of
		// dependencies or draining, so a liveness probe never restarts a pod
		// that is merely unready.
		healthz := func(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
			_, _ = io.WriteString(w, pbhealth.HealthCheckResponse_SERVING.String())
		}
		s.HandleFunc(http.MethodGet, "/healthz", healthz) // HEAD is served as GET by the middleware
		// Readiness: the gRPC health status (NOT_SERVING before start, while
		// draining, or when a health checker fails).
		readyz := func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
			if !s.health.ready(r.Context()) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, pbhealth.HealthCheckResponse_NOT_SERVING.String())
				return
			}
			_, _ = io.WriteString(w, pbhealth.HealthCheckResponse_SERVING.String())
		}
		s.HandleFunc(http.MethodGet, "/readyz", readyz)
		s.HandleFunc(http.MethodGet, "/favicon.ico", func(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
			w.Header().Set("Cache-Control", "public, max-age=31536000")
			w.Header().Set("Expires", time.Now().AddDate(1, 0, 0).Format(time.RFC1123))
		})
		if s.debugHandlersEnabled() {
			s.HandleFunc(http.MethodGet, "/debug/**", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
				http.DefaultServeMux.ServeHTTP(w, r)
			})
		}

		if s.connectServer != nil {
			if s.httpServerMux == nil {
				s.httpServerMux = http.NewServeMux()
			}
			s.mountConnect(s.httpServerMux)
		}
		var handler http.Handler
		if s.restRouter != nil && s.httpServerMux == nil {
			s.httpServerMux = http.NewServeMux()
		}
		if s.httpServerMux == nil {
			handler = s.mux
		} else {
			// Custom handlers (registered via Handle) are served by httpServerMux,
			// with the raw gateway mux as the fallback for every other path. The
			// middleware chain (logging, auth, recovery, request ID, ...) wraps
			// the combined handler exactly once.
			// REST routes (WithREST) are dispatched ahead of the gateway mux.
			s.httpServerMux.Handle("/", s.restOrGateway())
			handler = s.mux.Middleware(s.httpServerMux)
		}
		// WebSocket upgrades go to wsServeMux before anything else.
		if s.wsServeMux != nil {
			wsMux, inner := s.wsServeMux, handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					// Upgrades without a HandleWebSocket route go on to the
					// main handler (Connect RPCs over WebSocket).
					if _, pattern := wsMux.Handler(r); pattern != "" {
						wsMux.ServeHTTP(w, r)
						return
					}
				}
				inner.ServeHTTP(w, r)
			})
		}
		// Connect and gateway requests on the HTTP port don't pass through the
		// gRPC StatsHandler, so trace them here. Spans are named after the
		// request path (for an RPC, /pkg.Service/Method).
		if s.opts.tracing {
			// otelhttp records the raw query string on the server span
			// (url.query); keep the parameter names and drop the values.
			traced := handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redactSpanQuery(r)
				traced.ServeHTTP(w, r)
			})
			handler = otelhttp.NewHandler(handler, "http.server",
				// Health probes are neither logged nor traced.
				otelhttp.WithFilter(func(r *http.Request) bool { return !probePaths[r.URL.Path] }),
				otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
					if r.URL != nil && r.URL.Path != "" {
						return r.Method + " " + r.URL.Path
					}
					return r.Method
				}),
			)
		}
		if s.opts.drainStreams || s.opts.platform.streamLimits != nil || s.bodies.flight != nil {
			// Outside every wrapper, so the controller reaches the connection:
			// what ends a stream uses it to wake a handler that is blocked
			// reading the request or writing the answer (see connection), and
			// a body that is counted has a time to arrive (see bodyCall.arrive).
			inner := handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := context.WithValue(r.Context(), responseControllerKey{}, http.NewResponseController(w))
				inner.ServeHTTP(w, r.WithContext(ctx))
			})
		}
		if s.opts.webSocket != nil {
			// Outside every wrapper: a call is open until its last word is
			// sent, its span has ended and its line is in the log.
			inner := handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if s.opensWebSocketCall(r) {
					defer s.wsCalls.begin(http.NewResponseController(w))()
				}
				inner.ServeHTTP(w, r)
			})
		}
		s.handler = s.opts.rescueHTTP(s.leave(handler))
	})
	return s.handler
}

// leave ends an HTTP/1.x connection with its next answer once the server has
// begun to close. A client that keeps its connection moves on this way before
// the listeners close, and loses no request.
//
// An HTTP/2 connection is left as it is. Its client is told with a GOAWAY, at
// the end of the PRE_STOP wait: a request that crosses a GOAWAY is refused.
func (s *Server) leave(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An answer that switches protocols needs the header for itself.
		if s.leaving.Load() && r.ProtoMajor == 1 && r.Header.Get("Upgrade") == "" {
			w.Header().Set("Connection", "close")
		}
		next.ServeHTTP(w, r)
	})
}

// newHTTPServer configures HTTP/1.1 plus HTTP/2 (h2c by default, h2 with TLS)
// using only the standard library.
//
// There is no ReadTimeout or WriteTimeout on purpose: streaming RPCs (gRPC
// server streaming, Connect streams, WebSockets) are long-lived, and a write
// timeout kills them mid-stream ("missing EndStreamResponse"). Only the header
// phase is bounded.
func (s *Server) newHTTPServer(handler http.Handler, useTLS bool) *http.Server {
	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)
	if useTLS {
		protocols.SetHTTP2(true)
	} else {
		protocols.SetUnencryptedHTTP2(true)
	}
	return &http.Server{
		Addr:                  s.opts.httpAddr,
		Handler:               handler,
		Protocols:             protocols,
		ReadHeaderTimeout:     s.opts.readHeaderTimeout,
		IdleTimeout:           s.opts.idleTimeout,
		MaxHeaderBytes:        s.opts.maxHeaderBytes,
		DisableClientPriority: s.opts.disableClientPriority,
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: s.opts.maxConcurrentStreams,
		},
		// Every request context carries the draining signal (see Draining).
		BaseContext: func(net.Listener) context.Context {
			return withDrainer(context.Background(), s.drain)
		},
	}
}

func (s *Server) startHTTP(ctx context.Context) error {
	tlsCert, tlsKey := s.opts.tlsCertFile, s.opts.tlsKeyFile
	useTLS := tlsCert != "" && tlsKey != ""
	srv := s.newHTTPServer(s.httpHandler(), useTLS)
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.opts.httpAddr)
	if err != nil {
		return fmt.Errorf("start http: %w", err)
	}
	s.mu.Lock()
	s.HTTPServer = srv
	s.mu.Unlock()
	s.warnOfOpenCORS(ctx)
	if useTLS {
		s.Logger.Log(ctx, logging.LevelInfo, "Start https (TLS) at "+s.opts.httpAddr)
		err = srv.ServeTLS(lis, tlsCert, tlsKey)
	} else {
		s.Logger.Log(ctx, logging.LevelInfo, "Start http at "+s.opts.httpAddr)
		err = srv.Serve(lis)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve http: %w", err)
	}
	return nil
}

// warnOfOpenCORS says that nobody has chosen who may call this server from a
// browser: the default is every website, with the cookies of its visitor (see
// CORSConfig.AllowedOrigins). It stays the default, because services rely on it
// whose callers send a token in a header. A server without an AuthFunc has no
// credentials to lose, and a list that names "*" is a choice.
func (s *Server) warnOfOpenCORS(ctx context.Context) {
	cors := s.opts.cors
	if s.opts.authFunction == nil || (cors != nil && (cors.Disabled || len(cors.AllowedOrigins) > 0)) {
		return
	}
	s.Logger.Log(ctx, logging.LevelWarn, "CORS: any website can call this server with the cookies of its visitors, and read the answers. "+
		`Name the origins in cors.allowedOrigins (WithCORS), or "*" where no caller is known by a cookie`)
}

func (s *Server) startGRPC(ctx context.Context) error {
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.opts.grpcAddr)
	if err != nil {
		s.Logger.Log(s.ctx, logging.LevelError, "Listen grpc "+s.opts.grpcAddr+" error for "+err.Error())
		return fmt.Errorf("start grpc: %w", err)
	}
	for name := range s.grpcServer.GetServiceInfo() {
		s.health.addService(name) // services registered on GrpcServer() directly
	}
	go func() { _ = s.bufServer.Serve(s.bufListener) }()
	s.health.setServing(true)
	s.Logger.Log(ctx, logging.LevelInfo, "Start grpc at "+s.opts.grpcAddr)
	if err := s.grpcServer.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve grpc: %w", err)
	}
	return nil
}

// startMetrics serves Prometheus metrics. An empty metrics address disables it.
func (s *Server) startMetrics(ctx context.Context) error {
	if s.opts.metricsAddr == "" {
		return nil
	}
	httpMux := http.NewServeMux()
	httpMux.Handle("/metrics", promhttp.HandlerFor(prometheus.DefaultGatherer,
		promhttp.HandlerOpts{EnableOpenMetrics: true}))
	srv := &http.Server{
		Addr:              s.opts.metricsAddr,
		ReadHeaderTimeout: 3 * time.Second,
		Handler:           httpMux,
	}
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.opts.metricsAddr)
	if err != nil {
		return fmt.Errorf("start metrics: %w", err)
	}
	s.mu.Lock()
	s.metricsServer = srv
	s.mu.Unlock()
	s.Logger.Log(ctx, logging.LevelInfo, "Start metrics at "+s.opts.metricsAddr)
	if err := srv.Serve(lis); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve metrics: %w", err)
	}
	return nil
}

// maxPreStop caps the PRE_STOP wait.
const maxPreStop = 5 * time.Minute

// preStopDelay parses PRE_STOP: unset, "0" or "0s" → no wait; a duration →
// that wait, capped at 5 minutes; anything unparsable → 1 minute.
func preStopDelay() time.Duration {
	v := os.Getenv("PRE_STOP")
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	switch {
	case err != nil:
		return time.Minute
	case d <= 0:
		return 0
	case d > maxPreStop:
		return maxPreStop
	}
	return d
}

// Close shuts the server down gracefully:
//
//  1. health switches to NOT_SERVING (gRPC health and /readyz), so readiness
//     probes take the pod out of rotation;
//  2. it waits PRE_STOP (see preStopDelay) while load balancers catch up;
//     requests keep being served during the wait, also on connections that
//     clients have kept; over HTTP/1.x an answer ends its connection;
//  3. draining begins: the [Draining] signal fires, so handlers that watch it
//     end their streams, and with [WithDrainStreams] the streams still open
//     after the grace are canceled and end with UNAVAILABLE;
//  4. HTTP Shutdown and gRPC GracefulStop run in parallel and wait for
//     in-flight requests and streams, also for the ones over WebSocket
//     ([WithConnectWebSocket]; not for [Server.HandleWebSocket] routes);
//  5. if ctx expires first, remaining connections are closed forcibly.
//
// Kubernetes' terminationGracePeriodSeconds must exceed PRE_STOP plus the
// longest request you want to let finish.
func (s *Server) Close(ctx context.Context) error {
	s.health.setServing(false)
	s.mu.Lock()
	httpServer, metricsServer := s.HTTPServer, s.metricsServer
	s.mu.Unlock()
	// Not SetKeepAlivesEnabled(false), which also closes the connections that
	// wait for their next request: one that is on its way would fail, although
	// this server still answers, and a client does not repeat a POST.
	s.leaving.Store(true)
	if d := preStopDelay(); d > 0 {
		s.Logger.Log(s.ctx, logging.LevelInfo, fmt.Sprintf("wait %s (PRE_STOP) before stopping", d))
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}

	s.drain.begin()
	// Only this server's share of the process-wide signal: it fires when
	// the last server run under graceful has released it.
	if release := s.releaseDrain.Load(); release != nil {
		(*release)()
	}
	s.drain.cancelStreams(drainAlways)
	if s.opts.drainStreams {
		if grace := s.opts.drainStreamsGrace; grace > 0 {
			timer := time.AfterFunc(grace, func() { s.drain.cancelStreams(drainAll) })
			defer timer.Stop()
		} else {
			s.drain.cancelStreams(drainAll)
		}
	}

	var wg sync.WaitGroup
	var httpErr error
	if httpServer != nil {
		wg.Go(func() {
			err := httpServer.Shutdown(ctx)
			if err != nil {
				_ = httpServer.Close()
			}
			// After Shutdown, when no handshake is under way any more.
			if err = cmp.Or(err, s.wsCalls.wait(ctx)); err != nil {
				httpErr = fmt.Errorf("shutdown http: %w", err)
			}
		})
	}
	var grpcErr error
	wg.Go(func() {
		stopped := make(chan struct{})
		go func() {
			s.grpcServer.GracefulStop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-ctx.Done():
			s.grpcServer.Stop()
			grpcErr = fmt.Errorf("stop grpc: %w", ctx.Err())
		}
	})
	wg.Wait()

	s.bufServer.Stop()
	_ = s.bufListener.Close()
	_ = s.memConn.Close()
	var metricsErr error
	if metricsServer != nil {
		metricsErr = metricsServer.Shutdown(ctx)
	}
	return errors.Join(httpErr, grpcErr, metricsErr)
}

// listener is an in-memory net.Listener backing Conn.
type listener struct {
	connections chan net.Conn
	done        chan struct{}
	closeOnce   sync.Once
}

func newListener() *listener {
	return &listener{connections: make(chan net.Conn), done: make(chan struct{})}
}

// Accept implements net.Listener.
func (l *listener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case c := <-l.connections:
		return c, nil
	}
}

// Close implements net.Listener.
func (l *listener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

// DialContext connects a client to the in-memory server.
func (l *listener) DialContext(ctx context.Context, _ string) (net.Conn, error) {
	serverSide, clientSide := net.Pipe()
	select {
	case l.connections <- serverSide:
		return clientSide, nil
	case <-l.done:
	case <-ctx.Done():
	}
	_ = serverSide.Close()
	_ = clientSide.Close()
	return nil, net.ErrClosed
}

// Addr implements net.Listener.
func (l *listener) Addr() net.Addr {
	return memAddr{}
}

type memAddr struct{}

func (memAddr) Network() string { return "memory" }
func (memAddr) String() string  { return "grpcmux-memconn" }

// probePaths are the health endpoints: they are not traced (and not logged,
// see mux).
var probePaths = map[string]bool{"/healthz": true, "/readyz": true, "/favicon.ico": true}

// debugHandlersEnabled reports whether GET /debug/** is served on the HTTP
// port: only when asked for (WithDebugHandlers(true)). The presence of an
// AuthFunc is not taken as protection: an AuthFunc may admit everyone (the
// one of a nil oidc.Provider, guest mode, does).
func (s *Server) debugHandlersEnabled() bool {
	return s.opts.debugHandlers != nil && *s.opts.debugHandlers
}

// chainStreamInterceptors composes stream interceptors into one, outermost
// first. It returns nil for an empty list.
func chainStreamInterceptors(interceptors []grpc.StreamServerInterceptor) grpc.StreamServerInterceptor {
	switch len(interceptors) {
	case 0:
		return nil
	case 1:
		return interceptors[0]
	}
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return interceptors[0](srv, ss, info, chainedStreamHandler(interceptors, 0, info, handler))
	}
}

func chainedStreamHandler(interceptors []grpc.StreamServerInterceptor, curr int,
	info *grpc.StreamServerInfo, final grpc.StreamHandler,
) grpc.StreamHandler {
	if curr == len(interceptors)-1 {
		return final
	}
	return func(srv any, ss grpc.ServerStream) error {
		return interceptors[curr+1](srv, ss, info, chainedStreamHandler(interceptors, curr+1, info, final))
	}
}

// chainUnaryInterceptors composes interceptors into one, outermost first.
// Each call builds its own chain, so an interceptor may invoke its handler
// more than once (for example, to retry).
func chainUnaryInterceptors(interceptors []grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	switch len(interceptors) {
	case 0:
		return nil
	case 1:
		return interceptors[0]
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return interceptors[0](ctx, req, info, chainedHandler(interceptors, 0, info, handler))
	}
}

func chainedHandler(interceptors []grpc.UnaryServerInterceptor, curr int,
	info *grpc.UnaryServerInfo, final grpc.UnaryHandler,
) grpc.UnaryHandler {
	if curr == len(interceptors)-1 {
		return final
	}
	return func(ctx context.Context, req any) (any, error) {
		return interceptors[curr+1](ctx, req, info, chainedHandler(interceptors, curr+1, info, final))
	}
}
