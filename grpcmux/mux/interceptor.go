package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/ti/common-go/grpcmux/internal/caller"
	"github.com/ti/common-go/grpcmux/internal/logline"
	"github.com/ti/common-go/grpcmux/internal/unreadable"
	muxlogging "github.com/ti/common-go/grpcmux/logging"
	"github.com/ti/common-go/tools/stacktrace"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/metadata"

	"github.com/ti/common-go/tools/ip"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/api/httpbody"
	grpcMetadata "google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"google.golang.org/grpc/codes"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/log"
)

// noLogPath are the paths that go to their handler as they are: not logged, not
// authenticated, not limited.
var noLogPath = map[string]bool{
	"/healthz":                           true,
	"/favicon.ico":                       true,
	"/readyz":                            true,
	pbhealth.Health_Check_FullMethodName: true,
}

func defaultInterceptor(opts *options) func(http.Handler) http.Handler {
	corsHandler := newCORSHandler(&opts.cors)
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if corsHandler != nil {
				if corsHandler(w, r) {
					return
				}
			}
			if opts.methodOverride {
				overrideMethod(r)
			}
			logMethod := r.Method
			if r.Method == http.MethodHead {
				// HEAD is GET without a body (RFC 9110): route, authenticate
				// and run it as the GET it mirrors, so it answers with that
				// GET's status and headers: 200 for a page, the auth error
				// for a protected route, whatever an unrouted GET answers for
				// an unrouted path. The copy leaves the server's own request
				// a HEAD, so net/http sends no body. Handlers that must tell
				// the two apart use IsHead.
				r = r.WithContext(context.WithValue(r.Context(), headKey{}, true))
				r.Method = http.MethodGet
			}
			// OPTIONS comes here when CORS is disabled, and the handler answers
			// it: a preflight has no credentials (see CORSConfig.Disabled). Every
			// other method is authenticated, TRACE and CONNECT like the rest: a
			// handler that does not look at the method, a file server or a
			// reverse proxy, serves them as it serves a GET.
			if r.Method == http.MethodOptions || noLogPath[r.URL.Path] {
				h.ServeHTTP(w, r)
				return
			}
			// A route that serves an RPC under another path (REST) is
			// resolved once, here: authentication exemptions and the log's
			// action follow the RPC, not the path it happens to be bound to.
			var rpcMethod string
			if opts.routeResolver != nil {
				r, rpcMethod = opts.routeResolver(r)
			}
			r = caller.NewRequest(r)
			logger := log.Default(false)
			var (
				start  = time.Now()
				writer = &responseWriter{} // of the handler, once it runs
				end    answer
				rpc    codes.Code // see LogStatus
			)
			// failed records what the access log shows of an error of the
			// middleware itself.
			failed := func(err error) error {
				err = caller.Outcome(r.Context(), err)
				st := convertErrorToStatus(err)
				rpc = st.Code()
				logger.Inject(map[string]any{"code": int(rpc), "error": st.Message()})
				return err
			}
			// reject answers a request the middleware itself refuses (in
			// practice: authentication).
			reject := func(err error) {
				end = answerOf(r, opts.writeError(w, r, failed(err)))
			}
			defer func() {
				took := float64(time.Since(start).Microseconds()) / 1000
				breakOff := false
				if opts.recovery {
					switch p := recover(); {
					case p == nil:
					case isAbort(p):
						breakOff, end = true, writer.end
						logger.Inject(map[string]any{"error": http.ErrAbortHandler.Error()})
					case writer.begun:
						// An error behind a part of an answer would be taken for
						// the rest of it.
						breakOff, end = true, answer{writer.end.status, logging.LevelError}
						_ = failed(opts.panicked(r, logger, p))
					default:
						reject(opts.panicked(r, logger, p))
					}
				}
				logRequest(logger, end, rpc, logMethod, took)
				if breakOff {
					panic(http.ErrAbortHandler) // net/http cuts the connection, and says nothing
				}
			}()
			var err error
			ctx := context.WithValue(log.NewContextWithLogger(r.Context(), logger), rpcCodeKey{}, &rpc)
			ctx = unreadable.NewContext(logline.NewContext(ctx))
			queryHeaderAdapter(r, opts.queryAccessToken)
			if opts.httpAuthFunc != nil {
				ctx, err = opts.httpAuthFunc(ctx, r)
				if err != nil {
					reject(err)
					return
				}
			}
			ctx = medataCtx(ctx, r)
			// Inject request-derived log fields (action/ip/peer/protocol/request_id)
			// BEFORE auth so that auth rejections (401/403) still produce a full
			// log line. Auth-derived fields (user_id/client_id/...) are added after
			// a successful auth by injectAuthInfo below.
			ctx = injectRequestInfo(ctx, r, logger, rpcMethod, opts.clientIPOf(r))
			if opts.preAuth != nil {
				if st := opts.preAuth(w, r.WithContext(ctx)); st != 0 {
					end = answerOf(r, st)
					return
				}
			}
			if opts.authFunc != nil && !opts.noAuth(r.URL.Path) && (rpcMethod == "" || !opts.noAuth(rpcMethod)) {
				if opts.deferAuth != nil && opts.deferAuth(r) {
					// The credentials are not in this request (WithDeferredAuth):
					// its handler authenticates the call.
					ctx = context.WithValue(ctx, authDeferredKey{}, true)
				} else {
					ctx, err = opts.authFunc(ctx)
					if err != nil {
						reject(err)
						return
					}
				}
			}
			ctx = injectAuthInfo(ctx, logger)
			writer = &responseWriter{
				W:            w,
				R:            r,
				BodyReWriter: opts.bodyReWriter,
				RequestID:    r.Header.Get(requestIDHeader),
			}
			h.ServeHTTP(writer, r.WithContext(ctx))
			end = writer.end
		})
	}
}

// defaultAllowHeaders are the request headers a cross-origin browser client
// may send: the library's own, plus what Connect, gRPC-Web and their
// compression negotiation use (the set connectrpc.com/cors recommends:
// X-Grpc-Web and X-User-Agent are sent by every gRPC-Web client).
var defaultAllowHeaders = "Authorization, Content-Type, Accept, " +
	"X-Project-Id, X-Device-Id, X-Request-Id, X-Request-Timestamp, " +
	"Connect-Protocol-Version, Connect-Timeout-Ms, Connect-Accept-Encoding, Connect-Content-Encoding, " +
	"Grpc-Timeout, Grpc-Accept-Encoding, Grpc-Encoding, X-Grpc-Web, X-User-Agent, " +
	"Accept-Encoding, Content-Encoding"

// defaultExposeHeaders are the response headers browser JavaScript may read.
// Without Grpc-Status, Grpc-Message and Grpc-Status-Details-Bin a gRPC-Web
// client cannot see the status of a trailers-only (error) response; the
// encoding headers let a client decompress Connect and gRPC-Web bodies.
var defaultExposeHeaders = "Grpc-Status, Grpc-Message, Grpc-Status-Details-Bin, " +
	"Grpc-Encoding, Connect-Content-Encoding, Content-Encoding, X-Request-Id"

// newCORSHandler builds a CORS handler function from the given config.
// Returns nil when CORS is disabled.
func newCORSHandler(cfg *CORSConfig) func(http.ResponseWriter, *http.Request) bool {
	if cfg.Disabled {
		return nil
	}

	// Pre-compute the allowed-origins lookup set.
	allowAll := len(cfg.AllowedOrigins) == 0 // empty treated as allow-all
	allowedSet := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, o := range cfg.AllowedOrigins {
		if o == "*" {
			allowAll = true
		} else {
			allowedSet[strings.ToLower(o)] = true
		}
	}

	// Pre-compute the Allow-Headers value.
	allowHeaders := defaultAllowHeaders
	if len(cfg.AllowedHeaders) > 0 {
		allowHeaders = allowHeaders + ", " + strings.Join(cfg.AllowedHeaders, ", ")
	}

	// Pre-compute the Expose-Headers value.
	exposeHeaders := defaultExposeHeaders
	if len(cfg.ExposeHeaders) > 0 {
		exposeHeaders = exposeHeaders + ", " + strings.Join(cfg.ExposeHeaders, ", ")
	}

	return func(w http.ResponseWriter, r *http.Request) bool {
		if filepath.Ext(r.URL.Path) == "" {
			w.Header().Set("Cache-Control", "no-cache, no-store, max-age=0, must-revalidate")
		}

		origin := r.Header.Get("Origin")
		if origin != "" {
			if uri, err := url.Parse(origin); err == nil {
				if uri.Host != r.Host {
					originLower := strings.ToLower(origin)
					if allowAll || allowedSet[originLower] {
						w.Header().Set("Access-Control-Allow-Credentials", "true")
						w.Header().Set("Access-Control-Allow-Origin", origin)
						w.Header().Set("Access-Control-Allow-Methods", "POST, GET, PUT, DELETE, PATCH, OPTIONS")
						w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
						w.Header().Set("Access-Control-Expose-Headers", exposeHeaders)
						w.Header().Set("Vary", "Origin, Accept-Encoding")
						w.Header().Set("Access-Control-Max-Age", "86400")
					}
				}
			}
		}

		// A preflight is answered here. HEAD is not: it is served as the
		// GET it mirrors (see defaultInterceptor), not with a blanket 200.
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return true
		}
		return false
	}
}

type headKey struct{}

// IsHead reports whether the request was sent as HEAD. The middleware hands
// a HEAD to the handlers as a GET (the response body is discarded by
// net/http), so r.Method does not tell.
func IsHead(r *http.Request) bool {
	head, _ := r.Context().Value(headKey{}).(bool)
	return head || r.Method == http.MethodHead
}

// overridableMethods are the methods X-HTTP-Method-Override may select.
var overridableMethods = map[string]bool{
	http.MethodGet:    true,
	http.MethodPut:    true,
	http.MethodPatch:  true,
	http.MethodDelete: true,
}

// overrideMethod applies X-HTTP-Method-Override, the convention for clients
// that can only send POST. It is honored on POST requests only, and only for
// GET, PUT, PATCH and DELETE: a GET (which a cross-site page can trigger with
// a plain link or image) must never be turned into a write.
func overrideMethod(r *http.Request) {
	if r.Method != http.MethodPost {
		return
	}
	if m := strings.ToUpper(r.Header.Get("X-HTTP-Method-Override")); overridableMethods[m] {
		r.Method = m
	}
}

func queryHeaderAdapter(r *http.Request, accessToken bool) {
	query := r.URL.Query()
	if auth := r.Header.Get("Authorization"); auth == "" && accessToken {
		if accessToken := query.Get("access_token"); accessToken != "" {
			r.Header.Set("Authorization", "Bearer "+accessToken)
		}
	}
	if captchaToken := query.Get("captcha_token"); captchaToken != "" {
		r.Header.Set("x-captcha-token", captchaToken)
	} else {
		for _, c := range r.Cookies() {
			if c.Name == "captcha_token" {
				r.Header.Set("x-captcha-token", c.Value)
			}
		}
	}
}

// rpcAction reduces an HTTP request path to its first two segments so it can be
// used as a low-cardinality "action" log field, matching the "/{Service}/{Method}"
// shape the gRPC/ConnectRPC reporter already emits.
//
// A ConnectRPC/gRPC path IS "/pkg.Service/Method" (exactly two segments), so it
// is returned unchanged. A hand-mounted HTTP route shaped as
// "/pkg.Service/Method/{id}/…" collapses to "/pkg.Service/Method", dropping the
// high-cardinality trailing parameters (project ids, task ids, file paths) that
// would otherwise explode the distinct-action count in logs and any downstream
// aggregation. Paths with fewer than two segments are returned as-is.
func rpcAction(path string) string {
	if path == "" {
		return path
	}
	// Find the slash that ends the second segment: skip the leading slash, then
	// the first segment, then look for the next slash.
	first := strings.IndexByte(path[1:], '/')
	if first < 0 {
		return path // only one segment, e.g. "/healthz"
	}
	second := strings.IndexByte(path[1+first+1:], '/')
	if second < 0 {
		return path // exactly two segments, e.g. "/pkg.Service/Method"
	}
	return path[:1+first+1+second]
}

// injectRequestInfo injects request-derived log fields (action/ip/peer/protocol/
// request_id) into the request-scoped logger and incoming metadata. It runs
// BEFORE authentication so that even auth-rejected requests (401) emit a complete
// log line. Handlers can add more fields later via log.Inject(ctx, ...).
//
// action is the request path reduced to its first two segments (rpcAction), so a
// hand-mounted HTTP route with dynamic trailing parameters logs the same
// low-cardinality "/{Service}/{Method}" shape the gRPC reporter emits.
//
// ip is the client address the server worked out (WithClientIP): the peer
// unless it is a trusted proxy. It replaces any "ip" the caller sent as a
// header, and no X-Forwarded-For value is read or written here.
//
// rpcMethod is the full method of a request the route resolver matched (a REST
// route); it is then the action, so a call logs the same action on every
// protocol and path variables never reach it.
func injectRequestInfo(ctx context.Context, r *http.Request, logger log.Logger, rpcMethod, clientIP string,
) context.Context {
	action := rpcMethod
	if action == "" {
		action = rpcAction(r.URL.Path)
	}
	logData := map[string]any{
		"action":   action,
		"ip":       clientIP,
		"protocol": r.Proto,
		"peer":     r.RemoteAddr,
	}
	requestID := r.Header.Get(requestIDHeader)
	if requestID == "" {
		requestID = uuid.New().String()
		r.Header.Set(requestIDHeader, requestID)
	}
	logData[requestIDTag] = requestID
	logger.Inject(logData)
	logger.Inject(TraceFields(ctx))
	md := metadata.ExtractIncoming(ctx)
	for k, v := range logData {
		md.Set(k, v.(string))
	}
	return ip.NewContextWithClientIP(md.ToIncoming(ctx), clientIP)
}

// TraceFields returns the log fields that correlate a log line with its
// OpenTelemetry trace: trace_id and span_id of the span in ctx. It returns
// nil when there is no valid span context (tracing off, or no tracer provider
// installed), so nothing empty is ever logged.
func TraceFields(ctx context.Context) map[string]any {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return nil
	}
	return map[string]any{
		"trace_id": sc.TraceID().String(),
		"span_id":  sc.SpanID().String(),
	}
}

// AuthFields returns the log fields that say who makes a call: project_id,
// client_id, device_id, user_id and organization_id of the [AuthInfo] in ctx.
// An empty one is left out, so nothing empty is ever logged.
func AuthFields(ctx context.Context) map[string]any {
	authInfo, ok := AuthInfoFromContext(ctx)
	if !ok {
		return nil
	}
	logData := map[string]any{}
	if id := authInfo.GetProjectID(); id != "" {
		logData["project_id"] = id
	}
	if id := authInfo.GetClientID(); id != "" {
		logData["client_id"] = id
	}
	if id := authInfo.GetDeviceID(); id != "" {
		logData["device_id"] = id
	}
	if id := authInfo.GetUserID(); id != "" {
		logData["user_id"] = id
	}
	if id := authInfo.GetOrganizationID(); id != "" {
		logData["organization_id"] = id
	}
	return logData
}

// injectAuthInfo adds AuthFields to the request-scoped logger and to the
// incoming metadata once authentication has succeeded. Request-derived fields
// are already added by injectRequestInfo.
func injectAuthInfo(ctx context.Context, logger log.Logger) context.Context {
	logData := AuthFields(ctx)
	if len(logData) == 0 {
		return ctx
	}
	logger.Inject(logData)
	md := metadata.ExtractIncoming(ctx)
	for k, v := range logData {
		md.Set(k, v.(string))
	}
	return md.ToIncoming(ctx)
}

// isAbort reports whether a handler has panicked to break off its answer. That is
// how net/http has it do so, and no fault: a proxy does it that has lost the
// server behind it in the middle of an answer.
func isAbort(p any) bool {
	err, ok := p.(error)
	return ok && errors.Is(err, http.ErrAbortHandler)
}

// panicked puts what has been recovered into the log, and where it happened, has
// it counted, and returns the error for the client.
func (o *options) panicked(r *http.Request, l log.Logger, p any) error {
	caller.Panicked(r.Context())
	if o.countPanic != nil {
		o.countPanic()
	}
	l.Inject(map[string]any{"panic": fmt.Sprint(p), "stack": stacktrace.PanicSite()})
	if o.panicDetails {
		return status.Errorf(codes.Internal, "panic %v", p)
	}
	return status.Error(codes.Internal, "internal error")
}

// answer is what the access log says of an answer. The zero value is a handler
// that wrote no status: 200.
type answer struct {
	status int
	level  logging.Level
}

// answerOf returns how the log puts it that r is answered with a status. For a
// caller that no longer waits it is the caller's doing (see package caller).
func answerOf(r *http.Request, status int) answer {
	status, theirs := caller.HTTPStatus(r.Context(), status)
	level := logging.LevelInfo
	switch {
	case theirs && status == caller.StatusGone:
	case theirs, status == http.StatusNotImplemented:
		level = logging.LevelWarn
	case status >= http.StatusInternalServerError:
		level = logging.LevelError
	case status >= http.StatusBadRequest:
		level = logging.LevelWarn
	}
	return answer{status, level}
}

type rpcCodeKey struct{}

// LogStatus puts how the RPC of a request ended on its access log line: the code
// and the message of st, if it is not OK. The handler of an RPC calls it once,
// before it has written the end of the answer. The gateway, REST and Connect
// handlers of this module do.
//
// What a parser quotes of a request that it cannot read is left out.
//
// The HTTP status of a stream says how its answer began, so a line with one that
// is no error has the level of a gRPC call with that code.
func LogStatus(ctx context.Context, st *status.Status) {
	st = status.Convert(caller.Outcome(ctx, st.Err()))
	if st.Code() == codes.OK {
		return
	}
	logline.Inject(ctx, map[string]any{"code": int(st.Code()), "error": unreadable.Message(ctx, st)})
	if rpc, ok := ctx.Value(rpcCodeKey{}).(*codes.Code); ok {
		*rpc = st.Code()
	}
}

// logRequest writes the access log line of a call that took so many milliseconds.
// That is in no other line: what the call has started may log on with l.
func logRequest(l log.Logger, end answer, rpc codes.Code, msg string, took float64) {
	if end.status == 0 {
		end.status = http.StatusOK
	}
	if end.status < http.StatusBadRequest && end.status != codeToStatus(rpc) {
		end.level = muxlogging.CodeToLevel(rpc)
	}
	logger := l.With(map[string]any{
		"status":   end.status,
		"duration": took,
	})
	switch end.level {
	case logging.LevelInfo:
		logger.Info(msg)
	case logging.LevelWarn:
		logger.Warn(msg)
	case logging.LevelError:
		logger.Error(msg)
	default:
		logger.Debug(msg)
	}
}

func medaGetter(opts *options) func(ctx context.Context, r *http.Request) grpcMetadata.MD {
	return func(ctx context.Context, r *http.Request) grpcMetadata.MD {
		data := grpcMetadata.MD(metadata.ExtractIncoming(ctx))
		captchaToken := r.URL.Query().Get("captcha_token")
		if captchaToken != "" {
			data.Set("x-captcha-token", captchaToken)
		}
		if opts.noLog {
			return data
		}
		logData := map[string]any{}
		if method, ok := runtime.RPCMethod(ctx); ok {
			logData["method"] = method
		}
		if opts.logBody {
			if r.Method == http.MethodPost || r.Method == http.MethodPatch {
				body := &loggedBody{ReadCloser: r.Body}
				r.Body, logData[requestTag] = body, body
			} else if r.URL.RawQuery != "" {
				logData[requestTag] = r.URL.RawQuery
			}
		}
		log.Inject(ctx, logData)
		return data
	}
}

// logBodyLimit is how much of a request body is copied into the access log.
const logBodyLimit = 1024000

// loggedBody is the body of a request that keeps the beginning of what is read of
// it, at most logBodyLimit bytes, and is that as the field of a log line. Logging
// must never change the request: nothing is read ahead of the handler, for whoever
// sends a stream may wait for an answer before the next message.
type loggedBody struct {
	io.ReadCloser

	mu   sync.Mutex // what the call has started may log while the handler reads
	kept []byte
}

func (b *loggedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kept = append(b.kept, p[:min(n, logBodyLimit-len(b.kept))]...)
	return n, err
}

// LogValue implements [slog.LogValuer] with what was read by now. An empty group
// is no field.
func (b *loggedBody) LogValue() slog.Value {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.kept) == 0 {
		return slog.GroupValue()
	}
	return slog.StringValue(string(b.kept))
}

func forwardResponser(opts *options) func(ctx context.Context, w http.ResponseWriter, message proto.Message) error {
	return func(ctx context.Context, w http.ResponseWriter, message proto.Message) error {
		if !opts.noLog && opts.logBody && message != nil { // a stream comes here before it has one
			bodyData, _ := protojson.Marshal(message)
			if len(bodyData) > 2048 {
				bodyData = bodyData[:2048]
			}
			log.Inject(ctx, map[string]any{
				"response": string(bodyData),
			})
		}
		if body, ok := message.(*httpbody.HttpBody); ok {
			if body.ContentType == typeLocation {
				location := string(body.Data)
				w.Header().Set(typeLocation, location)
				body.ContentType = "text/html; charset=utf-8"
				w.Header().Set("Content-Type", body.ContentType)
				w.WriteHeader(http.StatusFound)
				body.Data = []byte("<a href=\"" + htmlReplacer.Replace(location) + "\">Found</a>.\n")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
				w.Header().Set("Expires", time.Now().Add(time.Hour).Format(time.RFC1123))
			}
		}
		return nil
	}
}

type authDeferredKey struct{}

// AuthDeferred reports whether the middleware left the authentication of the
// request to its handler (see [WithDeferredAuth]).
func AuthDeferred(ctx context.Context) bool {
	deferred, _ := ctx.Value(authDeferredKey{}).(bool)
	return deferred
}

// IncomingMetadataContext returns ctx with the incoming gRPC metadata the
// middleware derives from request headers: the headers gRPC forwards and
// every "x-" header, plus the host. An AuthFunc reads its credentials there.
func IncomingMetadataContext(ctx context.Context, header http.Header, host string) context.Context {
	return medataCtx(ctx, &http.Request{Header: header, Host: host})
}

func medataCtx(ctx context.Context, r *http.Request) context.Context {
	md := make(metadata.MD)
	for k, v := range r.Header {
		key := strings.ToLower(k)
		if len(v) > 0 && isPermanentMetaKey(key) || strings.HasPrefix(key, "x-") {
			md[key] = v
		}
	}
	const hostMD = "host"
	if _, ok := md[hostMD]; !ok {
		md[hostMD] = []string{r.Host}
	}
	return md.ToIncoming(ctx)
}
