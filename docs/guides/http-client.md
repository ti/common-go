# HTTP client (`dependencies/http`)

`*dephttp.HTTP` is an HTTP client configured from a URI, with JSON/proto encoding, pooling, retries, proxies, access logs, metrics and tracing.

```go
import dephttp "github.com/ti/common-go/dependencies/http"

users, err := dephttp.New(ctx, "http://users.svc:8080/api?timeout=3s&try=2&log=true")

var out struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
err = users.Request(ctx, http.MethodGet, "/v1/users/42", nil, nil, &out)
```

As a dependency field: `Users *dephttp.HTTP` with `users: http://users.svc:8080?timeout=3s` ([dependencies.md](dependencies.md)).

## `Request(ctx, method, path, header, reqData, respDataPtr)`

- **URL**: a `path` starting with `/` is appended to `scheme://host` of the client URI; a full URL (`https://...`) is used as is; any other path is appended to the client URI including its path.
- **Request body** (`reqData`): `[]byte` and `string` are sent as is; a `proto.Message` is encoded with protojson (proto names; `emitUnpopulated=true` to include zero values); anything else is JSON-encoded with `encoding/json` and `Content-Type: application/json` is set.
- **Response** (`respDataPtr`): `*string` or `*[]byte` receive the raw body; a `proto.Message` is decoded with protojson (unknown fields ignored); anything else is decoded with `encoding/json` (field names matched case-insensitively, as usual for third-party JSON). `nil` discards the body.
- **Status**: a non-2xx response returns `status.Error(codes.Code(httpStatus), ...)`, so `status.Code(err)` is the HTTP status number.
- **An answer that cannot be decoded** is an error with its length, status, content type and the place, and without its content: errors end up in logs. `errors.AsType` finds the error of the decoder. `logBody=true` shows the body.

`Download(ctx, url, w)` streams a GET response into a writer. `Client()` returns the underlying `*http.Client`, which does not retry ([below](#retries-for-an-httpclient-of-your-own)).

## URI parameters

| Parameter | Default | Meaning |
|---|---|---|
| `timeout=5s` | `10s` | Timeout of one attempt, with its answer. The context is the limit for all of them |
| `try=N` | `0` | Retry `Request` and `Download` up to N times, at most 10 |
| `backoff=100ms` | `100ms` | Base retry delay, at least 1ms; doubles per attempt with jitter, capped at max(2s, backoff) |
| `retryNonIdempotent=true` | off | Also retry POST/PATCH after the request may have reached the server |
| `proxy=http://host:port` | environment (`HTTPS_PROXY`, ...) | Proxy for this client |
| `maxIdlePerHost=N` | `64` | Idle connections kept per host |
| `idleTimeout=90s` | `90s` | How long idle connections are kept |
| `h2c=true` | off | HTTP/2 without TLS (prior knowledge) for `http://` URLs |
| `tracing=true` | off | OpenTelemetry client spans, [without credentials](tracing.md#query-strings) |
| `log=true`, `logBody=true` | off | Access log, with bodies (truncated to 2 KiB) |
| `metrics=false` | on | Prometheus `http_client_handled_total` and `http_client_handling_seconds` (labels: scheme, host, path without query and fragment, status; a whole address has its password masked). The path label has at most 200 values per client; the paths after them count as `other`, so ids in a path do not make a series each |
| `emitUnpopulated=true` | off | Include zero values in proto request bodies |
| `bufSize=N` | 96 KiB | `Download` buffer size |
| `maxResponse=N` | no limit | The most bytes `Request` reads of an answer ([below](#large-answers)). Not a number, or negative: `New` fails |

## Retries

A retry happens when attempts remain and:

- no connection came about (dial, TLS handshake, proxy): always, because the request was never sent;
- another transport error, or a `502`, `503` or `504` response: only if the request is safe to repeat, meaning the method is idempotent (GET, HEAD, OPTIONS, TRACE, PUT, DELETE), or the request has an `Idempotency-Key` header, or `retryNonIdempotent=true`.

Before a retry the client waits: the backoff, or the `Retry-After` of the answer (seconds or a date) when that is longer. It does not wait in vain. When the context would end first, or `Retry-After` is longer than `timeout` or than 30s, the answer that is there is the result, at once. The end of the context ends the wait.

A timeout of the client or of the context is not retried. The body of an answer that is dropped is closed; the transport reads what is left of a short one, so that the connection is used again.

### Retries for an `http.Client` of your own

`dephttp.Retry(next, tries, backoff)` is the same for any `http.RoundTripper`, for an SDK that takes an `*http.Client` for example:

```go
client := &http.Client{
	Timeout:   10 * time.Second, // for all attempts together
	Transport: dephttp.Retry(http.DefaultTransport, 2, 0), // up to 2 retries, backoff 100ms
}
```

- `Timeout` of the `http.Client` spans all attempts and the waits between them; with `try=N` it is the time of one attempt. Leave room for a second one.
- A request with a body is sent again only if it has a `GetBody`, which `http.NewRequest` sets for a `bytes.Reader`, a `bytes.Buffer` and a `strings.Reader`. Any other body can be read once: such a request is repeated only when it was not sent.
- Use one of the two. A client with `try=N` on a transport with `Retry` multiplies the attempts.

## Large answers

`Request` keeps the whole answer in memory. `maxResponse=1048576` (or `dephttp.WithMaxResponse(1 << 20)`) sets the most bytes it reads. An answer with more is an error, its rest is not read, and the value for the answer stays as it was:

```go
err := users.Request(ctx, http.MethodGet, "/v1/users", nil, nil, &out)
if errors.Is(err, dephttp.ErrResponseTooLarge) {
	// ask for a smaller page, or use Download
}
```

The bytes are counted after decompression. The limit holds for answers with an error status too: `status.Code(err)` is that status as well. Such an answer is not retried because of its size. `Download` streams and has no limit: give it a writer that ends where you want it to.

Set it for every server that is not your own, a few times the largest answer you expect. While it is decoded an answer takes several times its size, and calls at the same time add up.

## Connection pooling and proxies

Each client owns a private transport tuned for service-to-service traffic (`http.DefaultTransport` keeps only 2 idle connections per host). Settings never leak into other clients.

`dephttp.WithProxy(ctx, "http://proxy:3128")` routes a single request through a proxy. The client keeps one pooled transport per proxy URL, so repeated requests reuse connections; `Close` releases them. Use it for a small, fixed set of proxies (each distinct proxy URL gets its own pool).

`dephttp.WithHTTPClient(c)` supplies your own `*http.Client`. It is copied, never modified; `proxy=` requires its transport to be an `*http.Transport` (or nil).

## Custom resolvers

`dephttp.RegisterResolver("consul", func(ctx context.Context, host string) (string, error) {...})` lets URIs like `consul://users/api` resolve an address per request.
