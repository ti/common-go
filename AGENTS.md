# common-go

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

`github.com/ti/common-go` is a Go **library** (no `main` of its own) for building proto-first microservices: a single server that serves gRPC, grpc-gateway REST, ConnectRPC and plain HTTP, plus URI-driven dependency injection for databases, Redis, Kafka, HTTP and gRPC clients. Requires **Go 1.27** (generic methods, `encoding/json/v2`, stdlib `uuid`, `math/rand/v2`; see `docs/upgrades/go-1.27.md`). User docs live in `docs/guides/`; runnable samples in `examples/`.

## Commands

```bash
go build ./...
go vet ./...
go test -race ./...
go test ./grpcmux -run TestConnectConformance -v   # single test
golangci-lint run ./...                            # config: .golangci.yml (v2.16.0 pinned in CI)
go fix -diff ./...                                 # must be empty (modernizers)
(cd examples && go build ./... && go test ./...)   # examples are a separate module
```

- `go.mod` pins `toolchain go1.27.5`; `go.sum` is tracked.
- CI (`.github/workflows/ci.yml`): tidy, build, vet, race tests, lint, `go fix -diff`, govulncheck, examples, and a check that rejects non-English (CJK) text.
- `examples/` is its own module (`replace github.com/ti/common-go => ../`), so its dependencies (protovalidate generated code, connect-go, ...) don't leak into consumers. Its proto code is generated with buf and committed.
- The only proto in the library is `grpcmux/mux/error.proto` (generated `error.pb.go` committed).
- Commits follow Conventional Commits with a scope, e.g. `feat(grpcmux): ...`, `fix(graceful): ...`.

## Language

Everything in the repository is written in English: code, identifiers, comments, log and error messages, tests, documentation, configuration samples and commit messages, whatever language the request or the conversation is in. CI's `english-only` job rejects CJK text in code and docs.

## Architecture

### Startup flow used by consumers
`config.Init(ctx, uri, &cfg, dependencies.WithNewFns(...))` (also inits dependency structs) → `grpcmux.NewServer(grpcmux.WithConfig(&cfg.Apis))` → register services → `gs.Start()` (blocks until shutdown).

- **`config`** binds a file/folder URI into a struct via `github.com/ti/objectbind` (live reload). Empty URI → `CONFIG_PATH` → `-c` flag (default `configs/config.yaml`). A `Log.Level` field calls `log.SetLevel`. Top-level struct fields whose first field embeds `dependencies.Dependency` are initialized with `dependencies.Init` (or `InitMulti` when the second field is a struct).
- **`dependencies`** matches struct field names (case-insensitive) to URI keys. Resolution: (1) the pointer type has `Init(ctx, *url.URL|string) error`; (2) a `WithNewFns` constructor (`pb.NewXxxClient` → gRPC conn via `grpcmux.NewClientConnWithURI`, or `func(ctx, *url.URL|string) (T, error)`). Types with `Close(ctx) error` are registered with `graceful.AddCloser`. Required unless `required:"false"`. Fields init concurrently via `async.Future.Go`.
- **Scheme registries:** `database.DB` dispatches on scheme to implementations registered in `init()` (`mysql`/`postgres` in `dependencies/sql`, `sqlite` in `dependencies/sql/sqlite`, `mongodb` in `dependencies/mongo`, `mock` in `dependencies/database/mock`); `broker` likewise (`kafka`). Adapters must be blank-imported. `dependencies/oidc` (`oidc://` auth URI, `*oidc.Provider` implements `Init`) supplies `Provider.AuthFunc()` for `grpcmux.WithAuthFunc`; its `testdata/*.json` cases are a cross-language contract (the scaffold project's Python/Rust backends use the same cases), so error texts change only together with them. New `database.Database` backends must implement the whole interface and pass `dependencies/database/dbtest`, which is also where shared behaviour is defined (for example the counter contract, `testCounters`): change a backend's behaviour there first, then in every backend.
- **SQL dialects:** `dependencies/sql` is one implementation for three dialects, switched on `SQL.scheme`; statements are written in the MySQL form (backticks, `?`) and rewritten for PostgreSQL. The SQLite dialect (`sqlite.go`) is in the package but its driver (`modernc.org/sqlite`, pure Go) is linked only by `dependencies/sql/sqlite`, so MySQL/PostgreSQL consumers do not carry it; code in `dependencies/sql` and `adapters/sqlite` must not import the driver (errors are classified through a `Code() int` interface). SQLite stores times as UTC text and slices/structs as JSON text. `schema.go` (`CreateTableSQL`, `EnsureTable`) derives tables from structs for the three dialects; its column types must stay the ones the adapter reads and writes (README "Column types"), and `GenerateScheme`/`TransformScheme` are deprecated. `migrate` locks with `pg_advisory_lock` / `GET_LOCK` / one `BEGIN IMMEDIATE` transaction per run.

### grpcmux (the server)
- `buildInterceptors` (`server_opts.go`) builds the gRPC chains (auth, authz, protovalidate, PGV `Validate()`, metrics, logging, rate limit, drain hook, custom, recovery; auth before validation so an unauthenticated caller learns nothing about its request) and `httpUnary`/`httpStream` (same minus auth, logging and rate limiting, which HTTP middleware does; running the limiter twice would double-count Connect calls), which the HTTP bridges run for unary calls and streams. `WithoutHTTPInterceptors()` disables the latter.
- **REST** (`rest.go`, `rest_stream.go`, opt-in `WithREST`): routes are built from `google.api.http` annotations in the descriptors when a service is registered (`registerGRPC`), matched by a private grpc-gateway `runtime.ServeMux` (`restRouter`) that the HTTP middleware calls once per request through `mux.WithRouteResolver` (so auth exemptions, rate-limit rules and the log action use the RPC's full method), and dispatched by `restOrGateway` through `invokeUnary` / the stream chain. Generated gateway routes on `ServeMux()` still work.
- **Rate limiting** (`ratelimit.go`, `tools/ratelimit`, opt-in `WithRateLimit`): GCRA token buckets, in memory or in Redis (`redis.RateLimiter()`). IP-keyed rules run before auth, subject-keyed rules after it: as gRPC interceptors on the gRPC port, as `mux.WithPreAuth` plus a middleware on the HTTP port, never both, and not for the in-memory connection. `writeRPCError` answers in the client's wire format. `timeout.go` adds unary-only deadlines (`WithTimeouts`). `tools/routerlimit` is the older, independent limiter.
- **Request bodies** (`bodylimit.go`, `bodyflight.go`): the handlers of RPCs enforce the limit of their method themselves (`bodyLimits.of`, `receiveBody`; connect-go through `connecthttp.WithConditionalOptions`). What is about more than one body is the middleware `limitBodies`, after auth and the subject rate limit, and so is the limit of a route that is no RPC and of a form the gateway mux reads before it has a handler (`formBody`). It replaces `r.Body` by a reader that takes a place in a `bodyRoom` before it reads on; the place ends with the first byte of the answer (`answerWriter`), but for a method that answers with a stream. An error of that reader must be understood by every handler behind it (`bodyError`), and it must not come with the last bytes of a message, where connect-go ignores it. Whether a body is one message or many follows from the handler, not from the `Content-Type` alone (`isEnveloped`): a caller chooses the header.
- **HTTP bridges** (`bridge.go`): `RegisterConnectService` (`connect.go`, Connect unary protocol incl. gzip, timeouts, GET for NO_SIDE_EFFECTS, error details) and `WithAutoHTTP` routes dispatch through `grpc.MethodDesc.Handler` with a fake `ServerTransportStream` and peer. `gs.ConnectServer()` is a connect-go v2 `connect.Server` mounted with `connecthttp`; its interceptors run the unary chain and convert gRPC status errors to `*connect.Error` (v2 only sends `*connect.Error` messages).
- **Connect over WebSocket** (`connect_websocket.go`, opt-in `WithConnectWebSocket`): client and bidi streams of the connect-go server accept a WebSocket upgrade. The credentials arrive in the first WebSocket message, so for handshakes that `httpServerMux` routes to a mounted Connect procedure (`wsProcedures`) the middleware skips the AuthFunc (`mux.WithDeferredAuth`) and `deferredAuthInterceptor`, the first interceptor of the connect server, runs it. Nothing else may be deferred: a deferred request that no interceptor authenticates is served unauthenticated.
- **The end of a call whose caller no longer waits** (`internal/caller`): one rule for the answer, the metrics and the log. The HTTP middleware and `callerInterceptors` (inside metrics and logging) put the caller into the context: the context of the transport and the deadline the caller has sent. Never judge by a context that the server has derived: the drain, `WithTimeouts` and handlers cancel those. The access log asks when an answer is sent, not when the request ends, and a handler that panicked is noted (`options.panicked`), because a panic stays an ERROR.
- `RegisterService`/`registerGRPC` register on both the gRPC server and `bufServer` (in-memory; `Conn()`).
- **HTTP layering (`httpHandler`)**: custom `Handle` routes in `httpServerMux` with the gateway mux as fallback, wrapped once by `mux.Middleware`, then WebSocket dispatch, then `otelhttp`. Stdlib-only HTTP/2 (`http.Protocols`, `http.HTTP2Config`), h2c by default. Read/Write timeouts are deliberately 0 so streaming isn't cut off. Don't add them.
- **`grpcmux/mux/interceptor.go`**: request log fields are injected **before** auth so 401s log completely; `action` is cut to two path segments (`rpcAction`).
- Health: `/healthz` = liveness (always 200), `/readyz` and gRPC health = readiness (NOT_SERVING before serving, during drain, or when a checker fails). An unregistered service name is NOT_FOUND / SERVICE_UNKNOWN.
- **Streams on the HTTP port** (`connect_stream.go`): `connectStreamInterceptor` presents a connect-go stream to the gRPC stream chain as a `grpc.ServerStream` and hands the handler a connect stream backed by it; `RegisterConnectStreams` runs generated gRPC stream handlers on `ConnectServer()` (also how `WithReflection` reaches the HTTP port).
- **Drain** (`drain.go`): after `PRE_STOP`, `Close` closes the `Draining` signal (in every HTTP request context via `http.Server.BaseContext`, in gRPC contexts via an interceptor, and `graceful.Drain()` when started with `Start`). With `WithDrainStreams` the registered stream contexts are canceled with cause `ErrServerDraining` and end as UNAVAILABLE; a blocked gRPC `RecvMsg` runs in a goroutine, a blocked connect `Receive` is woken with a read deadline. The health `Watch` stream is always canceled.
- **Middleware rejections** (`mux/middleware.go` `writeError`): JSON body with the HTTP status; with `WithProtocolErrors`, Connect-stream / gRPC / gRPC-Web requests get connect-go's `ErrorWriter` format. Auth exemptions: `WithNoAuthPrefixes` (prefix) and `WithNoAuthMethods` (`mux.MatchPath`, exact or `/pkg.Service/*`).
- `Start()` → `graceful.Start` (signals registered first; shutdown on signal, `graceful.Close()`, ctx, or a server error). `Close`: NOT_SERVING → `PRE_STOP` → HTTP Shutdown ∥ GracefulStop → closers (LIFO, one `GRACEFUL_TIMEOUT` deadline). `PANIC_RECOVERY=false` disables recovery.
- Prometheus collectors are created once per process (`sync.OnceValue`), so `NewServer`/`NewClientConn` may be called repeatedly.

### background
`background` runs work that outlives a request: `Go` (finite task, grace period at shutdown), `Loop` (runs until drain, restarted with backoff), `Every` (periodic, optional `Locker` for one runner across replicas) and `Queue` (bounded in-process jobs with status/progress/`Watch`/cancel/retry; `Store` seam, in-memory by default, `storetest` conformance). Shutdown has two steps: `graceful.Draining()` closes (the grpcmux server calls `graceful.Drain()` after PRE_STOP, having called `DeferDrain()`; without a server `graceful.Start` closes it at the shutdown request) → no new jobs, watchers end with UNAVAILABLE; then the runner/queue closers (registered with `graceful.AddWorkCloser`: they always run after the server's closer and before the dependency closers, whenever the runner/queue was created) wait their grace period, cancel the rest (`interrupted`) and return when every goroutine has ended. Tests use `Standalone` instances and `testing/synctest`; `TestMain` fails on a non-empty goroutine leak profile.

### log
`log` wraps `slog` and writes JSON. Request-scoped logger in the context: `log.NewContext`, `log.Inject(ctx, fields)`, `log.Extract(ctx)`, `.Action(name)`. Messages are format strings only when args are given; use `With` for fields.

## Gotchas
- JSON: `encoding/json/v2` only for library-owned types with explicit tags (e.g. Connect error bodies, service config). Caller-owned types (dephttp request/response bodies, mqlru values, SQL params, Mongo page results, `mongo/codecs`) use `encoding/json` (v1): v2 is case-sensitive and encodes nil slices as `[]`, which silently breaks application structs and third-party APIs. `grpcmux/logging/audit.go` uses v1 `json.RawMessage` because a gRPC interface requires it.
- `async`: use `Future.Go(func(ctx) error)` for fan-out without results; `Future.Async[I, O]` takes exactly one input and returns one output. `async` is for fan-out inside one request; work that outlives the request goes through `background`, never a bare `go func()`.
- gRPC client TLS: only `secure=true`, `https://`, `grpcs://`. `dns://` is plaintext.
- HTTP JSON is snake_case by default; `WithUseCamelCase()` / `useCamelCase: true` switches it (`docs/guides/json-format.md`).
- MySQL URIs must be `mysql://user:pass@host:3306/db`; the driver-style `tcp(host:3306)` does not parse as a URL.
- SQLite URIs are `sqlite:///abs/path.db`, `sqlite:rel/path.db` or `sqlite::memory:`; `sqlite://rel/path.db` is refused (the first segment would be a host). SQLite tests need no server and always run.

## Maintenance cycle
Modernization runs quarterly following `docs/maintenance/playbook.md`. `scripts/modernize-scan.sh` is read-only: it writes a report to `docs/maintenance/scans/<date>.md` and also builds/vets/tests the reference consumer `~/Workspace/projects/platform/auth/backend` against this checkout through a temporary copy of auth's go.mod (`go -modfile` with a `replace`). Don't use `go.work` for this; it reports false `ambiguous import` errors. Each cycle's plan is `docs/maintenance/cycles/<YYYY>-Q<n>.md`. API-compatibility, deprecation and behavior-change rules are in playbook §2. Consumers upgrade by following `docs/upgrades/<cycle>.md`.
