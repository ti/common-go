# Request bodies

An RPC server reads a request message as a whole before the handler runs, so the size it accepts is memory that its callers can use. Three settings bound it on the HTTP port (Connect, gRPC-Web, REST, auto-HTTP, generated gateway routes):

```yaml
apis:
  maxRequestBodyBytes: 4194304        # one body of any method; this is the default
  bodyLimits:
    noAuthBytes: 16384                # of a method exempt from authentication; with inFlight at most freeBytes unless set
    rules:                            # of single methods
      - {match: /file.v1.FileService/Upload, bytes: 16777216, upload: true}
    inFlight:                         # of all calls together; off unless it is set
      receiving: {bytes: 67108864, perCaller: 16777216}
      handling: {bytes: 33554432, perCaller: 8388608}
      uploads: {bytes: 67108864, perCaller: 33554432}
```

In code: `grpcmux.WithMaxRequestBodyBytes(n)` and `grpcmux.WithBodyLimits(grpcmux.BodyLimitConfig{...})`, which has the same structure.

Authentication comes first: a call the server rejects is answered without its body having been read.

## One body

The limit of a method is that of the most specific rule that matches it, else `noAuthBytes` when it is set and the method is exempt from authentication (`WithNoAuthMethods`, `WithNoAuthPrefixes`), else `maxRequestBodyBytes`. `match` is a full method (`/pkg.Service/Method`) or a service (`/pkg.Service/*`), as for [rate limits and deadlines](rate-limiting.md); a REST route has the limit of its method. So has a route of generated gateway code (`RegisterXxxHandlerServer` and the like), unless a rule names its URL path. `/*` is everything the server serves, routes that are no RPC included. As a rule it also wins over `noAuthBytes`, so name the exempt methods beside it.

| Request | What the limit is for |
|---|---|
| Unary call, REST, auto-HTTP | The body. A gzip body has the limit packed and unpacked; it is unpacked while it arrives |
| Stream; every call over gRPC-Web or gRPC on the HTTP port; Connect over WebSocket | Each message, packed and unpacked. A stream as a whole has no limit |
| A route of generated gateway code | The body, as for a unary call. A larger one fails with HTTP `400`, which is what a generated handler answers when it cannot read a body. A client stream has no limit unless a rule names its URL path, and then it is one for the stream as a whole |
| A route that is no RPC (`gs.Handle`, `gs.HandleFunc`, `HandlePath` of the gateway mux) | The body as a whole, whatever its content type, when a rule names its URL path; without a rule there is no limit |
| A form posted to a route for `GET` | The form. grpc-gateway takes it for the query parameters, for clients whose URL would be too long, and reads it itself; a larger one fails with HTTP `400`. A handler that takes forms is a route as above |
| The gRPC port | Not affected: gRPC has its own limit, 4 MiB for a message. Change it with `WithGRPCServerOption(grpc.MaxRecvMsgSize(n))` |

Except where the table says otherwise, a larger request fails with `RESOURCE_EXHAUSTED` (HTTP `429`), and at once when it says its length. That is also the code of a rate limit, which passes with time, and this does not: a client tells them apart by the `google.rpc.ErrorInfo` detail, here with reason `REQUEST_BODY_TOO_LARGE`, domain `bodylimit` and metadata `limit` (bytes). connect-go handlers send it when `inFlight` is on, and the code with a message of their own otherwise. In a route that is no RPC, reading the body fails with `*http.MaxBytesError`.

## All bodies together

A limit for one body does not say how many there are at once. With `inFlight` a body takes a place of its size before it is read, and finds one or is refused:

| Key | Default | Meaning |
|---|---|---|
| `freeBytes` | 32 KiB | A body up to this size takes no place. Most calls are that small, and never wait for the large ones |
| `receiving` | required | The place of bodies on their way in |
| `handling` | not set | The place of bodies that have arrived, until their answers begin. Not set: they stay in `receiving` |
| `uploads` | not set | The place of the methods with `upload: true` in their rule, from the first byte until the answer begins. Not set: that place is in `receiving` |
| `wait` | `5s` | How long a call waits for a place; `0` not at all |
| `receiveTimeout` | `1m` | How long a body may take to arrive, a small one too; `0` or `none` any time. It ends with the body, so it does not limit a call or its response. In a stream of requests it is for each message from its first byte, not for the pause before one |

Each place has `bytes`, what all callers take together, and `perCaller`, what one of them takes (default: a quarter), so that nobody keeps the others out. The largest body a method accepts has to fit into `perCaller`; the server does not start otherwise.

**Why three places.** A message with many small fields or elements takes a multiple of its bytes once it is decoded, so the bytes that may be in `handling` are few, and a slow sender must not hold them. Files are the other way round: they are large and decode to about their size.

**Size of a place.** It is the length the request gives. A body that gives none, or is packed, takes the limit of its method, and so does a packed message of a stream unless it is too small for that. A place is taken as a whole: calls that each hold a part and wait for the rest would wait for each other. Give methods the limit they need rather than a generous one.

**The end of a place** is the first byte of the answer, not the end of the call: the handler is done with the request by then, and how long a client takes to read must not matter to the others. A route that writes first and goes on with the body it has read is counted until it writes.

**Streams.** Each message takes a place for itself. A client or bidirectional stream gives it back when it asks for the next message. A server stream may need its one request message to the end, and keeps the place until then. It can stay open for hours: give such a method a limit of at most `freeBytes`, or a few of them keep the others out.

**The caller** is the subject of the rate limiter (`WithRateLimitSubject`; by default the user ID, else the client ID, of the `mux.AuthInfo`), and without one the client IP, an IPv6 client by its /64. A route that is exempt from the server's authentication because it has its own names the caller before it reads the body:

```go
grpcmux.SetBodyLimitSubject(r.Context(), "u:"+userID)
```

**What the client sees.** `UNAVAILABLE` (HTTP `503`), which clients may retry, with a `google.rpc.RetryInfo` and a `google.rpc.ErrorInfo` with reason `REQUEST_BODY_NO_ROOM`, domain `bodylimit`; unary calls and REST have a `Retry-After` header too. A body that does not arrive in time fails with `DEADLINE_EXCEEDED`. The access log names the place that was full in `body_limit_room`.

**Not counted** are the messages on the gRPC port and over WebSocket, routes that are no RPC or of generated gateway code unless a rule names their URL path, and what `net/http` holds of a connection before the body is read (for HTTP/2 at most 1 MiB for each connection). Bodies up to `freeBytes` are bounded by the number of concurrent calls only. Answers are not counted either: a method that returns lists bounds them with its page size.

**Calls without authentication** take no place from the others as long as `noAuthBytes` is at most `freeBytes`, which it is with `inFlight` unless you set it. A method that is exempt because it authenticates by itself and takes more than that needs a rule.

### Choosing the numbers

1. Give every method the smallest limit that works: `maxRequestBodyBytes` for the usual ones, rules for the few large ones, `upload: true` for those that carry files.
2. Decide how much memory requests may use. `receiving.bytes` and `uploads.bytes` count about once, `handling.bytes` as often as your messages grow when they are decoded: about once for a message that is one string, tens of times for a list of many small elements. Measure it with the largest message your clients send.
3. `perCaller` is at least the largest body. Give each room at least `perCaller` plus its largest body: places are given in the order they are asked for, so a large body that waits also holds back smaller ones behind it that would fit, and with this much room one caller alone never makes the others wait. The default for `perCaller`, a quarter of the room, does so for bodies of up to three quarters of it.
