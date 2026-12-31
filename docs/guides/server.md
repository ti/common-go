# The server (`grpcmux`)

`grpcmux.NewServer(opts...)` builds one gRPC server and one HTTP server around the same service implementations.

| Port (default) | Option | Serves |
|---|---|---|
| `:8081` | `WithGrpcAddr` | Native gRPC (HTTP/2) and gRPC health |
| `:8080` | `WithHTTPAddr` | REST (grpc-gateway), ConnectRPC, auto-HTTP, custom handlers, WebSockets, `/healthz`, `/readyz`, `/debug/**` (off unless enabled, see [Debug handlers](#debug-handlers)) |
| `:9090` | `WithMetricsAddr` | Prometheus `/metrics` (OpenMetrics); an empty address disables it |

The HTTP port speaks HTTP/1.1 and HTTP/2. Without TLS it is h2c (cleartext HTTP/2, for running behind a TLS-terminating proxy such as Envoy Gateway); with `WithTLS(cert, key)` (or `tlsCertFile`/`tlsKeyFile`) it serves HTTPS with h2. HTTP/2 is configured with the standard library only (`http.Server.Protocols` and `http.HTTP2Config`).

## Registering services

| Call | Result |
|---|---|
| `pb.RegisterXxxServer(gs, impl)` | Native gRPC (and the in-memory connection, `gs.Conn()`) |
| `grpcmux.RegisterConnectService(gs, &pb.Xxx_ServiceDesc, impl)` | Native gRPC **plus** ConnectRPC at `/pkg.Service/Method` on the HTTP port ([connectrpc.md](connectrpc.md)) |
| `pb.RegisterXxxHandlerServer(ctx, gs.ServeMux(), impl)` | REST routes from `google.api.http` annotations (grpc-gateway, in-process) |
| `pb.RegisterXxxHandlerClient(ctx, gs.ServeMux(), pb.NewXxxClient(gs.Conn()))` | REST routes that go through the full gRPC interceptor chain via the in-memory connection |
| `grpcmux.WithREST()` (an option, not a call per service) | REST routes for every registered method that has a `google.api.http` annotation, without generated gateway code, through the HTTP bridges' interceptor chain; see [rest.md](rest.md) |
| `WithAutoHTTP()` + `pb.RegisterXxxServer(gs, impl)` | Also `POST /pkg.Service/Method` with a JSON body for every unary method |
| `grpcmux.RegisterConnectStreams(gs, &pb.Xxx_ServiceDesc, impl)` | The **streaming** methods of the service on the HTTP port (Connect, gRPC-Web, gRPC), from the gRPC stream handlers, no connect-go codegen ([connectrpc.md](connectrpc.md#streaming-without-connect-go-codegen)) |
| `pbconnect.RegisterXxxHandler(gs.ConnectServer(), impl)` | connect-go v2 generated handlers: Connect, gRPC-Web and gRPC on the HTTP port, including streaming |
| `grpcmux.RegisterConnectHandler(gs, pattern, h)` | Any `http.Handler` (for example connect-go v1 handlers), behind the HTTP middleware only |
| `gs.Handle(pattern, h)` / `gs.HandleFunc(method, path, h)` | Custom `net/http` handlers / gateway-style routes with path templates |
| `gs.HandleWebSocket(pattern, h)` | WebSocket upgrades (bypass the HTTP middleware; do your own auth) |

Call `RegisterConnectService` **or** `pb.RegisterXxxServer` for a service, not both (both register it on the gRPC server).

## Request flow on the HTTP port

```
otelhttp (WithTracing)
└─ WebSocket dispatch (HandleWebSocket routes)
   └─ pre-HTTP middlewares (WithPreHTTPMiddleWares)      e.g. cookie → Authorization header
      └─ default middleware                               CORS, X-HTTP-Method-Override,
         │                                                request ID (x-request-id), access log
         │                                                (with trace_id/span_id), panic recovery,
         │                                                headers → gRPC metadata, auth (WithAuthFunc,
         │                                                except WithNoAuthMethods / WithNoAuthPrefixes)
         └─ HTTP middlewares (WithHTTPMiddleWares)        run after auth
            └─ custom handlers (Handle), falling back to the grpc-gateway mux
```

Request headers starting with `x-` and standard headers (`authorization`, `cookie`, `user-agent`, ...) are copied into incoming gRPC metadata, so handlers read them the same way on every protocol. The request ID is taken from `x-request-id` or generated, and added to every log line.

A HEAD request is served as the GET it mirrors, without a body: it is routed, authenticated and logged, and answers with the GET's status and headers on gateway, REST and `gs.Handle` routes and on `/healthz` and `/readyz`. Handlers receive it with `r.Method == "GET"` (`mux.IsHead(r)` tells the difference; net/http discards the body). RPC paths have no HEAD form and answer `405` with `Allow`. Only CORS preflights (OPTIONS) are answered by the middleware itself.

Two conveniences of the default middleware can be turned off:

- `X-HTTP-Method-Override` lets a client that can only send POST select `GET`, `PUT`, `PATCH` or `DELETE`. It is honored on POST requests only (a GET is never turned into a write). The value is matched case-insensitively. `WithoutMethodOverride()` / `disableMethodOverride: true` ignores the header.
- `?access_token=` is accepted as the bearer token when a request has no `Authorization` header, for requests that cannot set headers (EventSource, `<img>`, downloads). URLs end up in proxy logs and browser history, so turn it off with `WithoutQueryAccessToken()` / `disableQueryAccessToken: true` when every client can send the header.

## Interceptors

Native gRPC requests run this unary/stream chain (outermost first):

1. Prometheus metrics (when metrics are enabled);
2. access logging (`WithLoggingOptions`), with `trace_id`/`span_id` when tracing is on. These two are the first, so they have the calls that a later step refuses as well. A call whose caller no longer waits gets its end inside them, so both have it ([below](#a-caller-that-has-gone));
3. auth (`WithAuthFunc`), skipped for gRPC health and the exemptions in `WithNoAuthMethods` / `WithNoAuthPrefixes`;
4. authz policy (`WithAuthzPolicy`, a gRPC authorization policy JSON), with audit logging;
5. validation: **protovalidate** (`buf.validate` rules) and generated `Validate()` methods from protoc-gen-validate; failures return `INVALID_ARGUMENT`. It runs after auth, so a caller without credentials gets `UNAUTHENTICATED` and does not learn whether its request was valid;
6. rate limiting (`WithRateLimit`: rules keyed by client IP run before step 1, rules keyed by subject here; see [rate-limiting.md](rate-limiting.md). The older `WithLimiter` runs here too), then server-side deadlines for unary calls (`WithTimeouts`);
7. the drain hook (see [Graceful shutdown](#graceful-shutdown));
8. your interceptors (`WithGRPCUnaryServerInterceptor`, `WithGRPCStreamServerInterceptors`);
9. panic recovery, next to the handler: your interceptors get `INTERNAL` from a handler that panics, like any other error. It is there twice more, for a panic in one of the other steps ([below](#panics)).

**The HTTP bridges run the same chain**: `RegisterConnectService`, `WithAutoHTTP` routes, `RegisterConnectStreams` and connect-go v2 handlers on `gs.ConnectServer()` all apply steps 1, 4, 5, 8 and 9, for unary calls **and for streams**: a stream called over Connect, gRPC-Web or gRPC on the HTTP port has every received message validated, is counted in the `grpc_server_*` metrics and passes your stream interceptors, which see a `grpc.ServerStream` with the incoming metadata, the peer and a working `SetHeader`/`SendHeader`/`SetTrailer`. What connect-go cannot offer is the gRPC transport itself: an interceptor that needs transport internals (the TLS `AuthInfo` of the gRPC port, `grpc.SetSendCompressor`) finds none. Auth, access logging and rate limiting are left to HTTP middleware there: the HTTP middleware already authenticates and logs every request, and HTTP traffic is rate-limited by `routerlimit.NewHandler(limiter)` in `WithHTTPMiddleWares` (pass the same `Limiter` as `WithLimiter`). Running the interceptor as well would count each Connect call twice under the same key. `WithRateLimit` needs none of that wiring: it installs its own middleware on the HTTP port and its own interceptors on the gRPC port. Opt out with `WithoutHTTPInterceptors()` (or `disableHTTPInterceptors: true`).

grpc-gateway's generated `RegisterXxxHandlerServer` calls the implementation directly and cannot run interceptors; use `RegisterXxxHandlerClient` with `gs.Conn()` when REST routes must go through the chain.

Handlers on the bridges can use `grpc.SetHeader`, `grpc.SetTrailer`, `grpc.Method` and `peer.FromContext` as on native gRPC (also in unary and streaming handlers registered on `gs.ConnectServer()`).

### Panics

A panic ends its call and nothing else, wherever it happens: in a handler, an interceptor of yours, the AuthFunc, a `Validate()` method, the store of the rate limits, the decider of the access log. gRPC recovers nothing itself, so on the gRPC port one that got through would end the process.

- **The caller** gets `INTERNAL` with the message `internal error`. What the code panicked with can be anything it knew, so that is only in the log. `WithPanicDetails()` / `panicDetails: true` puts it into the message too, for development.
- **The log** has it once, as an ERROR on the line of the call, whatever logger an interceptor has given the handler: `panic` is the value, and `stack` the line of code that panicked, also when the Go runtime raised it (a nil pointer, an index out of range). A call that has no line, because the decider does not want one or because it is one of the health service, gets one for this: `call panicked`.
- **The metrics** have it once in `grpc_req_panics_recovered_total`, and the call as `Internal` in `grpc_server_handled_total` when step 1 had begun with it.

For that the recovery interceptor stands in three places: around everything, inside steps 1 and 2 and around all that follows, and next to the handler. A panic meets the nearest one, and is an ordinary error for the others. The first is on the gRPC port only, the HTTP port has its middleware for it. Without a chain (`WithoutHTTPInterceptors()`) the bridges recover it themselves.

What is no RPC has no chain: a route of `gs.Handle` or `gs.HandleFunc`, an HTTP middleware, generated gateway code that calls the implementation directly. The HTTP middleware recovers a panic there. It answers 500, and the log and the counter have it as above. When the answer had begun, it is broken off: the connection is closed, or the stream of HTTP/2 reset, so the client sees that it has not all of it. `status` on the line is then the one that the answer had begun with.

A handler that wants just that panics with `http.ErrAbortHandler`; `httputil.ReverseProxy` does when it loses the server behind it. That is no fault: it is not counted, and its line has the level of an ordinary one, with `net/http: abort Handler` in `error`.

What the HTTP port serves outside of that middleware has nothing that would answer for it: a handler of `gs.HandleWebSocket`, a middleware of `WithPreHTTPMiddleWares`, the checks behind `/readyz`. A panic there breaks the answer off, too. It is counted, and the log has it on a line of its own, `call panicked`, with the path in `action`.

Nothing recovers a panic in a goroutine that a handler has started: start it with [`background.Go`](background-work.md#go-work-that-outlives-the-request). Nor on the gRPC port one in what gRPC does around the chain: writing the answer, and what `WithGRPCServerOption` adds, such as a stats handler. `PANIC_RECOVERY=false` turns recovery off altogether, to see the process end.

## Auth

`WithAuthFunc(func(ctx context.Context) (context.Context, error))` authenticates both gRPC and HTTP requests. Read credentials from incoming metadata (for example with `auth.AuthFromMD(ctx, "bearer")` from go-grpc-middleware), and return a context that carries the identity. If you store a `mux.AuthInfo` with `mux.NewAuthInfoContext`, its project/client/user/device/organization IDs are added to access logs, and handlers read it with `mux.AuthInfoFromContext`.

Two options exempt routes from auth, on both ports:

| Option | Matches | Use for |
|---|---|---|
| `WithNoAuthMethods("/pkg.Service/Method", "/pkg.Service/*")` (or `noAuthMethods:` in the config) | The exact gRPC full method or HTTP path; with a trailing `/*`, everything below that segment | Single RPC methods and whole services. **Use this one for RPCs.** |
| `WithNoAuthPrefixes("/v1/public/")` | Any path that starts with the string (`strings.HasPrefix`) | HTTP path trees. It does not know about segments: `/pkg.Service/Token` also exempts `/pkg.Service/TokenAdmin`, so do not use it for single methods |

Both lists apply together. `WithNoAuthMethods` adds to its list on every call; `WithNoAuthPrefixes` replaces its list. gRPC health, `/healthz` and `/readyz` are always exempt.

An HTTP path with dot segments is exempt only when it is on a list with them and without them. `/public/%2e%2e/admin` begins with `/public/` and means `/admin` to a file server, or to the server behind a reverse proxy, so it needs credentials.

Every HTTP method is authenticated but `OPTIONS` ([below](#cors)), `TRACE` and `CONNECT` too: a file server and a reverse proxy that are mounted with `gs.Handle` serve those like a `GET`.

On HTTP, `?access_token=` is accepted as a bearer token when there is no `Authorization` header (see above for turning that off).

An auth failure is logged with `code` and `error`, on the HTTP port also with the status the client received (`401` for `UNAUTHENTICATED`, `403` for `PERMISSION_DENIED`). One on the gRPC port is counted in `grpc_server_handled_total` too. The HTTP middleware refuses a request before the chain runs, so the metrics do not have it. What an AuthFunc adds with `log.Inject(ctx, ...)` is on the line of the call, on both ports.

## CORS

By default every origin is allowed, and allowed to send credentials: the answer names the origin of the request and has `Access-Control-Allow-Credentials: true`. That suits an API whose callers send a token in the `Authorization` header, which no other website has.

It does not suit a server that knows its callers by what the browser sends by itself: a cookie (one with `SameSite=None`, or any cookie when the page is on another host of the same site), HTTP basic auth, a client certificate, the network the user is in. The script of any website can call such a server for the user who has opened it, and read the answer. Name the origins there:

```yaml
apis:
  cors:
    allowedOrigins: ["https://app.example.com"]
```

A server with an AuthFunc and without a list writes one line at WARN when it starts, `CORS: any website can call this server ...`. If you want every origin, say so with `allowedOrigins: ["*"]`: the behaviour is the same and the line is gone.

With `CORSConfig{Disabled: true}`, for a gateway that handles CORS, `OPTIONS` is not answered by the middleware. The handler of the path gets it, **without the AuthFunc, without the rate limit and without a line in the access log**, because a preflight has no credentials and a 401 would keep every browser out. RPCs, REST and gateway routes do not run for it. A handler of `gs.Handle` that does not look at the method does: have it refuse `OPTIONS`, register it with a method (`gs.Handle("GET /files/", h)`), or have the gateway answer `OPTIONS` and pass none on.

## A caller that has gone

A client that closes its page, gives up or loses its connection cancels the call: the context of the handler ends, and what the handler was doing fails. Handlers make different things of that: the error of the context, `INTERNAL` because a query failed, a 500 from a plain route, a 502 from a proxy. The server does not take it for a failure:

| The caller | Code, also in `grpc_server_handled_total` | HTTP status | Log |
|---|---|---|---|
| has gone | `CANCELED` | 499 | INFO |
| has set a deadline (`grpc-timeout`, `Connect-Timeout-Ms`) that is over | `DEADLINE_EXCEEDED` | 504 | WARN |

This holds on both ports and for every protocol, whatever error the handler returned. The message of that error stays, in the answer and in the field `error` of the log. A route of `gs.Handle` writes its own answer, so there only the log changes. A stream that has begun, or one over Connect or gRPC on the HTTP port, is logged with the status 200 that its answer began with, and with the code ([logging.md](logging.md#the-end-of-a-call)). Over HTTP/1.1 the server sees that a client has gone only once the body of the request is read.

It is not applied to:

- a call that succeeded, and an answer that the client had before it left;
- a refusal (`UNAUTHENTICATED`, `PERMISSION_DENIED`, `RESOURCE_EXHAUSTED`; 401, 403, 429): hanging up must not keep it out of the log;
- a panic, which stays an ERROR;
- a handler that returns `CANCELED` for a reason of its own while its caller waits (WARN on the HTTP port), and a deadline of the server (`WithTimeouts`; ERROR on the HTTP port).

**A dependency that hangs until the callers give up is therefore no ERROR.** Give the calls a [deadline of the server](rate-limiting.md#server-side-deadlines) that is shorter than the patience of the callers, or alert on the rate of `grpc_server_handled_total{grpc_code="Canceled"}`. A call that the server cuts because `GRACEFUL_TIMEOUT` is over looks like one whose caller has gone; the shutdown then logs a warning.

## Errors

gRPC status errors are mapped to HTTP for REST and Connect. REST error bodies look like:

```json
{"error": "not_found", "error_code": 5, "error_description": "user 42 not found", "details": [...]}
```

(camelCase keys with `useCamelCase`). Connect uses the Connect error format ([connectrpc.md](connectrpc.md)).

Requests the HTTP middleware rejects itself (an auth failure, a recovered panic) get that JSON body with the HTTP status, whatever the client speaks. A Connect, gRPC or gRPC-Web client can only map the HTTP status back to a code: it loses the message and the details, and reads a 500 as `unknown`. `WithProtocolErrors()` / `protocolErrors: true` answers those clients in their own protocol instead, exactly as a handler error is delivered:

| The request | Its answer |
|---|---|
| `Content-Type: application/connect+*` (a Connect stream) | HTTP 200, the error in the end-of-stream envelope |
| `Content-Type: application/grpc*`, `application/grpc-web*` | HTTP 200, the error in the `grpc-status` trailers |
| A POST with the header `Connect-Protocol-Version`, a GET with `connect=v1` in the query (a unary call of a Connect client; generated clients send them) | The HTTP status of the code, the Connect error body |
| Any other: REST, plain HTTP, `curl` to a procedure | The JSON body and the HTTP status, as without the option |

Prefer standard codes with `google.rpc.ErrorInfo` details for machine-readable reasons. For legacy numeric codes, `mux.RegisterErrorCodes(pb.ErrorCode_name)` registers names for custom codes: codes 200-598 map to that HTTP status, codes starting with 2 (e.g. 2001) to 200, with 4 to 400, others to 500.

## Options reference

| Option | Default | Purpose |
|---|---|---|
| `WithConfig(*Config)` | | Apply a [`grpcmux.Config`](configuration.md#grpcmuxconfig) |
| `WithHTTPAddr`, `WithGrpcAddr`, `WithMetricsAddr` | `:8080`, `:8081`, `:9090` | Listen addresses |
| `WithTLS(cert, key)` | h2c | HTTPS on the HTTP port |
| `WithHTTPTimeouts(readHeader, idle)` | 10s, 5m | HTTP header and idle timeouts. There is no read/write timeout on purpose: it would cut streaming RPCs; use `WithTimeouts` and `WithStreamLimits` |
| `WithMaxConcurrentStreams(n)` | 1000 | HTTP/2 streams per connection on the HTTP port |
| `WithMaxRequestBodyBytes(n)` | 4 MiB | Largest request body of an RPC on the HTTP port, see [request-bodies.md](request-bodies.md) |
| `WithBodyLimits(BodyLimitConfig)` | none | Body limits per method, for methods without authentication, and for the bodies of all calls together, see [request-bodies.md](request-bodies.md) |
| `WithKeepalive(params, policy)` | `MaxConnectionAge` 1m; policy `MinTime` 10s, `PermitWithoutStream` | gRPC keepalive. Connections are recycled every minute so clients rebalance; `MaxConnectionAgeGrace` stays infinite, so in-flight streams are never cut |
| `WithoutKeepAliveParams()` | | Use gRPC's own keepalive defaults |
| `WithGRPCServerOption(opts...)` | | Extra `grpc.ServerOption`s (applied last) |
| `WithAuthFunc`, `WithNoAuthMethods`, `WithNoAuthPrefixes` | | Auth and exemptions, see above |
| `WithProtocolErrors()` | off | Middleware rejections in the client's RPC protocol, see [Errors](#errors) |
| `WithPanicDetails()` | off | The value of a panic in the error its caller gets, see [Interceptors](#interceptors) |
| `WithoutQueryAccessToken()`, `WithoutMethodOverride()` | both accepted | Ignore `?access_token=` / `X-HTTP-Method-Override` |
| `WithReflection()` | off | gRPC server reflection, see [Reflection](#reflection) |
| `WithDrainStreams(grace)` | off | End open streams when the server drains, see [Graceful shutdown](#graceful-shutdown) |
| `WithConnectWebSocket(cfg)` | off | Connect client and bidi streams over WebSocket, for browsers ([connectrpc.md](connectrpc.md#streams-from-the-browser-websocket)) |
| `WithDebugHandlers(bool)` | off | `/debug/**` on the HTTP port, see [Debug handlers](#debug-handlers) |
| `WithAuthzPolicy(json)` | | gRPC authorization policy |
| `WithREST()` | off | REST routes from `google.api.http` annotations, see [rest.md](rest.md) |
| `WithTypedErrorDetails()` | off; on with `WithREST` | `"@type"` on the `details` of JSON error bodies, see [rest.md](rest.md#errors) |
| `WithRateLimit(ratelimit.Config)`, `WithRateLimitStore(store)`, `WithRateLimitSubject(fn)` | off, in memory | Declarative rate limiting on every protocol, see [rate-limiting.md](rate-limiting.md) |
| `WithTimeouts(TimeoutConfig)` | none | Server-side deadlines for unary calls, see [rate-limiting.md](rate-limiting.md#server-side-deadlines) |
| `WithStreamLimits(StreamLimitConfig)` | none | A maximum age for streams, and an end for one whose client does not read, see [rate-limiting.md](rate-limiting.md#limits-for-streams) |
| `WithLimiter(*routerlimit.Limiter)` | | The older header-keyed limiter (with `routerlimit.NewHandler` for the HTTP port) |
| `WithGRPCUnaryServerInterceptor`, `WithGRPCStreamServerInterceptors` | | Your interceptors |
| `WithoutHTTPInterceptors()` | chain on | Do not run the chain on HTTP bridges |
| `WithPreHTTPMiddleWares`, `WithHTTPMiddleWares` | | HTTP middleware before / after the default middleware |
| `WithCORS(CORSConfig)` | allow all | CORS, see [above](#cors); `CORSConfig{Disabled: true}` when a proxy handles it |
| `WithUseCamelCase()` | snake_case | JSON naming ([json-format.md](json-format.md)) |
| `WithAutoHTTP()` | off | JSON POST route per unary method |
| `WithTracing()` | off | OpenTelemetry server spans on gRPC and HTTP (not for health probes) and `trace_id`/`span_id` on request logs; export them with [`tracing.Init`](tracing.md) |
| `WithMetaTags(tags)` | client_id, user_id, device_id, request_id | Metadata keys attached to metrics exemplars |
| `WithLoggingOptions(...)` | | Access-log decider / body logging for gRPC |
| `WithDisableClientPriority()` | | Serve HTTP/2 streams round-robin instead of by RFC 9218 priority |
| `SetDefaultOptions(opts...)` | | Change defaults for every later `NewServer` |

## Health

| Endpoint | Meaning | Use for |
|---|---|---|
| `GET /healthz` (HTTP port) | Always `200 SERVING` while the process serves HTTP | Liveness |
| `GET /readyz` (HTTP port) | gRPC health status: `503 NOT_SERVING` before the gRPC listener is up, during shutdown, or when a health checker fails | Readiness |
| `grpc.health.v1.Health/Check` (gRPC port) | Same status as `/readyz` | Readiness (Kubernetes `grpc` probe) |

`gs.AddHealthChecker(func(ctx context.Context) error)` adds checks (for example a database ping); any error reports NOT_SERVING. Don't use dependency checks for liveness.

gRPC health follows the [health checking protocol](https://github.com/grpc/grpc/blob/master/doc/health-checking.md): the empty service name is the server's overall status, every service registered on the server shares it, and a name that is not registered gets `NOT_FOUND` from `Check` and `SERVICE_UNKNOWN` from `Watch`. A Kubernetes `grpc` probe without `service:` asks for the empty name. A `Watch` stream ends (with `UNAVAILABLE`, after a final `NOT_SERVING`) when the server drains.

## Reflection

`WithReflection()` (or `reflection: true`) serves gRPC server reflection, `grpc.reflection.v1` and `v1alpha`, for every service registered on the gRPC server: on the gRPC port, and over gRPC, gRPC-Web and Connect on the HTTP port. Tools then need no proto files:

```bash
grpcurl -plaintext localhost:8081 list
grpcurl -plaintext localhost:8080 describe example.user.v1.UserService   # through the HTTP port (h2c)
buf curl --protocol grpc --http2-prior-knowledge --reflect -d '{}' http://localhost:8080/example.user.v1.UserService/ListUsers
```

It is off by default because it publishes the complete API schema. **Reflection is authenticated like any other method**: with `WithAuthFunc`, pass credentials (`grpcurl -H 'authorization: Bearer ...'`). To serve it without credentials, which is reasonable on an internal or development server, exempt it explicitly:

```go
grpcmux.WithNoAuthMethods(grpcmux.ReflectionMethods...)
```

Services that exist only as connect-go handlers on `gs.ConnectServer()` (never registered on the gRPC server) are not listed.

## Debug handlers

`GET /debug/**` on the HTTP port serves `http.DefaultServeMux`, which is where `net/http/pprof` and `expvar` register when a program imports them. Profiles and variables must not be public, so the route is **off unless you turn it on** with `WithDebugHandlers(true)` or `debugHandlers: true`. When it is on and an `AuthFunc` is configured, it is authenticated like every other route. Check that the AuthFunc really rejects strangers before enabling it: one that admits everyone, such as the AuthFunc of a nil `oidc.Provider` (guest mode), protects nothing. Without an AuthFunc, enable it only on a server that is reachable inside the cluster only.

## In-memory connection

`gs.Conn()` is a `*grpc.ClientConn` to this server's own services without a network hop, through the full gRPC chain (including auth). Use it for `RegisterXxxHandlerClient` or to call one service from another in the same process.

## Graceful shutdown

`gs.Run()` runs the gRPC, HTTP and metrics servers through `graceful.Run` and blocks. It returns an error when a server could not start or stopped unexpectedly (a port in use, a missing TLS file), and nil after a requested shutdown, so `main` can exit non-zero:

```go
if err := gs.Run(); err != nil {
	log.Action("Server").Fatal(err.Error()) // exit status 1
}
```

`gs.Start()` is the same without the result: after a failed start it logs the error and returns like after a signal, so a `main` that ends with it exits 0. Prefer `Run` (and `graceful.Run` for processes without a server).

Both return after a shutdown, which starts on the first of: SIGINT/SIGTERM, cancellation, `graceful.Close()`, or a server failing (for example, a port already in use). A second signal kills the process immediately.

Shutdown (`gs.Close`, then every other closer registered with `graceful.AddCloser`, newest first):

1. health switches to NOT_SERVING (`/readyz` and gRPC health), so readiness probes take the pod out of rotation;
2. wait `PRE_STOP` while load balancers notice; requests and streams are served as usual, also on connections that clients have kept. Over HTTP/1.1 an answer says `Connection: close` from now on, so a client sends its next request elsewhere; an HTTP/2 connection stays until step 4;
3. **draining begins**: the `Draining` signal fires and, with `WithDrainStreams`, open streams are ended (below);
4. HTTP `Shutdown` and gRPC `GracefulStop` run in parallel and wait for in-flight requests and streams, also for the ones over WebSocket (`WithConnectWebSocket`; a handler of `HandleWebSocket` ends its connections itself, from `gs.Draining()`);
5. the metrics and in-memory servers stop;
6. dependency closers run (database pools, gRPC client connections, ...).

`PRE_STOP`: unset, `0` or `0s` means no wait; a duration means that wait, capped at `5m`; an unparsable value means `1m`. All of shutdown shares one deadline, `GRACEFUL_TIMEOUT` (default `6m`); when it expires, remaining connections are closed forcibly.

### Long-lived streams and the drain

Unary calls in flight simply finish in step 4. A long-lived stream (a watch, server-sent events, a chat) does not end by itself: without help it holds step 4 until `GRACEFUL_TIMEOUT` and is then cut in the middle, and the client sees a broken connection instead of an end of stream. There are two ways to end streams when draining begins. They combine.

**`WithDrainStreams(grace)`** (or `drainStreams: true`, `drainStreamsGrace: 5s`) needs no handler changes. `grace` after draining begins (zero: at once) the context of every streaming call still open is canceled, with the cause `grpcmux.ErrServerDraining`, and a handler blocked in `Recv` is woken. A handler that returns because of it ends the call with `UNAVAILABLE "server is draining"`, delivered as a regular end of stream on every protocol: gRPC status trailers, the Connect end-of-stream envelope, the gRPC-Web trailer frame. Clients treat `UNAVAILABLE` as retryable and reconnect, to a pod that is still in rotation. It covers streams on the gRPC port, `gs.Conn()`, `RegisterConnectStreams` and connect-go handlers on `gs.ConnectServer()`, also over WebSocket. The server waits until the handlers have returned: a last message that a handler sends when its context has ended arrives, and the status after it. Unary calls are never canceled.

**`grpcmux.Draining(ctx)`** is the signal itself, for handlers that want to end their own way (a last message, status OK) and for everything that is not an RPC stream:

```go
func (s *Service) WatchNotes(req *pb.WatchNotesRequest, stream grpc.ServerStreamingServer[pb.WatchNotesResponse]) error {
	ctx := stream.Context()
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case <-grpcmux.Draining(ctx): // closed when this server begins to drain
			return nil                // a clean end, status OK; the client re-subscribes
		case ev := <-events:
			if err := stream.Send(ev); err != nil {
				return err
			}
		}
	}
}
```

`Draining(ctx)` works with the context of any gRPC handler and of any request on the HTTP port (Connect, REST, custom `Handle` routes); for a context that does not come from a grpcmux server it returns a nil channel, which never fires. Code without a request context (background loops, WebSocket handlers) uses `gs.Draining()`.

What a client observes, with `PRE_STOP=10s` and `WithDrainStreams(2*time.Second)`:

| Time after SIGTERM | Server | Unary call in flight | Open stream |
|---|---|---|---|
| 0s | `/readyz` 503, gRPC health NOT_SERVING; HTTP/1.1 answers end their connection | served | served; new streams still accepted |
| 10s (`PRE_STOP` over) | `Draining` fires; listeners close; HTTP/2 GOAWAY | completes normally | handlers that watch `Draining` end it (OK, or whatever they return) |
| 12s (grace over) | remaining stream contexts canceled | completes normally | ends with `UNAVAILABLE "server is draining"` |
| when the last call is done (HTTP/2 connections are closed up to a second later) | closers run, process exits | | |
| `GRACEFUL_TIMEOUT` | whatever is left is cut | cut | cut (a handler blocked in `Send` to a client that does not read; [`WithStreamLimits`](rate-limiting.md#limits-for-streams) ends it before) |

The gRPC health `Watch` stream is ended when draining begins in any case, so health-checking clients never hold a shutdown.

`graceful` also runs processes without a `grpcmux.Server` (workers, consumers). `gs.Start()` already calls `graceful.Start`, so use one or the other:

```go
graceful.AddCloser(worker.Stop)          // func(ctx context.Context) error
graceful.Start(ctx, worker.Run)          // func(ctx context.Context) error; blocks until shutdown
```

## Concurrency helper: `async`

```go
f := async.New(ctx)
for _, id := range ids {
	f.Go(func(ctx context.Context) error { return refresh(ctx, id) }) // no result
}
user := f.Async(loadUser, userID) // typed result, valid after Await
if err := f.Await(); err != nil { ... } // first error; ctx is canceled for the others
```
