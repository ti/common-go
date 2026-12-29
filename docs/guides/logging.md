# Logging

`github.com/ti/common-go/log` writes one JSON object per line to stdout (Go's `log/slog` JSON handler), so log pipelines (Loki, ELK, CloudWatch) can index fields without parsing.

```json
{"time":"2026-11-05T10:00:00.123+08:00","level":"INFO","msg":"POST","action":"/example.user.v1.UserService/CreateUser","request_id":"3f2b...","ip":"10.0.0.7","protocol":"HTTP/2.0","status":200,"duration":12.408,"user_id":"u-1"}
```

| Field | Meaning |
|---|---|
| `time`, `level`, `msg` | Standard slog fields (`DEBUG`, `INFO`, `WARN`, `ERROR`) |
| `action` | What happened: for requests the RPC `/pkg.Service/Method` (HTTP paths are cut to their first two segments to keep cardinality low); for your own logs, inside a request too, the name you pass to `Action` |
| `request_id` | `x-request-id` from the request, or generated; propagated as gRPC metadata |
| `ip`, `peer`, `protocol`, `status`, `method` | Added to access logs. `peer` is the connection's remote address; `ip` is the client address: the peer, or what a peer listed in `rateLimit.trustedProxies` says in `X-Forwarded-For` ([rate-limiting.md](rate-limiting.md#client-ip)). A caller cannot set either with a header. `status` is the HTTP status the client received (an auth rejection logs `401` or `403`); it is `499`, at INFO, when the client had gone before it was answered ([server.md](server.md#a-caller-that-has-gone)) |
| `duration` | How long the call took, in milliseconds, on both ports. Authentication is in it; of a stream it is the time that it lived |
| `code`, `error` | How a call failed: the gRPC code as a number, and the message. A call that succeeded has neither. See below for [streams and handlers of your own](#the-end-of-a-call), and for [what the message leaves out](#a-request-that-cannot-be-read) |
| `panic`, `stack` | The call panicked: with what, and in which line of code ([server.md](server.md#panics)) |
| `trace_id`, `span_id` | The OpenTelemetry server span of the request, when the server runs with tracing ([tracing.md](tracing.md)); on the access log line and on everything logged through `log.Extract(ctx)` |
| `project_id`, `client_id`, `user_id`, `device_id`, `organization_id` | From the `mux.AuthInfo` your auth function stored, on both ports and for a call over WebSocket. An empty one is left out. A route that authenticates its requests itself (`gs.HandleWebSocket`) gets them with `mux.AuthFields(ctx)` |
| `request`, `response` | Bodies, when `logBody` is enabled ([below](#bodies)) |

## The end of a call

The level of an access log line follows from how the call ended. On the gRPC port that is the code: ERROR for `UNKNOWN` and `INTERNAL`, WARN for `DEADLINE_EXCEEDED`, `UNAVAILABLE`, `DATA_LOSS` and `UNIMPLEMENTED`, INFO for the others. On the HTTP port it is the status: ERROR from 500, WARN from 400 and for 501, INFO below.

The HTTP status of a stream says how its answer began, not how it ended: `200`, or `101` over WebSocket, also when the stream fails. The line of such a call has the `code`, and the level that the code has on the gRPC port. This holds for Connect, gRPC-Web and gRPC on the HTTP port, and for a REST stream that fails after its first message.

A handler that is mounted with `gs.Handle` and answers calls in a protocol of its own (connect-go v1, for example) puts the end of a call on the line with `mux.LogStatus(ctx, st)`, where `ctx` is the context of the request.

### A request that cannot be read

A parser quotes what it cannot read: `unmarshal message: proto: (line 1:8): invalid value for int32 field day: "12 May"`. The caller gets that with the answer. The log does not: it would be a part of the request, which is on the line only with `logBody`. In its place `error` has `unreadable`, and where in the request that is, if the parser says so: `unmarshal message: unreadable (line 1:8)`.

This holds for all that the library reads on the HTTP port, and for a protobuf message in JSON that a handler or generated gateway code reads. One case is left: generated gateway code words the error itself when a value in the path or in the query does not fit its field, and the value is on the line. [`WithREST`](rest.md) serves such a route without generated code.

## Bodies

With `logBody` ([configuration.md](configuration.md)) the line of a call on the gRPC port has its messages as JSON, at most 2 KiB of each. A client that is opened with `log=true&logBody=true` ([grpc-client.md](grpc-client.md)) writes them too.

Of a stream the line has the last message of each direction, however many there were, and the line of a [REST](rest.md) stream the last response. A client stream and a server stream also have a line when they begin, `started call`; at a server the first request is on it.

What a field called `password` holds is not there: a text is `*`, anything else is left out. That is so at any depth of a message, in an `Any` as well, and for a key of a map or of a `google.protobuf.Struct`. `WithLoggingOptions` takes names of your own, and can leave out all fields of type `bytes`:

```go
grpcmux.WithLoggingOptions(
	logging.WithBodyMaskField("password", "access_token"),
	logging.WithDecider(func(ctx context.Context, call interceptors.CallMeta) *logging.Decision {
		d := logging.DefaultLoggingBodyDecider(ctx, call)
		d.ClearData = true // no bytes
		return d
	}),
)
```

`logging` is `github.com/ti/common-go/grpcmux/logging` here, and `interceptors` is `github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors`.

**The HTTP port masks nothing.** With `logBody` its line has the body of a request as it came, as far as the handler has read it, at most 1,024,000 bytes. Leave `logBody` off where passwords or tokens come in over HTTP.

## API

```go
log.Action("SyncUsers").Info("synced") // message only
log.Action("SyncUsers").Info("synced %d users", n) // printf-style when arguments are given
log.With(map[string]any{"action": "SyncUsers", "count": n}).Warn("slow sync")

// Request-scoped logger: carries request_id, user_id, ... of the current request.
log.Extract(ctx).Action("CreateUser").Info("created")
log.Inject(ctx, map[string]any{"user_id": id}) // add fields to the request's access log line, or change them

ctx = log.NewContext(ctx, map[string]any{"job": "nightly"}) // for work outside requests
log.SetLevel("info") // debug (default), info, warn, error; set from config Log.Level
```

A field is on a line once. Where a request has it and the line names it again, with `Action` or `With`, the line has its own value, so all lines of a request are found by `request_id`.

The message argument is a format string only when extra arguments are passed; key/value pairs are not supported, use `With` for fields. `Fatal` writes the line at error level with the logger's fields and `"fatal":true`, then exits with status 1.

Levels: `log.SetLevel(name)` never panics. An empty name changes nothing; an unknown name changes nothing and is reported as an error log line. Names are case-insensitive, surrounding whitespace is ignored, and `warning` means `warn`. `log.TrySetLevel(name) error` returns that error instead, `log.ParseLevel` parses a name, `log.Level()` reads the current level.

`log.SetOutput(w)` sends all output of this package (and of `slog`'s default logger) to `w` instead of stdout. It is safe to call while other goroutines log; tests use it to assert on log lines.

Inside a request, prefer `log.Inject` for facts about the request (they appear once, on the access log line) and `log.Extract(ctx)` for separate events. An interceptor or a middleware that gives the handler another logger (`log.NewContext`) takes what the handler injects off that line. How the call ended, and a panic, stay on it.

Goroutines that a request has started may use both, beside the request and after it. Their lines have what was injected until then; `status` and `duration` are on the access log line only. For work that outlives its request see [background-work.md](background-work.md).

## Other languages

Services in other languages should log the same shape so dashboards work across a system. A Python example using `python-json-logger` is in [examples/logging/python/json_logging.py](../../examples/logging/python/json_logging.py).
