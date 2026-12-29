package grpcmux

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/metadata"

	"buf.build/go/protovalidate"
	grpcprom "github.com/grpc-ecosystem/go-grpc-middleware/providers/prometheus"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	pvinterceptor "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/selector"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/validator"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/authz"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/grpcmux/internal/caller"
	"github.com/ti/common-go/grpcmux/internal/logline"
	muxlogging "github.com/ti/common-go/grpcmux/logging"
	"github.com/ti/common-go/grpcmux/mux"
	"github.com/ti/common-go/log"
	"github.com/ti/common-go/tools/ratelimit"
	"github.com/ti/common-go/tools/routerlimit"
	"github.com/ti/common-go/tools/stacktrace"
)

// NewFullMiddleWare returns the unary and stream interceptor chains that
// [NewServer] installs on the gRPC server: rate limiting by client IP, metrics,
// access logging, auth, authz, validation (protovalidate and
// protoc-gen-validate), rate limiting, deadlines and custom interceptors, in
// that order (outermost first).
//
// Panic recovery is there three times: around everything, so that a panic ends
// its call and not the process; around auth and all that follows, so that metrics
// and access logging have such a call; and next to the handler, so that custom
// interceptors get the error of one that panics.
func NewFullMiddleWare(opts ...Option) (unaryServerInterceptors []grpc.UnaryServerInterceptor,
	streamInterceptors []grpc.StreamServerInterceptor,
) {
	c := buildInterceptors(evaluateOptions(opts))
	return c.grpcUnary, c.grpcStream
}

// interceptorChains holds the chains for each transport. httpUnary and
// httpStream are the chains the HTTP bridges (ConnectRPC, auto-HTTP,
// connect-go handlers) run: the gRPC chains without auth, access logging and
// rate limiting, which HTTP middleware performs for HTTP requests.
type interceptorChains struct {
	grpcUnary  []grpc.UnaryServerInterceptor
	grpcStream []grpc.StreamServerInterceptor
	httpUnary  []grpc.UnaryServerInterceptor
	httpStream []grpc.StreamServerInterceptor
}

// nolint: funlen
func buildInterceptors(o *options) interceptorChains {
	var c interceptorChains
	both := func(u grpc.UnaryServerInterceptor, st grpc.StreamServerInterceptor) {
		c.grpcUnary = append(c.grpcUnary, u)
		c.grpcStream = append(c.grpcStream, st)
		c.httpUnary = append(c.httpUnary, u)
		c.httpStream = append(c.httpStream, st)
	}
	grpcOnly := func(u grpc.UnaryServerInterceptor, st grpc.StreamServerInterceptor) {
		c.grpcUnary = append(c.grpcUnary, u)
		c.grpcStream = append(c.grpcStream, st)
	}
	// A panic ends at the recovery next to it and is an error for all that is
	// outside of that, so it is counted once and logged once.
	recoverPanics := func(add func(grpc.UnaryServerInterceptor, grpc.StreamServerInterceptor)) {
		if !noRecovery {
			opt := recovery.WithRecoveryHandlerContext(o.panicked)
			add(recovery.UnaryServerInterceptor(opt), recovery.StreamServerInterceptor(opt))
		}
	}

	// Around everything: gRPC recovers nothing, so a panic that got through would
	// end the process, and a service brings along what runs out here too: the
	// store of its rate limits, the decider of its log. gRPC only: the HTTP
	// middleware is around everything on the HTTP port.
	recoverPanics(grpcOnly)
	// The client address, before anything that logs, limits or stores it.
	// gRPC only: the HTTP middleware does it for the HTTP port.
	grpcOnly(clientIPInterceptors(o.trustedProxies()))

	// Rate limiting (WithRateLimit) is gRPC only: the HTTP middleware does it
	// for the HTTP port, so no call is counted twice. Rules keyed by client
	// IP run before authentication, so they also bound calls whose
	// credentials are rejected, and before logging, so that a flood which
	// they turn away does not go into the log. The limiter counts it.
	limiter := o.rateLimiter()
	if limiter != nil {
		grpcOnly(rateLimitInterceptors(o, limiter, ratelimit.PreAuth))
	}
	// Metrics and logging are outside everything that refuses a call, so both
	// have the calls that were refused.
	if o.metricsAddr != "" {
		panicsCounter() // it is there, and 0, before the first panic
		both(metricsInterceptors(o.tracing, o.metaTags))
	}
	grpcOnly(muxlogging.UnaryServerInterceptor(interceptorLogger(), o.loggingOpts...),
		muxlogging.StreamServerInterceptor(interceptorLogger(), o.loggingOpts...))
	// Inside metrics and logging, so both record how the call ended for its
	// caller, and outside everything that gives a call another context.
	both(callerInterceptors())
	// Around all that can refuse a call and around the custom interceptors, and
	// inside metrics and logging, so both have the calls that panicked there.
	recoverPanics(both)
	// Authentication and authorization come before validation: a caller that is
	// not allowed to make the call must not learn whether its request was valid.
	if o.authFunction != nil {
		grpcOnly(authInterceptors(o.authenticate, o.noAuth))
	}
	if o.authzPolicy != "" {
		muxlogging.RegisterAuditLogger(o.logger)
		interceptor, err := authz.NewStatic(o.authzPolicy)
		if err != nil {
			log.Action("authzPolicy").Fatal("failed to create interceptor: %v", err)
		}
		both(interceptor.UnaryInterceptor, interceptor.StreamInterceptor)
	}
	// Validation: protovalidate rules (buf.validate annotations, the
	// successor of protoc-gen-validate) and, for code generated by
	// protoc-gen-validate, the generated Validate() methods.
	both(pvinterceptor.UnaryServerInterceptor(protovalidate.GlobalValidator),
		pvinterceptor.StreamServerInterceptor(protovalidate.GlobalValidator))
	both(validator.UnaryServerInterceptor(validator.WithFailFast()),
		validator.StreamServerInterceptor(validator.WithFailFast()))
	if o.limiter != nil {
		// gRPC only: HTTP traffic is limited by the routerlimit HTTP middleware
		// (routerlimit.NewHandler). Running both on an HTTP bridge would count
		// each Connect call twice under the same key.
		grpcOnly(routerlimit.UnaryServerInterceptor(o.limiter), routerlimit.StreamServerInterceptor(o.limiter))
	}
	if limiter != nil {
		// Rules keyed by subject, after authentication and inside metrics and
		// logging, which therefore record the RESOURCE_EXHAUSTED status.
		grpcOnly(rateLimitInterceptors(o, limiter, ratelimit.PostAuth))
	}
	if limits := o.streamLimits(); limits != nil {
		// gRPC only: a connect interceptor and serveStream do it on the HTTP
		// port. Inside metrics and logging for the reason given below.
		c.grpcStream = append(c.grpcStream, limitStreamInterceptor(limits))
	}
	if o.drain != nil {
		// gRPC only: on the HTTP port the request context carries the signal
		// (http.Server.BaseContext) and connect-go streams are drained by a
		// connect interceptor. Inside metrics and logging, so both record the
		// status a drained stream ends with.
		grpcOnly(drainUnaryInterceptor(o.drain), drainStreamInterceptor(o.drain, o.drainStreams))
	}
	if t := o.methodTimeouts(); t != nil {
		// Unary chains only: streams are never given a deadline (WithTimeouts).
		c.grpcUnary = append(c.grpcUnary, timeoutUnaryInterceptor(t))
		c.httpUnary = append(c.httpUnary, timeoutUnaryInterceptor(t))
	}
	c.grpcUnary = append(c.grpcUnary, o.grpcUnaryServerInterceptors...)
	c.httpUnary = append(c.httpUnary, o.grpcUnaryServerInterceptors...)
	c.grpcStream = append(c.grpcStream, o.grpcStreamServerInterceptors...)
	c.httpStream = append(c.httpStream, o.grpcStreamServerInterceptors...)

	// Next to the handler: the custom interceptors get INTERNAL from one that
	// panics, like any other error.
	recoverPanics(both)
	return c
}

// panicked returns what a call ends with in which something panicked with p. It
// counts the panic and puts it on the line that the log has of the call, with its
// place. Whoever recovers one calls this, wherever that is.
func (o *options) panicked(ctx context.Context, p any) error {
	caller.Panicked(ctx)
	if o.metricsAddr != "" {
		panicsCounter().Inc()
	}
	value, message := fmt.Sprint(p), "internal error"
	if o.panicDetails {
		message = value
	}
	fields := map[string]any{"panic": value, "stack": stacktrace.PanicSite()}
	if !logline.Inject(ctx, fields) {
		// The log has no line of this call: the decider does not want one, or the
		// panic was outside of the access log.
		fields["code"], fields["error"] = int(codes.Internal), message
		if method, ok := grpc.Method(ctx); ok {
			fields["action"] = method
		}
		log.With(fields).Error("call panicked")
	}
	return status.Error(codes.Internal, message)
}

// rescue is [options.panicked] for what runs outside of the interceptor chains.
// It has to be deferred itself, or it recovers nothing.
func (o *options) rescue(ctx context.Context, err *error) {
	if noRecovery {
		return
	}
	if p := recover(); p != nil {
		*err = o.panicked(ctx, p)
	}
}

// rescueHTTP is around all that the HTTP port serves, as the first recovery
// interceptor is on the gRPC port. What gets here has panicked outside of the
// middleware of mux: a handler of [Server.HandleWebSocket], a middleware of
// [WithPreHTTPMiddleWares], a probe. Nothing can answer for those, so net/http
// breaks the answer off. It would do so by itself, but with a line at INFO.
func (o *options) rescueHTTP(next http.Handler) http.Handler {
	if noRecovery {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if err, ok := p.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				// The path is to this what the method is to an RPC.
				ctx := grpc.NewContextWithServerTransportStream(r.Context(), &transportStream{method: r.URL.Path})
				_ = o.panicked(ctx, p)
			}
			panic(http.ErrAbortHandler)
		}()
		next.ServeHTTP(w, r)
	})
}

// callerInterceptors give a call whose caller no longer waits the end that this
// is for the caller (see package caller).
func callerInterceptors() (grpc.UnaryServerInterceptor, grpc.StreamServerInterceptor) {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			ctx = caller.NewContext(ctx)
			resp, err := handler(ctx, req)
			return resp, caller.Outcome(ctx, err)
		}, func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			ctx := caller.NewContext(ss.Context())
			return caller.Outcome(ctx, handler(srv, &contextStream{ServerStream: ss, ctx: ctx}))
		}
}

// Prometheus collectors are process-wide: create and register them once, so
// a process (or a test binary) can build more than one Server.
var (
	panicsCounter = sync.OnceValue(func() prometheus.Counter {
		return promauto.With(prometheus.DefaultRegisterer).NewCounter(prometheus.CounterOpts{
			Name: "grpc_req_panics_recovered_total",
			Help: "Total number of requests, gRPC and HTTP, recovered from internal panic.",
		})
	})
	serverMetrics = sync.OnceValue(func() *grpcprom.ServerMetrics {
		m := grpcprom.NewServerMetrics(
			grpcprom.WithServerHandlingTimeHistogram(
				grpcprom.WithHistogramBuckets([]float64{
					0.001, 0.01, 0.1,
					0.3, 0.6, 1, 3, 6, 9, 20, 30, 60, 90, 120,
				}),
			),
		)
		prometheus.DefaultRegisterer.MustRegister(m)
		return m
	})
)

func metricsInterceptors(tracing bool, logMeta []string) (grpc.UnaryServerInterceptor, grpc.StreamServerInterceptor) {
	srvMetrics := serverMetrics()
	samplerFromContext := func(ctx context.Context) prometheus.Labels {
		metaData := metadata.ExtractIncoming(ctx)
		var traceID string
		if tracing {
			if span := trace.SpanContextFromContext(ctx); span.IsSampled() {
				traceID = span.TraceID().String()
			}
		}
		// Bounded: the metadata is caller-supplied and an oversized exemplar panics.
		return exemplarLabels(traceID, logMeta, metaData.Get)
	}
	return srvMetrics.UnaryServerInterceptor(grpcprom.WithExemplarFromContext(samplerFromContext)),
		srvMetrics.StreamServerInterceptor(grpcprom.WithExemplarFromContext(samplerFromContext))
}

// authenticate runs the AuthFunc and puts who makes the call on its log line, as
// the HTTP middleware does.
func (o *options) authenticate(ctx context.Context) (context.Context, error) {
	authCtx, err := o.authFunction(ctx)
	if err != nil {
		return nil, err
	}
	log.Inject(ctx, mux.AuthFields(authCtx))
	return authCtx, nil
}

func authInterceptors(grpcAuthFunction auth.AuthFunc, noAuth func(fullMethod string) bool) (grpc.UnaryServerInterceptor,
	grpc.StreamServerInterceptor,
) {
	allButHealthZ := func(_ context.Context, callMeta interceptors.CallMeta) bool {
		return callMeta.Service != healthpb.Health_ServiceDesc.ServiceName && !noAuth(callMeta.FullMethod())
	}
	return selector.UnaryServerInterceptor(auth.UnaryServerInterceptor(grpcAuthFunction),
			selector.MatchFunc(allButHealthZ)),
		selector.StreamServerInterceptor(auth.StreamServerInterceptor(grpcAuthFunction),
			selector.MatchFunc(allButHealthZ))
}

// This code is simple enough to be copied and not imported.
func interceptorLogger() logging.Logger {
	return logging.LoggerFunc(func(ctx context.Context, lvl logging.Level, msg string, fields ...any) {
		logTags := map[string]any{}
		for i := 0; i < len(fields); i += 2 {
			logTags[fields[i].(string)] = fields[i+1]
		}
		logger := log.Extract(ctx).With(logTags)
		switch lvl {
		case logging.LevelDebug:
			logger.Debug(msg)
		case logging.LevelInfo:
			logger.Info(msg)
		case logging.LevelWarn:
			logger.Warn(msg)
		case logging.LevelError:
			logger.Error(msg)
		default:
			panic(fmt.Sprintf("unknown level %v", lvl))
		}
	})
}
