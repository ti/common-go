# Changelog

All notable changes to this project are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

There are no version tags yet, so nothing is "released": consumers pin a commit. Each section therefore names the commits it covers (first and last, both included, in history order on `main`) and their commit dates; `git log --reverse <first>^..<last>` lists them. Sections are newest first. To upgrade, find the section that contains your pinned commit and read it and every section above it. An entry that changes behaviour for a consumer ends with what to do about it.

The four sections dated 2026-11 together are the 2026-Q4 modernization. Its upgrade guide is [docs/upgrades/2026-Q4.md](docs/upgrades/2026-Q4.md), with one note per area: [server-platform.md](docs/upgrades/server-platform.md), [rest-and-rate-limiting.md](docs/upgrades/rest-and-rate-limiting.md), [2026-Q4-storage.md](docs/upgrades/2026-Q4-storage.md) and [background-work.md](docs/upgrades/background-work.md). Numbers such as "B6" or "S8" below are row numbers in the note that is linked next to them.

| Section | Commits | Dates |
|---|---|---|
| [Variables in the URIs of dependencies](#variables-in-the-uris-of-dependencies-unreleased) | unreleased | 2026-12-31 |
| [Snowflake: every pod has a node](#snowflake-every-pod-has-a-node-unreleased) | unreleased | 2026-12-31 |
| [MongoDB: the different values of a field](#mongodb-the-different-values-of-a-field-unreleased) | unreleased | 2026-12-31 |
| [HTTP client: no ids in metrics and span names](#http-client-no-ids-in-metrics-and-span-names-unreleased) | unreleased | 2026-12-31 |
| [No credentials and no content in errors](#no-credentials-and-no-content-in-errors-unreleased) | unreleased | 2026-12-31 |
| [SQL: the pool, passwords and page tokens](#sql-the-pool-passwords-and-page-tokens-unreleased) | unreleased | 2026-12-31 |
| [Authentication of every path and method](#authentication-of-every-path-and-method-unreleased) | unreleased | 2026-12-31 |
| [Dependency refresh](#dependency-refresh-unreleased) | unreleased | 2026-12-31 |
| [A key set without a key](#a-key-set-without-a-key-unreleased) | unreleased | 2026-12-29 |
| [A field is on a line once](#a-field-is-on-a-line-once-unreleased) | unreleased | 2026-12-29 |
| [An option that did nothing](#an-option-that-did-nothing-unreleased) | unreleased | 2026-12-29 |
| [The messages of a stream in the log](#the-messages-of-a-stream-in-the-log-unreleased) | unreleased | 2026-12-29 |
| [A panic in a plain HTTP route](#a-panic-in-a-plain-http-route-unreleased) | unreleased | 2026-12-29 |
| [What logBody writes](#what-logbody-writes-unreleased) | unreleased | 2026-12-29 |
| [A panic ends its call, not the process](#a-panic-ends-its-call-not-the-process-unreleased) | unreleased | 2026-12-29 |
| [Sign-in while the issuer does not answer](#sign-in-while-the-issuer-does-not-answer-unreleased) | unreleased | 2026-12-29 |
| [MongoDB: no call waits for good](#mongodb-no-call-waits-for-good-unreleased) | unreleased | 2026-12-29 |
| [A unique value that not every record has](#a-unique-value-that-not-every-record-has-unreleased) | unreleased | 2026-12-28 |
| [Kafka: a new topic can be used at once](#kafka-a-new-topic-can-be-used-at-once-unreleased) | unreleased | 2026-12-28 |
| [Kafka: another chance for what was given up](#kafka-another-chance-for-what-was-given-up-unreleased) | unreleased | 2026-12-28 |
| [Some fields of a record, and embedded structs](#some-fields-of-a-record-and-embedded-structs-unreleased) | unreleased | 2026-12-28 |
| [SQL: a connection that ends while it is opened](#sql-a-connection-that-ends-while-it-is-opened-unreleased) | unreleased | 2026-12-28 |
| [Kafka: in order, and none lost](#kafka-in-order-and-none-lost-unreleased) | unreleased | 2026-12-28 |
| [Locks, upserts and conditions on lists](#locks-upserts-and-conditions-on-lists-unreleased) | unreleased | 2026-12-27 |
| [A message over WebSocket that cannot be read](#a-message-over-websocket-that-cannot-be-read-unreleased) | unreleased | 2026-12-27 |
| [The logger of a call in several goroutines](#the-logger-of-a-call-in-several-goroutines-unreleased) | unreleased | 2026-12-27 |
| [The log of the HTTP port: how long a call took, and no quotes](#the-log-of-the-http-port-how-long-a-call-took-and-no-quotes-unreleased) | unreleased | 2026-12-26 |
| [Required dependencies are checked without their block too](#required-dependencies-are-checked-without-their-block-too-unreleased) | unreleased | 2026-12-26 |
| [Refused calls of Connect clients](#refused-calls-of-connect-clients-unreleased) | unreleased | 2026-12-26 |
| [The log of the HTTP port says how a call ended](#the-log-of-the-http-port-says-how-a-call-ended-unreleased) | unreleased | 2026-12-26 |
| [The log says who calls](#the-log-says-who-calls-unreleased) | unreleased | 2026-12-26 |
| [Refused calls are logged and counted](#refused-calls-are-logged-and-counted-unreleased) | unreleased | 2026-12-26 |
| [A block of the configuration keeps its defaults](#a-block-of-the-configuration-keeps-its-defaults-unreleased) | unreleased | 2026-12-26 |
| [Conditions on the claims of a token](#conditions-on-the-claims-of-a-token-unreleased) | unreleased | 2026-12-26 |
| [Several audiences](#several-audiences-unreleased) | unreleased | 2026-12-26 |
| [Indexes of a collection that is not there](#indexes-of-a-collection-that-is-not-there-unreleased) | unreleased | 2026-12-26 |
| [Limits for streams](#limits-for-streams-unreleased) | unreleased | 2026-12-26 |
| [Streams over WebSocket at shutdown](#streams-over-websocket-at-shutdown-unreleased) | unreleased | 2026-12-26 |
| [Kafka: an authority of one's own, a client of one's own](#kafka-an-authority-of-ones-own-a-client-of-ones-own-unreleased) | unreleased | 2026-12-23 |
| [A small request body has to arrive in time too](#a-small-request-body-has-to-arrive-in-time-too-unreleased) | unreleased | 2026-12-23 |
| [An interceptor's error is the one that is sent](#an-interceptors-error-is-the-one-that-is-sent-unreleased) | unreleased | 2026-12-24 |
| [An outage of Redis costs one wait](#an-outage-of-redis-costs-one-wait-unreleased) | unreleased | 2026-12-23 |
| [The limit for answers of an issuer](#the-limit-for-answers-of-an-issuer-unreleased) | unreleased | 2026-12-23 |
| [The mock reads like the servers](#the-mock-reads-like-the-servers-unreleased) | unreleased | 2026-12-23 |
| [A limit for answers over HTTP](#a-limit-for-answers-over-http-unreleased) | unreleased | 2026-12-23 |
| [Retries over HTTP](#retries-over-http-unreleased) | unreleased | 2026-12-23 |
| [Changes in one step](#changes-in-one-step-unreleased) | unreleased | 2026-12-23 |
| [When Redis does not answer](#when-redis-does-not-answer-unreleased) | unreleased | 2026-12-23 |
| [A caller that has gone](#a-caller-that-has-gone-unreleased) | unreleased | 2026-12-23 |
| [Closing a database](#closing-a-database-unreleased) | unreleased | 2026-12-23 |
| [Connections in the PRE_STOP wait](#connections-in-the-pre_stop-wait-unreleased) | unreleased | 2026-12-23 |
| [Replacements](#replacements-unreleased) | unreleased | 2026-12-23 |
| [The mock writes like the servers](#the-mock-writes-like-the-servers-unreleased) | unreleased | 2026-12-23 |
| [Alternatives in conditions](#alternatives-in-conditions-unreleased) | unreleased | 2026-12-23 |
| [The mock compares like the servers](#the-mock-compares-like-the-servers-unreleased) | unreleased | 2026-12-23 |
| [The value of a panic stays in the log](#the-value-of-a-panic-stays-in-the-log-unreleased) | unreleased | 2026-12-22 |
| [Limits for request bodies](#limits-for-request-bodies-unreleased) | unreleased | 2026-12-22 |
| [Redis database in the path, no credentials in errors](#redis-database-in-the-path-no-credentials-in-errors-unreleased) | unreleased | 2026-12-22 |
| [Go 1.27.5, dependency refresh, Connect over WebSocket](#go-1275-dependency-refresh-connect-over-websocket-63d5933-to-f4f9f97-2026-12-17) | `63d5933` to `f4f9f97` | 2026-12-17 |
| [SQLite, tables from structs, counters](#sqlite-tables-from-structs-counters-8191ea0-2026-11-25) | `8191ea0` | 2026-11-25 |
| [Client IP](#client-ip-5ef0166-2026-11-19) | `5ef0166` | 2026-11-19 |
| [Platform capabilities](#platform-capabilities-af101ba-to-fd97b61-2026-11-18-to-2026-11-19) | `af101ba` to `fd97b61` | 2026-11-18 to 2026-11-19 |
| [OIDC relying party](#oidc-relying-party-1247dd8-to-80d3e63-2026-11-06-to-2026-11-16) | `1247dd8` to `80d3e63` | 2026-11-06 to 2026-11-16 |
| [2026-Q4 modernization](#2026-q4-modernization-d1943b1-to-299d0fc-2026-11-05) | `d1943b1` to `299d0fc` | 2026-11-05 |
| [Go 1.27 and request tracing](#go-127-and-request-tracing-6c0a7ab-to-74162f8-2026-07-12-to-2026-08-03) | `6c0a7ab` to `74162f8` | 2026-07-12 to 2026-08-03 |
| [Go 1.26 cleanup](#go-126-cleanup-3b6ceaa-to-e005efd-2026-06-08) | `3b6ceaa` to `e005efd` | 2026-06-08 |
| [ConnectRPC, CORS, mongo-driver v2](#connectrpc-cors-mongo-driver-v2-0e201fa-to-4b40ff4-2026-03-03-to-2026-04-24) | `0e201fa` to `4b40ff4` | 2026-03-03 to 2026-04-24 |
| [Mock database and camelCase JSON](#mock-database-and-camelcase-json-4a9b6a4-to-bba6d1a-2026-01-30-to-2026-02-02) | `4a9b6a4` to `bba6d1a` | 2026-01-30 to 2026-02-02 |
| [Initial publication](#initial-publication-fdfddd6-to-41d53e1-2025-01-08-to-2025-07-04) | `fdfddd6` to `41d53e1` | 2025-01-08 to 2025-07-04 |

## Variables in the URIs of dependencies (unreleased)

Row W21 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#59-variables-in-the-uris-of-dependencies); the guide is [docs/guides/dependencies.md](docs/guides/dependencies.md#a-password-in-a-variable).

### Added

- **`dependencies.WithVariables(os.LookupEnv)`: a URI can name a variable, `postgres://app:${DB_PASSWORD}@db:5432/app`.** So the password of a dependency can stay out of the configuration, in a Kubernetes Secret for example, while the rest of the address stands where everybody can read it. The value may have any character and is escaped; a URI that is one variable alone, `${DB}`, is a whole URI. A variable that is not set ends the start with its name and that of the dependency, and no error has a value in it. **What to do:** nothing. Without the option `${NAME}` has no meaning, as before.

## Snowflake: every pod has a node (unreleased)

Row W20 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#58-snowflake-every-pod-has-a-node).

### Fixed

- **`snowflake.ID` returned 0 on some pods when `REGION_ID` is set.** The node number of a pod is 100 for each region and the ordinal of the pod, or a hash of its name up to 1022 when it has none (a Deployment). The sum was often beyond 1023, where there is no node: with `REGION_ID=1` for one pod of ten, with `9` for nine of ten. All that was in the log was a warning at the start and an error with every call. The sum starts again at 0 now. A pod that had a node keeps it. **What to do:** where `REGION_ID` is set, look for records with the id 0.

## MongoDB: the different values of a field (unreleased)

Rows W17 to W19 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#57-mongodb-the-different-values-of-a-field).

### Security

- **`StreamQuery` with a `PageField` that the records do not have was a panic** as soon as there was a full page, and the field often comes from a request. It is `INVALID_ARGUMENT`. The name may be in any case (`offset` for the field `Offset`), as the query has it. **What to do:** nothing.

### Fixed

- **`PageQuery` with `"$field"` works with every type of value.** The values were put together as JSON by hand. A small integer (`int32`), a bool, a time, an `ObjectID` or null as the first one was an error, values of different types were a panic, and a text with a quote or a backslash was an error or another text. The error had all values in it; it has the type of the one that does not fit now. **What to do:** nothing.

### Performance

- `PageQuery` with `"$field"` took a time that grew with the square of the number of values: 200,000 took two minutes, and take less than a second. `Exist` asks for the `_id` of a record, not for all of it.

## HTTP client: no ids in metrics and span names (unreleased)

Rows W15 and W16 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#56-http-client-no-ids-in-metrics-and-span-names); the guide is [docs/guides/http-client.md](docs/guides/http-client.md#uri-parameters).

### Fixed

- **An id in a path made a metric of its own, for ever.** `http_client_handled_total` and `http_client_handling_seconds` have the path as a label, so a client of `/users/{id}` had a counter and a histogram for each user, in its own memory and in that of Prometheus. The label has at most 200 values per client now, and the paths after them count as `other`. **What to do:** nothing with fewer paths. With more, `other` in a dashboard is what does not fit.
- **The name of a client span had the query in it** (`?tracing=true`), with tokens and ids. It is the path alone. **What to do:** update a filter that matches such a name.

## No credentials and no content in errors (unreleased)

Rows W12 to W14 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#55-no-credentials-and-no-content-in-errors).

### Security

- **An address that cannot be parsed was in the error with its password**, wherever a client is opened without `dependencies.Init`: `database.New`, `sql.New`, `mock.New`, `broker.New`, `mqlru.New`, `http.New` and its `proxy=`, `oidc.ParseURI`, `grpcmux.NewClient` and `grpcmux.NewClientConn`. A password with a `%` that is not escaped is enough for that. The error is `uri.ErrInvalid` now, as it already was for `redis.New` and `mongo.New`. **What to do:** nothing, unless you look for a `*url.Error` in it.
- **The error for an HTTP answer that cannot be decoded had the whole answer in it**, a token or personal data included. `dependencies/http` names its length, status and content type instead, and the place where the decoder stopped. **What to do:** where you have looked for the answer in the error, set `logBody=true` on the client, or decode a `*[]byte` yourself.
- **The error for a request of `dependencies/http` that got no answer had the whole address in it**, and with it a `client_secret`, an `access_token` or the signature of a link in the query. The query and the fragment are left out (`Get "https://host/token?…": dial tcp …`), and so is a `Location` that cannot be parsed, which `net/http` quotes in the cause. It is still a `*url.Error`, and `errors.Is` and `Timeout()` answer as before. **What to do:** nothing, unless you read the query out of the error.
- **With `log=true` the query was in the log as it was sent**, in the field `params`, and the password of an address in `action`. The value is `xxxxx` now for a parameter with `password`, `passwd`, `secret`, `token`, `signature`, `assertion` or `credential` in its name, and for one that is called `key`, `api_key`, `apikey`, `sig`, `sign`, `ticket`, `code`, `js_code`, `auth_code` or `code_verifier`. `uri.Redact` does this, so every message it writes a URI into has the same rule; it masks the fragment too. **What to do:** nothing, unless you read one of these out of the log.
- **With `tracing=true` the whole address of a request was on its client span**, in `url.full`, and went to the trace backend with it: `otelhttp` masks the signature parameters of a link and leaves a `client_secret`, an `access_token` or a `code` as it is. The span goes by the rule of the log now (`uri.Redact`), for `Request`, `Download`, `Client()`, a proxy of one request (`WithProxy`) and every step of a redirect. The address that a transport quotes in its error is not in the status of the span, and the name of the span around a `Request` has neither the password nor the fragment of a whole address. **What to do:** what is masked is `xxxxx`, also where it was `REDACTED`; update a trace query that looks for that. Traces of before still have the values: replace a credential that your client sends in the query, when others can read them.
- **The password of an address was in the metrics**, which are on by default: for a `Request` with a whole address (`http://user:password@host/…`) it was in the label `http_path` of `http_client_handled_total` and `http_client_handling_seconds`, and so was the fragment. The password is `xxxxx` now and the fragment is left out. The label of a path without one is the same as before. **What to do:** nothing in the code. If your client sends such addresses, replace the password when others can read your metrics: Prometheus keeps the old series until its retention ends.

### Fixed

- **`mqlru.New` with a broker and without a topic (`kafka://host:9092`) was a panic.** It is an error at the start that says what is missing, also for `kafka://host:9092/`, which subscribed to a topic without a name.

## SQL: the pool, passwords and page tokens (unreleased)

Rows W6 to W11 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#54-sql-the-pool-passwords-and-page-tokens); the guide is [docs/guides/database.md](docs/guides/database.md#connection-strings).

### Security

- **A page token that is none ended the call in a panic.** The token of `StreamQuery` has a length in it that was not checked, and it comes from the caller: `AQoA` was enough. It is `INVALID_ARGUMENT` now. **What to do:** nothing.
- **A password with `%`, `/`, `?` or `#` in it did not reach PostgreSQL.** The adapter unescaped it and put it into the address of the driver as it was. The driver then cut or refused the address, and quoted it with the password in the error. **What to do:** if you have escaped a password twice to get it through, escape it once.

### Changed

- **The pool keeps 16 idle connections, and closes the ones that nobody has needed for 3 minutes.** It was the default of `database/sql`: two, for good. A service with more calls than that at a time closed a connection after almost every statement and opened another for the next one. `maxIdleConns`, `connMaxIdleTime` and `maxOpenConns` in the URI set other limits, for MySQL, PostgreSQL and SQLite. There is still no limit of open connections unless you set one: a program that needs a second connection while it holds one could wait for ever. A pool of `sql.Over` keeps the limits that the program has given it. **What to do:** compare 16 connections for each replica with what your server allows, and set `maxIdleConns` when that is too many.

### Fixed

- **`postgres://user:pass@host` was a panic.** An address without a path means what the one with `/` means.
- **`EnsureDatabase` left a connection open.** It opens a pool for its one statement, and closes it now.

## Authentication of every path and method (unreleased)

Rows W2 to W5 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#53-authentication-of-every-path-and-method); the guide is [docs/guides/server.md](docs/guides/server.md#auth).

### Security

- **A path with dot segments was exempt from authentication although it means another one.** `WithNoAuthPrefixes("/public/")` and `WithNoAuthMethods("/public/*")` looked at the path as it is written. `/public/%2e%2e/private/file` begins with `/public/`, and a file server or the server behind a reverse proxy, mounted with `gs.Handle`, serves `/private/file` for it. Such a path needs credentials now, unless it is on a list without its dot segments as well. RPCs were not concerned: their paths are compared as a whole. **What to do:** nothing.
- **`TRACE` and `CONNECT` were not authenticated.** They went to the handler before the AuthFunc, the rate limit by client IP and the access log, and a handler that does not look at the method serves them like a `GET`: `http.FileServer`, `httputil.ReverseProxy`, any `http.HandlerFunc`. They are requests like the others now. RPCs answer them with 405, as before. **What to do:** nothing.

### Changed

- **A server that authenticates says at the start that every website may call it.** The default for CORS allows every origin, with credentials, so the script of any website can call a server that knows its users by a cookie, and read the answer. The default stays, and one line at WARN names it: `CORS: any website can call this server ...`. **What to do:** name the origins in `cors.allowedOrigins`, or `"*"` when your callers send a token in a header; either ends the line. See [CORS](docs/guides/server.md#cors).
- The guide says what `CORSConfig{Disabled: true}` leaves to you: an `OPTIONS` request reaches the handler of its path without authentication. **What to do:** have the gateway that handles CORS answer `OPTIONS`, or a handler of `gs.Handle` refuse it.

## Dependency refresh (unreleased)

### Changed

- **Every dependency is at its latest release**, the indirect ones too (among them `klauspost/compress` 1.21, `pierrec/lz4` 4.2, `coder/websocket` 1.8.17, `xdg-go/scram` 1.4.1, `prometheus/common` 0.75, cel-go 0.33.5). `modernc.org/libc` and `modernc.org/memory` stay at the versions that `modernc.org/sqlite` 1.64.0 names: its driver is generated against exactly those. The library has no SDK of a cloud vendor, directly or through another module. **What to do:** nothing.

## A key set without a key (unreleased)

Rows L5 and L6 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#52-a-key-set-without-a-key); the guide is [docs/guides/oidc.md](docs/guides/oidc.md#when-the-issuer-does-not-answer).

### Fixed

- **A key set without a key took the place of the keys that were known.** `dependencies/oidc` asks the issuer for its keys when a token has one that is not known. An answer such as `{"keys":[]}`, or a JSON error with status 200, was stored like any other, and from then on every token of every user was refused with 401. It counts as no answer now: the keys that are known stay, and only the token with the other key hears that the issuer is away (`ErrIssuerUnavailable`, 503). A service that starts beside an issuer without a key starts as before, and a token gets that 503 until there is a key, not a 401 for a minute. **What to do:** nothing.

## A field is on a line once (unreleased)

Rows O23 and O24 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#51-a-field-is-on-a-line-once); the guide is [docs/guides/logging.md](docs/guides/logging.md).

### Fixed

- **A line that is written inside a request had `action` twice**, first that of the call and then its own, and so it was with every field that both had. Such are the lines of `log.Extract(ctx).Action("...")` in a handler, and those that the library writes there: the SQL adapter, the HTTP client, the broker, the rate limiter. Some readers refuse a line in which a name comes twice, and the others take one of the two. It has the later one now, its own. **What to do:** find all lines of a call by `request_id`.
- **With `logBody` generated gateway code got a client or bidi stream only when that was over.** The body was read for the log before the handler had any of it, up to its end or 1,024,000 bytes. A client that waited for an answer before it sent the next message waited for ever. The handler reads the body as it comes, and the line has what the handler has read of it, at most as much as before. What a handler leaves unread is not on the line any more.

## An option that did nothing (unreleased)

Row O22 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#50-an-option-that-did-nothing).

### Removed

- **`mux.WithoutHTTPStatus`.** It was to say whether the HTTP status is sent, and never had an effect: it set one field, and the code looked at another. It is not repaired, because without a status every answer is a 200: a redirect, a `304 Not Modified` and the error of a unary Connect call too, and a client goes by the status there. **What to do:** delete the call. The answers stay as they are.

## The messages of a stream in the log (unreleased)

Rows O16 to O21 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#49-the-messages-of-a-stream-in-the-log); the guide is [docs/guides/logging.md](docs/guides/logging.md#bodies).

### Fixed

- **With `logBody` a stream kept all its messages until it ended**, up to 2 KiB of each, for a line that has the last one of each direction. A stream that stays open took more memory with each message. It keeps the last ones only, on the gRPC port and in a client with `log=true&logBody=true`.
- **The last request of a client or bidi stream was not on its line.** `{}` stood there: the end of the stream was taken for a message. It is the last request that the server received now, and on the line of a client the last that was sent.
- **A client stream wrote `started call` for each message**, and at a server once more at ERROR when the client had sent the last, though nothing was wrong. It is one line, with the first message. **What to do:** an alert on ERROR lines is quiet about such streams now.
- **A data race** when a stream was sent to while it was received from.
- **A stream over REST had the field `response` on its line once for each message.** It has it once, with the last one. `log.Inject` is why: a field that is injected again takes the place of the earlier one now, where the line had both under one name.

## A panic in a plain HTTP route (unreleased)

Rows P8 to P13 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#48-a-panic-in-a-plain-http-route); the guide is [docs/guides/server.md](docs/guides/server.md#panics).

### Fixed

- **An answer that a panic cut short looked whole.** When a route of `gs.Handle` or an HTTP middleware panicked after its answer had begun, the JSON of the error was written behind it, and the answer ended as it should. The connection is closed now, or the stream of HTTP/2 reset, so the client sees that something is missing.
- **`panic(http.ErrAbortHandler)` breaks an answer off**, as `net/http` has it. It was recovered like any other panic, so a client of `httputil.ReverseProxy` took half of an answer for all of it when the server behind the proxy was lost.
- **A panic in what is no RPC is counted** in `grpc_req_panics_recovered_total`, and is an ERROR line with `panic`, `stack` and `status`. It was in the log at INFO, with the value in `error`. So is one outside of the HTTP middleware, in a handler of `gs.HandleWebSocket`, a middleware of `WithPreHTTPMiddleWares` or a check behind `/readyz`: `net/http` had written that, at INFO and with the whole stack in `msg`. **What to do:** an alert on the counter or on ERROR lines sees them now.
- **A panic in an RPC was in no log when its handler had another logger.** An interceptor can give it one with `log.NewContext`. `panic` and `stack` went there, and the line of the call said `internal error` only. They are on the line of the call. When it was an HTTP middleware, `code` and `error` were missing on that line too, however the call ended.
- **The status of an answer that early hints go ahead of** was logged as 103 when the handler wrote the answer without naming one. It is 200.

### Added

- `mux.WithPanicCounter`, for a `mux.ServeMux` without a server of `grpcmux`.

## What logBody writes (unreleased)

Rows O13 to O15 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#47-what-logbody-writes); the guide is [docs/guides/logging.md](docs/guides/logging.md#bodies).

### Fixed

- **With `logBody` a password was in the log.** The guides said that a field called `password` is masked on the gRPC port and in the log of a client. It was so only together with `ClearData`, which nothing turned on. It is masked always now, at any depth of a message, in a list, in an `Any`, and as a key of a map or of a `google.protobuf.Struct`. **What to do:** if `logBody` was on in a service or in a client, look at who can read its older logs.
- **`ClearData` failed on a list of plain values and on a map of bytes.** Taking the bytes out of such a message panicked, so the call failed for its log line.
- **The names of `WithBodyMaskField` are those of its interceptor.** They were kept once for the whole process: a client that was opened later changed what a server masks, while the server read them.

## A panic ends its call, not the process (unreleased)

Rows P2 to P7 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#46-a-panic-ends-its-call-not-the-process); the guide is [docs/guides/server.md](docs/guides/server.md#panics).

### Fixed

- **A panic in an interceptor of a service ended the process on the gRPC port.** So did one in the AuthFunc, in a `Validate()` method, in the store or the subject of a rate limit, and in the decider of the access log. Recovery stood next to the handler only, and gRPC recovers nothing itself. The call ends now, as when its handler panics: the caller gets `INTERNAL`, and the server answers the next one. **What to do:** nothing. What was a restart is an ERROR line with the field `panic` now.
- **On the HTTP port a panic outside of a handler was not counted** in `grpc_req_panics_recovered_total`, and most of them were in the log at INFO, without the field `panic`. It is counted once, and is one ERROR line with `panic` and `stack`; with `WithoutHTTPInterceptors()` too. A client over WebSocket gets `internal`, where its connection was cut.
- **The field `stack` names the line of code that panicked.** For a nil pointer, an index out of range, a nil map and whatever else the Go runtime raises, it named a line in the runtime.
- **A panic in a call that has no access log line is in the log.** It was only counted: in a health checker, for example, or where the decider of the log does not want a line.

### Added

- `stacktrace.PanicSite`: the place of a panic that a deferred function has recovered.

## Sign-in while the issuer does not answer (unreleased)

Rows L2 to L4 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#45-sign-in-while-the-issuer-does-not-answer).

### Changed

- **A token that cannot be checked is not called invalid any more.** After an issuer has changed its keys, `dependencies/oidc` has to ask it for the new ones. While it did not answer, each token with a new key was refused with `UNAUTHENTICATED` (401), so clients signed their users in again, at an issuer that was away. Now that is `UNAVAILABLE` (503), and `errors.Is(err, oidc.ErrIssuerUnavailable)`: the same token may be good a moment later ([guide](docs/guides/oidc.md#when-the-issuer-does-not-answer)). The answer no longer names the address that did not answer; that is in the log. **What to do:** look at clients that try again only after a 401, and at alerts on 503.

## MongoDB: no call waits for good (unreleased)

Rows U31 to U34 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#44-mongodb-no-call-waits-for-good).

### Changed

- **Every call to MongoDB ends after 30 seconds**, or with its context when that is earlier, and is `DeadlineExceeded` then. A call to a server that stood still, or whose machine was gone, waited for as long as its context let it, and in one without an end for good. `timeoutMS` in the URI did not help everywhere: the driver leaves it out where the context has a deadline, however far away. Now it is the limit of every call, and `0` is none. Reading many records is not cut off, and building an index may take an hour ([guide](docs/guides/database.md#how-long-a-call-to-mongodb-may-take)). **What to do:** look for an `Insert`, `Update`, `Delete` or `Count` that takes longer than 30 seconds in one call. It needs smaller steps, or `timeoutMS`.

### Fixed

- **MongoDB: an `Insert` of several records could wait for good for its commit or its abort**, in any context, because the driver does both in one that never ends. They have 10 seconds, as `Commit` and `Rollback` of a transaction have. The whole `Insert` has the time of one call, and two minutes at most; it was tried again for two minutes when another transaction was in its way.
- **MongoDB: an `Init` that failed left its client behind**, which went on asking the server for good. A service that tried again had one more each time. It is closed now.

## A unique value that not every record has (unreleased)

Section 43 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#43-a-unique-value-that-not-every-record-has).

### Added

- **`database.Index.Sparse`** leaves out the records in which one of the fields of the index is not stored. With `Unique` any number of records can be without the field, and no two have the same value. On MongoDB and the mock the second record without it was `AlreadyExists` so far, and only the package function `mongo.EnsureIndex` could leave them out ([guide](docs/guides/database.md#schema-and-indexes)).
- The conformance suite has such indexes for all backends, on a table of their own: whoever runs it against a SQL database applies its migrations again (`dbtest.LabelTable`).

## Kafka: a new topic can be used at once (unreleased)

Row K10 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#42-kafka-a-new-topic-can-be-used-at-once).

### Fixed

- **`kafka.EnsureTopics` returns when what it has made takes messages.** Kafka says that a topic is made, or has more partitions, a moment before their leaders are ready, and whoever published or read in that moment was told that there is no such partition, or that its leader is another broker. Now it asks the leaders, for ten seconds at most, and only after it has made something. **What to do:** nothing.

## Kafka: another chance for what was given up (unreleased)

Section 41 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#41-kafka-another-chance-for-what-was-given-up).

### Added

- **`Broker.Redrive(ctx, topic, group)`** publishes what `DeadLetters` has put into a topic to the topics that it came from, as it was, and returns how many messages went. It ends with the last one that was there when it began, so a message that is given up again does not go round and round ([guide](docs/guides/kafka.md#another-chance)).
- **`Broker.Progress(ctx, topic, group)`** tells for each partition the first message that a group has not done and where the topic ends: to measure what waits, or to see when all is done ([guide](docs/guides/kafka.md#how-far-a-group-is)).

## Some fields of a record, and embedded structs (unreleased)

Rows U28 to U30 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#40-some-fields-of-a-record-and-embedded-structs).

### Added

- **A record type with the method `PartOfRecord()`** has only its own fields read from MongoDB, by `Find`, `FindOne`, `FindRows` and `FindAfter`. The server sends the whole record for any other type, and what the type has no field for is thrown away: a list of titles costs as much as the documents. SQL reads the columns of the type and no others already. Types without the method are read as before ([guide](docs/guides/database.md#some-fields-of-a-record)).

### Fixed

- **MongoDB: a record whose first field is an embedded struct could not be written**, by any method: it was a panic. And only `FindOne` read the fields of the embedded struct; `Find`, `FindAfter`, `FindRows`, `PageQuery` and `StreamQuery` left them empty.
- **The mock took an embedded struct for one field with the name of its type.** A condition, a key or an order on one of its fields found nothing, or was `InvalidArgument`. Its fields are fields of the record now, as on SQL.
- The conformance suite has embedded structs for all backends.

## SQL: a connection that ends while it is opened (unreleased)

Row U27 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#39-sql-a-connection-that-ends-while-it-is-opened).

### Fixed

- **A connection that is taken and ends before the server says a word is `Unavailable`**, as one that is refused is. It was `Unknown`, with the text `EOF`. It happens behind a proxy or a balancer that takes connections while no server is there. **What to do:** nothing.

## Kafka: in order, and none lost (unreleased)

Rows K3 to K9 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#38-kafka-in-order-and-none-lost), with what to do for each. The guide is [docs/guides/kafka.md](docs/guides/kafka.md).

### Added

- **`Broker.Consume`** gives the messages of a topic to a handler and loses none. When the handler fails, it gets the same message again after a pause that grows, and what comes after it in the partition waits. `MaxAttempts` or `broker.Permanent(err)` give a message up; it goes where `DeadLetter` says, and only then the next one comes. An error marked with `broker.Unavailable` does not count, so an outage of a database does not give up one message after the other. A new group can begin at the oldest message (`FromOldest`). When its context ends the handler finishes, what it has done is committed, and the partitions go to other readers at once. While Kafka is away it waits, and an outage is no error. `Subscribe` passes over a message whose handler fails, and still does.
- **`Broker.DeadLetters(topic)`** publishes a message that was given up, with the reason and the place it had in its headers.
- **`Message.Key`** keeps messages together: those with the same key are in one partition and in order. Each message had a random one, and one without a key still has. **`Message.Topic`, `Partition`, `Offset`, `Time` and `Attempt`** say of a message that was received where it is, when it was published and how often it was tried.
- **`acks`, `idempotent`, `maxMessageBytes`, `timeout` and `lazy` in a Kafka URL**: who has a message before it counts as published, no message twice because an answer was lost, the largest message, how long an answer may take, and a service that starts while Kafka is away. `kafka.Config` reads them too, but for `lazy`.
- **`kafka.EnsureTopics`** makes topics with their partitions, replicas, retention and largest message, and changes the settings that differ. The retention is that of the messages: Kafka by itself keeps them for a week longer where little is published.

### Fixed

- **`Subscribe` ends with its context, and with `Close`.** Its goroutine went on for ever, without a pause and with an error in the log each time: as fast as the brokers answer after the first, more than 100,000 lines a second after the second. The reader leaves its group now, so its partitions do not wait until the brokers miss it. **What to do:** nothing.
- **`Close` waits for the handlers that are at work, and commits what they have done**, for 20 seconds at most and no longer than its context. What was handled in the last second came again after a restart, and a new group lost its place. **What to do:** nothing, unless a handler never returns.
- **A reader that finds no broker pauses before the next attempt**, up to about 8 seconds. **What to do:** nothing.
- **`Publish` ends with its context**, which it ignored. **What to do:** where a message has to go out although the caller has gone, pass `context.WithoutCancel(ctx)`. `mqlru` does.
- **`Publish` after `Close` is `Unavailable`.** It could end the process. **What to do:** nothing.
- **The log has the error of a handler of `Subscribe`**, with the topic, partition and offset. It said `<nil>`. **What to do:** look at what your handlers say in their errors.

## Locks, upserts and conditions on lists (unreleased)

Rows U4 to U26 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#37-locks-upserts-and-conditions-on-lists), with what to do for each.

### Added

- **`database.WithLock(tx, database.ForUpdate)`** returns a handle of the same transaction whose reads lock the records that they return, and with `database.SkipLocked` they leave out what somebody else has locked, so that several workers take from one queue ([guide](docs/guides/database.md#locks)). On PostgreSQL, MySQL and SQLite; `Unimplemented` on MongoDB and in the mock.
- **`database.InsertNew` and `database.Upsert`** insert a record unless one with the same keys is there, and then do nothing, or change that one. They are one step for the callers at the same time, and do not end a transaction on PostgreSQL ([guide](docs/guides/database.md#a-record-that-may-be-there)).
- **`database.ContainsAll` and `database.ContainsAny`** are conditions on a list: it holds all, or one, of several values.
- **`sql.Over(pool, scheme)`** is the adapter over a `*sql.DB` that the program has opened itself, with a connector that traces or sets an option of the socket. `New` opens the pool from an address alone ([dependencies/sql](dependencies/sql/README.md#a-pool-of-your-own)).
- **`migrate.WithNewer()`** lets a program start on tables that a newer release of it has migrated: a replica of the release before that is started again while the new one is rolled out, or a way back. Without it such a program does not start, as before ([dependencies/sql](dependencies/sql/README.md#migrations)).
- Conditions on lists can use an index: GIN on PostgreSQL, a multi-valued index on MySQL ([dependencies/sql](dependencies/sql/README.md#conditions-on-lists)). For `Contains` on PostgreSQL there was none.

### Fixed

- **`Eq` and `Ne` with nil ask whether a field has a value** on SQL too. They found nothing. **What to do:** look for conditions in `Update` and `Delete` whose value can be nil. They changed nothing, and now they change every record without a value.
- **A `*time.Time` field is a time on SQL**, and nil is NULL. It was written as JSON. **What to do:** change columns of type `json` that such a field was written to; the upgrade note has the statements.
- **`Insert` of a slice whose records have different empty fields** writes each record as `InsertOne` does. On SQL the values went into wrong columns without an error, or the statement failed. **What to do:** look at what such an insert has written.
- **Removing an object from a list on MySQL** (`-list[*].field`) removes the objects with this value. It made the list NULL when there was none, and could remove another object. **What to do:** look for lists that have become NULL.
- **`PageQuery` for the different values of a field on MongoDB** has the filter and the project of the handle. It returned the values of all projects. **What to do:** do not wait with this update when several projects share a database.
- **A result that ends early is an error.** `Find` and its relatives returned the records that had come before the connection was gone, without an error. `Close` of a `Row` says it for `FindRows`.
- Errors have the code of what has happened: a lock that does not come is `Aborted`, a statement that the server gives up `DeadlineExceeded`, a server that is gone or full `Unavailable`. A commit that fails in `database.Transact` has a code too.
- **On PostgreSQL a `json.RawMessage`, a `[]bool`, and lists of times, of lists or of `any` can be read.** The first two were written and then no record with them could be read; the others were refused by a `jsonb` column. **What to do:** a column with an array for one of the others has to become `jsonb`.
- **A message in a column is read although it has a field that this version does not know**, without the field, as a struct is. It was an error on SQL, so while a new version was rolled out the old one could not read what the new one had written.
- **The error for a column that cannot be read does not quote the column.** All of its text was in the error, and so in the log. It has the name, the type and the place now. **What to do:** look for `unreadable` where you looked for `error unmarshal`.
- Conditions inside a JSON column that an engine does not have are errors. MySQL took another operator for them, a time was compared as a text of another form, and the mock found nothing.
- The mock refuses what the servers refuse, and a slice that it inserts is written whole or not at all.
- Smaller ones are in the table of the upgrade note: structs as values and embedded ones, times of 1970, values that cannot be written.

### Changed

- **`Insert` of a slice writes all of the records or none, on MongoDB too.** There it is a transaction, and a duplicate is `AlreadyExists`; the other records were written, and the error was a `*database.BulkError`. A server without transactions does as before. **What to do:** to write what is new and leave the rest, call `InsertNew` for each record.
- **A page of `Repo.List`, `ListAfter` and `FindAfter` reads no other records on PostgreSQL and SQLite**, when the order goes in one direction. It read again all that have the same value in the first field of the order: 4,531 records for a page of 51, where 5,000 have the same.
- `Replace` on SQL writes NULL for a zero `time.Time`. The column kept its time. **What to do:** a column that is `NOT NULL` needs a time.

## A message over WebSocket that cannot be read (unreleased)

Row O12 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#36-a-message-over-websocket-that-cannot-be-read).

### Fixed

- **A call over WebSocket that ends because a message cannot be read has the code of that**, `InvalidArgument`, in the log and in the metrics, as on every other protocol. It had `Canceled`, as if the client had gone. What the client is told is as before.

## The logger of a call in several goroutines (unreleased)

Row O11 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#35-the-logger-of-a-call-in-several-goroutines).

### Fixed

- **What a call has started may log with the logger of the call** (`log.Extract(ctx)`), beside the call and after it. `log.Inject` in one goroutine and `Action` or `With` in another were a data race, and the end of every call on the HTTP port was an `Inject` since its line has a `duration`. A logger can be used by several goroutines now. `duration` is on the line of the call only: what is logged later with the same logger does not have it ([guide](docs/guides/logging.md)).

## The log of the HTTP port: how long a call took, and no quotes (unreleased)

Rows O9 and O10 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#34-the-log-of-the-http-port-how-long-a-call-took-and-no-quotes).

### Fixed

- **A line of the HTTP access log has the `duration` of the call**, in milliseconds, as the lines of the gRPC port have. A stream has the time that it lived ([guide](docs/guides/logging.md)). **What to do:** code that adds this field itself, in a middleware for example, can go; it is there twice otherwise.
- **The log does not quote a request that cannot be read.** What a parser says of it has the value in it, so a part of the request was in the log without `logBody`. `error` has `unreadable` there now, with the line and the column if the parser names them. What the caller is told is as before ([guide](docs/guides/logging.md#a-request-that-cannot-be-read)). **What to do:** a search in the log for the words of a parser finds nothing any more. Look for `unreadable`, or for `code` 3.

## Required dependencies are checked without their block too (unreleased)

Row Q5 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#33-required-dependencies-are-checked-without-their-block-too).

### Fixed

- **`config.Init` fails when a required dependency has no URI because the source has no block for the dependencies**, or an empty one. It returned no error and left the field nil, so the program found out with the first call that needed it. With any other key in the block it was an error already ([guide](docs/guides/dependencies.md#how-a-field-is-resolved)). **What to do:** tag what the program can do without as `required:"false"`, or add the block. Fields that are set before `Init` are kept, and groups without configuration are skipped, as before.

## Refused calls of Connect clients (unreleased)

Row O8 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#32-refused-calls-of-connect-clients).

### Changed

- **With `protocolErrors` (`WithProtocolErrors()`) a refused unary call of a Connect client is answered with a Connect error**, `{"code","message","details"}`, and the HTTP status of before. The client reads the message and the details of an auth failure, and `internal` for a recovered panic; it had only the HTTP status to go by. The option was for Connect streams, gRPC and gRPC-Web ([guide](docs/guides/server.md#errors)). A client says that it speaks Connect with the header `Connect-Protocol-Version`, or with `connect=v1` in the query of a GET, as generated clients do. Every other request keeps the JSON body, and nothing changes without the option. **What to do:** where the option is on, code that sends this header itself and reads `error_description` from a 401 or 403 reads `message` instead, as from the errors of the handlers.

### Added

- `mux.WriteConnectError(w, st)` writes that error, for a middleware or a route of one's own.

## The log of the HTTP port says how a call ended (unreleased)

Rows O6 and O7 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#31-the-log-of-the-http-port-says-how-a-call-ended).

### Fixed

- **A line of the HTTP access log has the `code` and the `error` of a call that failed**, also of a Connect call, of a stream over Connect, gRPC-Web, gRPC or WebSocket, and of a REST stream that fails after its first message. Only the other REST calls and refusals had them ([guide](docs/guides/logging.md#the-end-of-a-call)).
- **A stream that fails is no longer logged as a success.** Its HTTP status is the one that its answer began with, and its line was at INFO for that. The line has the level that the code has on the gRPC port. **What to do:** look at alerts on ERROR and WARN lines. Streams that end with `INTERNAL` or `UNKNOWN` (ERROR), and with `UNAVAILABLE`, `DEADLINE_EXCEEDED`, `DATA_LOSS` or `UNIMPLEMENTED` (WARN), are among them now.

### Added

- `mux.LogStatus(ctx, st)` puts the end of a call on its line, for a handler that is mounted with `gs.Handle` and answers calls itself. `logging.CodeToLevel(code)` is the level that a code has on the gRPC port.

## The log says who calls (unreleased)

Row O5 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#30-the-log-says-who-calls).

### Fixed

- **The access log line of a gRPC call, and of a Connect call over WebSocket, says who made it**: `project_id`, `client_id`, `user_id`, `device_id` and `organization_id` of the `mux.AuthInfo` that the AuthFunc stored. Only the lines of the other calls on the HTTP port had them ([guide](docs/guides/logging.md)). **What to do:** a service that adds these fields itself can stop; they are on the line twice otherwise.

### Added

- `mux.AuthFields(ctx)` returns these fields, for a route that authenticates its requests itself (`gs.HandleWebSocket`).

## Refused calls are logged and counted (unreleased)

Rows O1 to O4 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#29-refused-calls-are-logged-and-counted).

### Fixed

- **A call that the gRPC port refuses is in its access log and in its metrics.** A call that the AuthFunc, the authorization policy or the validation turned away left no line in the log and was not counted, so a service saw nothing of failed logins there. **What to do:** look at alerts that take every code but `OK` in `grpc_server_handled_total` for a failure of the service: `Unauthenticated`, `PermissionDenied` and `InvalidArgument` are counted now ([guide](docs/guides/server.md#interceptors)).
- A call over the HTTP port that the authorization policy or the validation refuses is counted too. It was in the log only.
- `log.Inject` in an AuthFunc adds to the line of a gRPC call, as it does on the HTTP port.

### Changed

- The metrics and the access log are now the first interceptors, before authentication. What an `ip` rule of the rate limit refuses stays out of both, as before: it is counted in `ratelimit_requests_total`, and a flood does not go into the log.

## A block of the configuration keeps its defaults (unreleased)

Rows Q1 to Q4 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#28-a-block-of-the-configuration-keeps-its-defaults).

### Fixed

- **`config.Init` reads a block over its defaults.** The values in the struct before `Init` are the defaults for the keys the source does not have. Inside a block (a top-level struct, or a pointer to one) that was not so: a block that was in the source at all set every key it did not have to zero. **What to do:** compare the defaults that the code sets before `Init` with the blocks of the source; they count now. Code that sets them again after `Init` can go ([guide](docs/guides/configuration.md#configinit)).
- A block of the source with nothing but zero values (`cache: {enabled: false}`) is no longer ignored, and a zero value of a field with `omitempty` in its JSON tag counts.
- An entry of a list in the source no longer takes the fields it does not have from the entry at that place of the default list.
- A reload that removes a key from a block, or the block, brings the default back.
- A JSON source that is not there, and is written with the defaults, can be read again. A field without a value in the middle of an object left the comma out.

### Changed

- `gopkg.in/yaml.v3` is a direct requirement of the module. It was in every build before, through `objectbind`, in the same version.

## Conditions on the claims of a token (unreleased)

Row N1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#27-conditions-on-the-claims-of-a-token).

### Added

- **`oidc.Provider.Require` adds a condition on the claims of a token**, for what the access rules of the auth URI cannot say, such as a claim that must not be there. A token that fails it is not valid (401), and its error is the reason the caller reads. It holds for `ValidateToken`, `Authenticate`, `Middleware` and `AuthFunc`, also of a provider that `config.Init` built ([guide](docs/guides/oidc.md#conditions-in-code)).
- **`oidc.Unbound` is a condition that refuses tokens bound to a key** (the claim `cnf`: DPoP, mutual TLS). `dependencies/oidc` does not check the proof that belongs to such a token, and without the condition it accepts it like any other. **What to do:** `provider.Require(oidc.Unbound)`, unless the service checks the proof itself or takes bound tokens as plain ones on purpose.

## Several audiences (unreleased)

Row L1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#26-several-audiences).

### Added

- **`dependencies/oidc` accepts tokens for several audiences**: `oidc_audience` in the auth URI, `oidc.Config.Audiences` in code. A token needs one of them in `aud`. They replace the client id, so a service with an audience of its own can leave the client id out and does not take the ID tokens of its client for access tokens. In the access log `client_id` is the audience the token was accepted for ([guide](docs/guides/oidc.md#several-audiences)). **What to do:** nothing; without the parameter the audience is the client id, as before.

## Indexes of a collection that is not there (unreleased)

### Fixed

- **`database.EnsureIndexes` and `mongo.EnsureIndex` create the collection when it is not there yet and the server wants it to be.** MongoDB makes it along with its first index. Some databases that are compatible with MongoDB refuse the index instead, so the collection stayed without its indexes, and without its unique constraints, until the process was started again after the first write. On MongoDB nothing changes. **What to do:** nothing; code that creates the collection before its indexes can go.

## Limits for streams (unreleased)

Rows H1 and H2 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#24-limits-for-streams).

### Added

- **`WithStreamLimits` (`apis.streamLimits`) bounds streaming calls, on every protocol.** `maxAge` ends a stream that has been open for so long: it was authenticated once, when it opened. `sendTimeout` ends one when a message has waited so long for a client that keeps the connection and does not read; until now such a client held the handler for as long as it liked. The stream ends with `ABORTED` and an `ErrorInfo` with the reason `STREAM_EXPIRED` or `STREAM_STALLED`, and the handler finds `ErrStreamExpired` or `ErrStreamStalled` as the cause of its context. Off by default. The guide is [docs/guides/rate-limiting.md](docs/guides/rate-limiting.md#limits-for-streams).

### Fixed

- **On the HTTP port a gRPC stream handler and an interceptor see the details of a Connect error**, not only its code and message, as on the gRPC port. **What to do:** nothing.

## Streams over WebSocket at shutdown (unreleased)

Rows F1 to F3 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#23-streams-over-websocket-at-shutdown).

### Fixed

- **With `WithDrainStreams` a stream over WebSocket ends with `UNAVAILABLE "server is draining"`, like a stream on every other protocol.** The connection was closed without a status, so a client could not tell a server that drains from one that broke. **What to do:** nothing.
- **A shutdown waits for the streams over WebSocket.** `Close` returned while their handlers still ran, so their last messages were lost and the dependencies were closed under them. Now it waits until they have ended, at most until `GRACEFUL_TIMEOUT`, and then cuts them. **What to do:** with `WithConnectWebSocket` and without `WithDrainStreams`, turn that on (`drainStreams: true`) or let the handlers watch `grpcmux.Draining(ctx)`: a client that stays connected holds the shutdown now, as on the other protocols.
- **A panic while a stream receives a message, for example in its `Validate` method, is recovered on the gRPC port with `WithDrainStreams` too.** It ended the process. **What to do:** nothing.

## Kafka: an authority of one's own, a client of one's own (unreleased)

Only added. A Kafka URL without `ca` works as before.

### Added

- **`ca=/path/ca.crt` in a Kafka URL** names the authorities that may have signed the certificates of the brokers, in place of those of the system. A cluster with certificates of its own could be reached only by adding its authority to the image. It needs `tls=true`: without it the URL is refused, so that no password goes over the network in clear because one word is missing.
- **`kafka.Config(u)`**: the addresses and the sarama configuration that a Kafka URL describes, for a client of one's own. `broker.MQ` does not have the partition, offset, key and time of a message, and a service that needs them had to read the URL itself. The guide has [an example](docs/guides/dependencies.md#a-kafka-client-of-your-own).

## A small request body has to arrive in time too (unreleased)

### Changed

- **`inFlight.receiveTimeout` (default `1m`) holds for every request body on the HTTP port that a limit applies to, not only for one above `freeBytes`.** A body that takes longer fails with `DEADLINE_EXCEEDED`, as a large one did. In a stream of requests the time is for each message, from its first byte: a stream that is quiet between two messages is not cut. **What to do:** nothing, unless clients send small bodies over more than a minute; then set `receiveTimeout`. Without `inFlight` nothing changes. The guide is [docs/guides/request-bodies.md](docs/guides/request-bodies.md).

## An interceptor's error is the one that is sent (unreleased)

### Security

- **On the HTTP port the caller of a unary method on `Server.ConnectServer` gets the error an interceptor made of the handler's.** Where the interceptor kept the code and changed only the message or the details, the handler's own error was sent, with whatever it was wrapped in for the log. Native gRPC, REST and streams did not do that. An error the chain passes through unchanged is sent as before, with its details. **What to do:** nothing, unless a test compares the longer message.

## An outage of Redis costs one wait (unreleased)

### Fixed

- **With `timeout=` in the URI of a `*redis.Redis`, or `redis.WithTimeout`, a caller no longer waits twice in an outage.** The driver can keep the `PING` that finds out whether Redis answers for longer than it is given: one that needs a connection which another command is making waits for the end of that. The client learned of the outage too late, and the next command waited for the whole timeout again. The client goes by the clock now, whatever the driver does (Z1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#19-an-outage-of-redis-costs-one-wait)).

## The limit for answers of an issuer (unreleased)

### Changed

- **`dependencies/oidc` reads at most 1 MiB of a discovery document and of a JWKS**, the limit that the answer with a token has. More is an error (Y1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#18-the-limit-for-answers-of-an-issuer)).

## The mock reads like the servers (unreleased)

### Fixed

- **The mock refuses a stored value that does not fit the field it is read into**, as every server does. The field stayed empty and nobody was told, or it got another value: 300 in an `int8` was 44, -1 in a `uint64` a large number, 7 in a `string` the character with that number. The error names the field and both types. **A test that was green by mistake can fail** (X1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#17-the-mock-reads-like-the-servers)).
- **The mock reads what every server reads**: a `*float64` into a `float64`, 2.0 into an integer, 1 into a `bool`, a `time.Time` into a `*timestamppb.Timestamp` and the other way round, a struct or a map into another struct. These fields stayed empty too (X2).

### Added

- `dbtest` has the test `Reads`: a field that is read into another type than it was written with, on every backend.

## A limit for answers over HTTP (unreleased)

### Added

- **`maxResponse=N` in the URI of a `*dephttp.HTTP`, or `dephttp.WithMaxResponse(n)`: the most bytes that `Request` reads of an answer.** One with more fails with the new `dephttp.ErrResponseTooLarge`, and its rest is not read. Off until it is set (W1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#16-a-limit-for-answers-over-http) recommends a value, [guide](docs/guides/http-client.md#large-answers)).

## Retries over HTTP (unreleased)

### Added

- **`dephttp.Retry(next, tries, backoff)`: the retries of `try=N` for an `http.Client` of your own.** It wraps any `http.RoundTripper` ([guide](docs/guides/http-client.md#retries-for-an-httpclient-of-your-own)).
- **`Retry-After` is respected** in a 502, 503 or 504 that is retried. When it is longer than the context, the `timeout` or 30s, the answer is returned at once (V2 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#15-retries-over-http)).
- `Download` is retried with `try=N`, like `Request`.

### Fixed

- **With `try=N`, a TLS handshake that fails, a proxy that cannot be reached and the timeout of a dialer are retried for every method.** Nothing was sent; only other dial errors counted as that (V1).
- **A POST is no longer sent again when the target of its redirect cannot be reached.** The request before the redirect was handled (V1).
- An answer that is dropped no longer holds up the retry when the rest of its body does not come.
- With a cookie jar, each retry sends the cookies once.

### Changed

- **`try=N` is at most 10, and `backoff` at least 1ms** (V3).

## Changes in one step (unreleased)

### Added

- **`database.AddToSet`, `database.Pull` and `database.Inc`: the server changes one member of a list, or a number.** They are values for `Update`, `UpdateOne` and `Repo.Patch` on every backend. Two replicas that each read a record, changed its list and wrote the list back lost one of the changes; these are part of the one statement of the update, so both are kept, also where the field has no value yet. The guide is [docs/guides/database.md](docs/guides/database.md#changes-in-one-step), and U1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#14-changes-in-one-step) says what to look for. With the option `compact` (MariaDB) the two for lists are refused.

### Fixed

- **A text in a list is stored as it is on PostgreSQL.** One with `&`, `<`, `>`, a line break or a tab was stored damaged (`R&D` as `Ru0026D`), and `Contains` did not find it. What is stored stays so until it is written again (U2).
- **The mock reads what an update has written with another type of number**: an `[]int` for an `[]int64`, a `1.5` for a `*float64`. The field read as empty.

### Changed

- **An update on SQL with a value that cannot be written fails**, and writes nothing. The field was left out, and the others were written (U3).

`dbtest` tests it on every backend (`Changes` and the four after it).

## When Redis does not answer (unreleased)

### Added

- **`timeout=3s` in the URI of a `*redis.Redis`** ends the wait for an answer with the new `redis.ErrNoAnswer`. A command waited for as long as its context lives, and for ever in one that has no end. An outage costs one wait, not one for each command: while Redis does not answer a `PING`, every other command fails at once. `redis.WithTimeout(client, d)` does the same for a client that is made in another way. Off until it is set (T1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#13-when-redis-does-not-answer), [guide](docs/guides/dependencies.md#when-redis-does-not-answer)).

## A caller that has gone (unreleased)

### Fixed

- **A call whose caller has gone is no longer logged as an ERROR.** A client that closes its page or gives up cancels the call, and the handler fails with whatever it makes of that: often `INTERNAL`, a 500, a 502 from a proxy. It ends as `CANCELED` now, on both ports and every protocol: INFO in the log, status 499 on the HTTP port, `Canceled` in the metrics, with the message of the handler's error (G1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#12-a-caller-that-has-gone)). Refusals and panics stay what they are.
- **A deadline that the caller has set is `DEADLINE_EXCEEDED` and a WARN**, whatever the handler makes of it. On the HTTP port it was an ERROR, on the gRPC port mostly `CANCELED` (G2).

## Closing a database (unreleased)

### Fixed

- **Closing a MongoDB database no longer races with the calls that are under way.** `Close` set the client to nil that every call reads. When a shutdown waits no longer for its handlers, a late query was a panic in place of an error, and so was a second `Close`. The client stays now, and the driver answers both (E1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#11-closing-a-database)).
- **A second `Close` of the Redis client does nothing**; it panicked. A service that closes a client itself closes it twice, because `dependencies.Init` registers the `Close` of every dependency for the shutdown (E2).
- **After `Close` every call on the mock fails**, as on a server. A write panicked, and a read found nothing (E3).

`dbtest` tests it on every backend (`Close`). One outside this module sets the new `Options.Open` for it.

## Connections in the PRE_STOP wait (unreleased)

### Fixed

- **A rolling update no longer loses requests on connections that clients keep.** When the `PRE_STOP` wait began, the server closed every HTTP/1.1 connection that was waiting for its next request. A request on its way to one of them failed although the server went on answering for the whole wait, and a client does not repeat a POST; a proxy in front answered 502 or 503. Such a connection stays open now, and the answer to its next request ends it (S1, S2 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#10-connections-while-the-server-stops)).

## Replacements (unreleased)

### Fixed

- **`Replace` on MongoDB replaces.** With one record it matched nothing and reported success, with a slice it panicked, and a failed write was reported as success. The record keeps its `project` now, and an index key that the record does not have is `InvalidArgument`.
- **A record with an empty list can be replaced on PostgreSQL.** A nil slice for an array column was sent as `null`, which PostgreSQL refuses (`malformed array literal`), so `Repo.Replace`, `ReplaceOne` and `Replace` failed for every record without labels, tags or the like. It is an empty array now. An empty slice of structs in a `jsonb` column stays a list; it became an object, which could not be read back.
- **The text of a `BulkError` of SQL**: `Error()` panicked, because only MongoDB sets `Err`. It says how many records failed and why the first did.

### Changed

- **`Replace` inserts nothing on the mock either**, as on SQL and MongoDB, and its count is how many of the records were there, on every backend. SQL counted every record it was given. One that already was what is written counts too, although MySQL, and MongoDB for a record with its `_id`, do not report it as changed: what the count says is missing can be inserted (R1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#9-replacements)).

`dbtest` tests replacements on every backend (`Replace`).

## The mock writes like the servers (unreleased)

### Fixed

- **An update on the mock with a struct no longer empties the fields it does not mean.** An empty field whose tag says `omitempty` was written as empty; PostgreSQL, MySQL, SQLite and MongoDB leave it as it is, and structs for partial updates are written for that. On an insert or a replacement such a field is not stored, as in a document of MongoDB: `Eq` with `""` or 0 does not find the record, `nil` does, and so do `Ne` and `Nin` with another value. Fields without the option are stored empty, as before. A field with the tag `json:"-"` is not stored; it was, and read back (M2 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#7-the-mock)).
- **A unique index on the mock holds for `Update`, `UpdateOne`, `Replace` and `ReplaceOne`**, not only for inserts: `AlreadyExists`, and nothing is changed (M3).
- **`Update` and `UpdateOne` on the mock take a `map[string]any`**, as the other backends do; they refused it (M4).

`dbtest` tests updates on every backend (`Updates`). The guide says now what each engine stores of an empty field, and what the count of an update is that changes nothing: [docs/guides/database.md](docs/guides/database.md#conditions-and-portability).

## Alternatives in conditions (unreleased)

### Added

- **`database.AnyOf(C{...}, C{...})`: at least one of the alternatives holds.** It is an element of a condition list like any other, on every backend and in every method, and in the filter of a `Repo`, where the fields of an alternative are checked and a page token belongs to it. Until now a service that needed OR left the interface: a statement of its own on SQL, a key `$or` on MongoDB, which neither the mock nor another engine knows. An alternative without a condition is left out and `AnyOf()` matches nothing, so a filter made of parts never becomes "every record". The guide is [docs/guides/database.md](docs/guides/database.md#conditions-and-portability); what to replace is C1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#8-conditions). A backend outside this module reads it with `CE.Alternatives`; `dbtest` has the test `AnyOf`.

### Fixed

- **Several conditions on one field are one condition for MongoDB** (`{rank: {$gt: 2, $lte: 5}}`, or `$and` where they cannot be joined). They were sent as a document that names the field twice, and what a server makes of that is not defined. The same holds for the position of `mongo.StreamQuery` beside a filter on the same field. `dbtest` tests it on every backend. Nothing to do (C2).

## The mock compares like the servers (unreleased)

### Fixed

- **`Lte` and `Gte` on the mock no longer find a record without a value in the field.** What could not be compared counted as equal, so a NULL was in both ranges, and so was every `*timestamppb.Timestamp`, which was not compared with a `time.Time` at all: "due before now" found what is due next year and what has no date, and a `Delete` with that condition removed it. PostgreSQL, MySQL, SQLite and MongoDB were not affected. A Timestamp is a time now, a pointer is what it points to, a value that has no order with the one of the condition is in no range, and a NULL sorts first. **What to do:** a test that passed because the mock found too much fails now; give its records the value they are looked for (M1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#7-the-mock)).

### Added

- `dbtest`: every backend is tested on fields without a value (`NoValue`). A database that keeps the tables of the suite gets the column `due_time` with the next run (`0003_due_time`). A backend outside this module that creates `dbtest_items` itself has to add it: a time that can be NULL.

## The value of a panic stays in the log (unreleased)

### Security

- **The error a caller gets for a panic no longer says what the handler panicked with.** The message was that value (`panic <value>` for a route that is no RPC), and it can be anything the handler knew: a row, a query, a path. It is `internal error` now, on every protocol; the code stays `INTERNAL`. The value is in the log line of the call, field `panic` (`error` for a route that is no RPC), next to `stack`. **What to do:** look for the value in the log, and for tests that compare the message. `apis.panicDetails: true` or `WithPanicDetails()` brings it back, for development (P1 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#6-panics)).

## Limits for request bodies (unreleased)

No exported identifier is removed or changed, only added, and an existing consumer builds unchanged. The rows are B1 to B6 in [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md#5-request-bodies); the guide is [docs/guides/request-bodies.md](docs/guides/request-bodies.md).

### Changed

- **A request body on the HTTP port may have 4 MiB; it was 32 MiB** (Connect, gRPC-Web, REST and auto-HTTP; for a stream, each message). That is what gRPC takes on its own port, so a method now has one limit on every port. A larger one fails with `RESOURCE_EXHAUSTED`. **What to do:** look for methods that take files or long lists in one message, and remember that `bytes` are a third longer in JSON. Give those a rule in `apis.bodyLimits.rules` with the size they need; `apis.maxRequestBodyBytes: 33554432` (or `WithMaxRequestBodyBytes(32 << 20)`) brings the old limit back for all methods. A service that sets the limit already is not affected (B1).
- A request that says it is larger than its limit is refused before it is read. The error carries a `google.rpc.ErrorInfo` with reason `REQUEST_BODY_TOO_LARGE`, so a client can tell it from a rate limit, which has the same code. Nothing to do (B2).
- Auto-HTTP routes (`WithAutoHTTP`) refuse a body above the limit with `RESOURCE_EXHAUSTED`. They used to cut it at the limit and report the rest as malformed JSON, `INVALID_ARGUMENT`. Nothing to do, unless a client looks for that error (B3).
- A gzip body is unpacked while it arrives, and a call does not keep the bytes of its request beside the decoded message. An error that a middleware's body reader returns with a status of its own keeps it; it was `INVALID_ARGUMENT` (B4).
- A form that is posted to a route for `GET`, which grpc-gateway reads itself and takes for the query parameters, has the limit of a request body too. Nothing to do, unless clients send forms above 4 MiB this way (B5).
- **A route of generated gateway code (`RegisterXxxHandlerServer` and the like) has the limit of its method too; it had none.** A message above it fails with HTTP `400`, the answer of generated handlers to a body they cannot read. **What to do:** if clients send larger messages to such a route, give its method or its URL path a rule, or raise `apis.maxRequestBodyBytes`. Client streams and handlers written by hand are as before (B6).

### Added

- **Limits per method**: `grpcmux.WithBodyLimits(grpcmux.BodyLimitConfig{...})` / `apis.bodyLimits`. `rules` set the limit of a method or service, or of the URL path of a route that is no RPC; `noAuthBytes` is the limit of methods exempt from authentication (with `inFlight` it is `freeBytes` unless set).
- **A bound for the bodies of all calls together**: `apis.bodyLimits.inFlight` (`grpcmux.InFlightBodies`), off by default. A body above `freeBytes` takes a place of its size from before it is read until the answer begins, one caller has a part of them, and who finds none within `wait` gets `UNAVAILABLE` with `RetryInfo` and `Retry-After`. `SetBodyLimitSubject` names the caller in a route with its own authentication.
- `tools/ip`: `NetworkOf`, how the rate limiter identifies an IPv6 client.

## Redis database in the path, no credentials in errors (unreleased)

### Security

- **An error about a dependency no longer contains its password.** `dependencies.Init`, `redis.New` and `mongo.New` printed the whole URI, and the parser quotes a URI that it refuses. The password and query parameters such as `password` and `token` now read `xxxxx`; of a URI that cannot be parsed only the scheme is left. `uri.Redact` and `uri.RedactError` do it for other callers. `errors.Is` and `errors.AsType` still see the original error, except for one of the parser, which becomes `uri.ErrInvalid`.

### Fixed

- **`?db=`, `client=`, `cache=`, `shuffle=` and `master=` of a Redis URI work.** They were documented, but the options of the locker are read from the same query, which refused them (`unmarshal to redis locker error field not found`), so the client did not start.
- **`redis://host:6379/3` uses database 3.** The path was ignored and the client silently used database 0. A value that is no number, or a path and a `?db=` that differ, is now an error at startup. **What to do:** look for a path in your Redis URIs. A deployment with `/3` has its keys in database 0 and starts with an empty database 3: remove the path to stay, or accept the empty one.

## Go 1.27.5, dependency refresh, Connect over WebSocket (`63d5933` to `f4f9f97`, 2026-12-17)

Unreleased. Commits: `63d5933` (toolchain and x/net), `2e79560` (dependencies), `be14155` (grpc-gateway v2.35.0), `e194635` (golangci-lint), `debec64` (idioms), `804799f` (Connect over WebSocket), `f4f9f97` (test contexts). No exported identifier is removed or changed, only added, and an existing consumer builds unchanged. The upgraded dependencies change behaviour in places; [docs/upgrades/2026-12.md](docs/upgrades/2026-12.md) lists every row (D1 to D6) with what to do.

### Security

- **The toolchain is pinned to go1.27.5** (`63d5933`). go1.27.4 carries six advisories that `govulncheck` reports as reachable from library code: GO-2026-7052 (HTTP/2 `ReverseProxy` trailers), GO-2026-7051 (IDNA processing in net/http), GO-2026-7049 (an HTTPS proxy HTTP/2 connection pooled under the target authority), GO-2026-7039 (mime/multipart), GO-2026-7038 (encoding/json decoding) and GO-2026-7037 (media type parsing). `golang.org/x/net` v0.65.0 carries the fixes for the first two, `golang.org/x/crypto` v0.62.0 clears GO-2026-5932 (not called). Build consumers with Go 1.27.5 or newer.
- `grpc-gateway` v2.35.0 (`be14155`): a Content-Type header full of continuation parameters cost about 62 bytes of allocations per header byte on every REST request.
- `mongo-driver` v2.11.0: CVE-2026-129934 (a secret quoted in a connection string parse error) and CVE-2026-129935 (NUL characters in `PLAIN` credentials). `mysql` v1.11.0: GHSA-9qjq-77h9-895w and GHSA-4v5x-9mc8-gr98. `grpc` v1.86.0: a stream context leak when an `InTapHandle` rejects an RPC (`2e79560`).
- **Query parameter values are not exported on HTTP server spans** (`2e79560`). `otelhttp` v0.73.0 starts recording the raw query string (`url.query`) and redacts only cloud signature parameters; the server overwrites the attribute so that it keeps the parameter names and replaces every value with `REDACTED`. Nothing to do (D1).

### Added

- **Connect streams over WebSocket** (`804799f`; connect-go v2.2.0, Connect RFC 008): `grpcmux.WithConnectWebSocket(grpcmux.WebSocketConfig{AllowedOrigins, AllowedHeaders})` / `apis.webSocket`, off by default. Browsers can then call client streaming and bidi streaming procedures of `gs.ConnectServer()` and of `RegisterConnectStreams`. Such a call is authenticated with the request headers of its first WebSocket message (a browser cannot set `Authorization` on the handshake), by the same AuthFunc and before any interceptor runs; cross-origin pages must be listed; `WithDrainStreams` ends open WebSocket streams with `UNAVAILABLE`. See [docs/guides/connectrpc.md](docs/guides/connectrpc.md#streams-from-the-browser-websocket). Also new: `mux.WithDeferredAuth`, `mux.AuthDeferred`, `mux.IncomingMetadataContext`.

### Changed

- On a server with a `HandleWebSocket` route, a WebSocket upgrade for a path without such a route goes through the normal handler chain (middleware, authentication, routing); it used to get 404 from the WebSocket mux. Nothing to do.
- Direct dependencies at their latest releases (`2e79560`, `be14155`): connect v2.2.0, grpc v1.86.0, grpc-gateway v2.35.0, mongo-driver v2.11.0, mysql v1.11.0, sarama v1.62.0, rueidis v1.0.81, otel v1.48.0, otelgrpc/otelhttp v0.73.0, protovalidate v1.4.1, modernc.org/sqlite v1.64.0, x/sync v0.25.0. No direct dependency has a new major version.
- REST requests are parsed as `protojson` parses a JSON body (grpc-gateway v2.35.0): zero-padded or `+`-prefixed numbers in query and path parameters are rejected with 400, FieldMask paths in query parameters arrive in snake_case, a `Grpc-Timeout` of zero fails with `DEADLINE_EXCEEDED`. Check clients that send such values (D6).
- Tracing: HTTP client spans are named after the method (`GET`, was `HTTP GET`); `otelgrpc` renames `rpc.response.status_code` to `rpc.status_code`; the OpenTelemetry HTTP body-size metrics are opt-in. Update trace queries and dashboards (D2 to D4).
- The MySQL driver needs MySQL 8.0 / MariaDB 10.11 or newer.
- CI and the scan use golangci-lint v2.16.0 (`e194635`).
- Tests take `t.Context()` instead of `context.Background()` where the context serves the test body (`f4f9f97`).
- Idioms (`debec64`): `strings.CutLast`, `slices.Sorted(maps.Keys(...))`, `slices.SortFunc`, `errors.AsType`, `synctest.Sleep`. No behaviour change.

## SQLite, tables from structs, counters (`8191ea0`, 2026-11-25)

Unreleased. One commit. It builds for an existing consumer unchanged; the entries under Changed and Fixed change
the behaviour of the counters, read "what to do" if you use `IncrCounter`, `DecrCounter` or `GetCounter`.

### Added

- **SQLite** as a `database.Database` backend: `sqlite:///abs/path.db`, `sqlite:rel/path.db`, `sqlite::memory:`.
  Blank-import `github.com/ti/common-go/dependencies/sql/sqlite`, which registers the scheme and links the
  driver (`modernc.org/sqlite`, pure Go, no cgo); programs that only use MySQL or PostgreSQL do not link it.
  Defaults: WAL, 5 s busy timeout, foreign keys on, immediate transactions. Times are stored as UTC text,
  slices, maps and structs as JSON text. See `dependencies/sql/README.md`, "SQLite".
- `migrate`: the dialect `migrate.SQLite` and `NNNN_name.sqlite.sql` files. On SQLite a run is one transaction.
- **Tables from structs**: `sql.CreateTableSQL(dialect, model, opts...)` and `(*sql.SQL).EnsureTable(ctx, model, opts...)`
  for PostgreSQL, MySQL and SQLite; the table is named after the struct, columns after the `json` tags, keys and
  indexes come from an optional `sql` tag, from options (`WithTableName`, `WithPrimaryKey`, `WithIndexes`,
  `WithColumnType`, `WithAutoID`, `WithProjectColumn`) or from a `database.Schema` (`WithSchema`).
  `sql.TableName`, `(*sql.SQL).Dialect`.
- `(*sql.SQL).EnsureCounterTable(ctx, table)`: the table the counters work on, on the three dialects.
- `dbtest`: the counter contract (`Counters`) and `dbtest.CounterTable`. **What to do** if you run `dbtest.Run`
  against a SQL backend of your own: create `dbtest_counters` first; `dbtest.Migrations` has it (`0002_counters`).

### Changed

- **One counter contract on every backend** (`docs/guides/database.md`, "Counters"). A counter that does not
  exist reads 0; the first increment of 1 yields `start` (a new counter becomes `start + count - 1`);
  `DecrCounter` does nothing to a counter that does not exist; a counter may reach zero and go below it and is
  never removed implicitly. What changed per backend:
  - MongoDB: `DecrCounter` no longer deletes a counter that reaches zero or less. Before, the next
    `IncrCounter` started over at `start`, and an increment made between the decrement and the delete was lost.
  - SQL: `GetCounter` of a counter that does not exist returns `0, nil` instead of `NotFound`.
  - mock: a new counter becomes `start + count - 1` (it was `start + count`), and `DecrCounter` of a counter
    that does not exist no longer creates it with a negative value.

  **What to do:** tests on the mock that assert the value after the first `IncrCounter` expect one less; code
  that relied on MongoDB removing a counter at zero, or on `NotFound` from the SQL `GetCounter`, must check the
  value instead.
- MySQL: a statement on a table that does not exist (error 1146) is `NotFound`, as on PostgreSQL, not `Unknown`.

### Fixed

- SQL: `IncrCounter` and `DecrCounter` did not work on PostgreSQL (MySQL syntax), and on every dialect they ran
  outside the transaction of a `WithTransaction` handle, so a rollback did not undo them.
- SQL: `IncrCounter` on a handle without a project failed when it had to create the counter (one placeholder
  too many).

### Deprecated

- `sql.GenerateScheme`, `sql.TransformScheme`: MySQL only, no keys or indexes. Use `CreateTableSQL` / `EnsureTable`.

## Client IP (`5ef0166`, 2026-11-19)

Unreleased. One commit. It changes which address a server behind a proxy logs and limits on; read "what to do".

### Security

- **The client IP could be chosen by the caller.** The `ip` field of the access log on both ports and the
  `ip` request-metadata key (the key of router-limit rules) were the left-most `X-Forwarded-For` entry,
  which is whatever the client sent. They are now the connection's peer, unless the peer is in
  `rateLimit.trustedProxies`; then the right-most `X-Forwarded-For` entry that is not itself a trusted proxy
  (`tools/ip.TrustedProxies`, the rule the rate limiter already used). No other header is read:
  `X-Real-IP`, `True-Client-IP`, `Forwarded`, `CloudFront-Viewer-Address` and `X-Envoy-External-Address`
  are ignored. With nothing configured, no header is trusted.
  **What to do:** behind a load balancer or gateway, set `rateLimit.trustedProxies` to the networks of the
  proxies that connect to the server (it may be set with `disabled: true`); otherwise `ip` is the proxy's
  address. The edge must also make the right-most entries its own: see the consumer's client-IP document
  (scaffold `docs/client-ip.md`).

### Added

- `grpcmux.ClientIP(ctx)`: the client IP of the current request, on either port.
- `mux.WithClientIP`, `ip.NewContextWithClientIP`, `ip.ClientIPFromContext`.

### Changed

- `rateLimit.trustedProxies` is validated at start-up and applied even when the limiter is disabled or has
  no rules; an entry that is not an address, a CIDR or `private` is an error.
- `X-Forwarded-For` is no longer added to a request that arrived without one.

### Deprecated

- `ip.GetIPFromHTTPRequest`: it returns the left-most entry. Use `grpcmux.ClientIP`.

## Platform capabilities (`af101ba` to `fd97b61`, 2026-11-18 to 2026-11-19)

Unreleased. Commits: `af101ba` (the feature commit), `1d615f6`, `35133b6`, `443a83f`, `fd97b61`. Nothing here breaks the build of an existing consumer; the entries under Security, Changed and Fixed that change behaviour say what to do.

### Security

- The toolchain is pinned to go1.27.4 (`443a83f`). go1.27.3 carries GO-2026-6859: an HTTP/1 server that uses `MaxBytesReader` or `MaxBytesHandler` can crash when its handler reads the body while writing the response header. Build consumers with Go 1.27.4 or newer.
- **A signed-in request could answer `Internal` from the metrics interceptor** (`fd97b61`). The Prometheus exemplar was built from every request-metadata field (`client_id`, `user_id`, `device_id`, `request_id`) plus the trace id, with no regard for the client library's limit of 128 runes over all label names and values; `AddWithExemplar` panics beyond it, and also on a value that is not valid UTF-8. Four ordinary identifiers and a trace id already exceed the limit, and `device_id` / `request_id` come from request headers, so any caller could trigger it with one long header. The exemplar is now bounded (`grpcmux/exemplar.go`): the trace id first, then each field only if it fits whole; oversized and invalid values are left out. Server and client interceptors share the rule. Nothing to do but bump; it affects every server with a metrics address since exemplars exist, most visibly with tracing on.
- `/debug/**` served `http.DefaultServeMux` (pprof, expvar) on the HTTP port of every server, without authentication when there was no AuthFunc or one that admits everyone (guest mode). It is now off unless `WithDebugHandlers(true)` / `debugHandlers: true`. A service that uses `/debug/pprof` through the HTTP port enables it, after checking that its AuthFunc rejects strangers ([server-platform.md](docs/upgrades/server-platform.md) S8).
- `dependencies/sql`: identifiers taken from the caller (table names, condition, update, sort and select keys) were pasted into the statement between backticks, and the project of a `GetDatabase` view, the key of `GetCounter` and the value of a `-key[*].sub` update were pasted in as text, so a name or project that came from a request could inject SQL. Identifiers must now match a strict grammar (letters, digits, underscores, the documented JSON key forms, `schema.table`) or the call fails with `InvalidArgument` before a statement is built; the three values are bound parameters. Rename columns or tables that use other characters, or query them through `(*sql.SQL).QueryContext`; keep validating request-supplied field names against an allow-list ([2026-Q4-storage.md](docs/upgrades/2026-Q4-storage.md) S10).
- gRPC port: validation ran before authentication, so an unauthenticated caller learned whether its request was valid. Auth and authz now run first. Update tests that expected `INVALID_ARGUMENT` from an unauthenticated invalid call; they get `UNAUTHENTICATED` ([server-platform.md](docs/upgrades/server-platform.md) S1).
- `X-HTTP-Method-Override` could turn any request, including a GET, into any method. It is now honored on POST only and for GET/PUT/PATCH/DELETE only, matched case-insensitively. Clients that tunnel through POST are unaffected; `WithoutMethodOverride()` turns it off.
- Every HEAD request was answered with an empty `200` by the CORS step, whatever the path, without authentication or a log line (see Changed for what a HEAD answers now).
- `redis.RateLimitN`'s fallback while Redis is down refilled "period in seconds" tokens per second instead of `limit` per `period` (1000 per 10 minutes became 600 per second), so an outage lifted the limits in practice. It now enforces the configured limit. Nothing to do.

### Changed

Behaviour of existing code, without opting in to anything.

- Interceptor order on the gRPC port is: rate-limit rules keyed by IP (`WithRateLimit`), auth, authz, validation (protovalidate, then generated `Validate()`), metrics, access log, `WithLimiter`, rate-limit rules keyed by subject, drain hook, deadlines (`WithTimeouts`, unary only), custom interceptors, recovery. Validation used to come first.
- Streams on `gs.ConnectServer()` (Connect, gRPC-Web, gRPC on the HTTP port) ran no interceptors: no protovalidate, no `grpc_server_*` metrics, no custom stream interceptors. They now run the same chain as on the gRPC port, and `grpc.SetHeader`/`SetTrailer` in connect-go unary handlers reach the client (they were dropped). Stream requests over Connect / gRPC-Web are now validated and counted in `grpc_server_*`; check that custom stream interceptors do not assume a real gRPC transport (no TLS `AuthInfo`). `WithoutHTTPInterceptors()` / `disableHTTPInterceptors: true` turns the chain off for unary calls and streams alike ([server-platform.md](docs/upgrades/server-platform.md) S2, S3).
- A HEAD is served as the GET it mirrors, without a body: the GET's status and headers on gateway, REST and `Handle` routes and on `/healthz`, `/readyz`, `/favicon.ico`; the auth error on a protected route; what an unrouted GET answers on an unrouted path; `405` with `Allow` on RPC paths. Handlers see `GET`; `mux.IsHead(r)` tells the difference, and the access log still says `HEAD`. Monitors that sent HEAD to a protected route without credentials now get `401`, and `405` on an RPC path: point them at `/healthz` or `/readyz` ([table](docs/upgrades/server-platform.md), S13).
- `grpc.health.v1`: a service name that is not registered answers `NOT_FOUND` from `Check` and `SERVICE_UNKNOWN` from `Watch` (every name answered `SERVING`); `List` returns the empty name and each registered service (it returned one entry, `*`); an open `Watch` stream ends with `UNAVAILABLE` when the server drains instead of holding the shutdown until the deadline. Kubernetes `grpc` probes without `service:` are unaffected; a probe or client that sets a service name must use a registered one or the empty name ([server-platform.md](docs/upgrades/server-platform.md) S4).
- CORS: the allowed request headers include `X-Grpc-Web`, `X-User-Agent` and the Connect/gRPC encoding headers, and `Access-Control-Expose-Headers` is always sent for allowed origins with a built-in list (`Grpc-Status`, `Grpc-Message`, `Grpc-Status-Details-Bin`, the encoding headers, `X-Request-Id`), so cross-origin gRPC-Web clients work. `CORSConfig.ExposeHeaders` adds to that list (it used to be the whole list), and `CORSConfig` has YAML tags (`disabled`, `allowedOrigins`, `allowedHeaders`, `exposeHeaders`). Nothing to do.
- Access log: a request rejected by the AuthFunc is logged with the HTTP status the client received (`403` for `PERMISSION_DENIED`, ...) plus `code` and `error`; the line always said `status: 401` and had no error. Update alerts that counted `status=401` as "all auth failures" ([server-platform.md](docs/upgrades/server-platform.md) S6).
- Tracing (`tracing: true`): no server spans for `/healthz`, `/readyz`, `/favicon.ico` and `grpc.health.v1.Health`, and request log lines on the HTTP and gRPC paths gain `trace_id` and `span_id` when a TracerProvider is installed. If you inject `trace_id` / `span_id` into the request logger yourself, delete that code when you bump: both would write the keys and the JSON line would contain them twice ([server-platform.md](docs/upgrades/server-platform.md) S10, 3.5).
- `config.Init` live reload works on a private copy of the config (see Fixed). A reload assigns only the top-level fields whose value changed, each as a new value, so a map, slice or pointer you kept from the struct is not updated in place: read it from the struct again, under the new `config.RLock()` / `config.RUnlock()`. Dependency fields are never touched by a reload. `config.Binder()` is bound to the private copy: its hooks keep working, but `Binder().Save` writes the copy, not edits you made to your struct ([server-platform.md](docs/upgrades/server-platform.md) S15).
- `log.SetLevel` trims surrounding whitespace and accepts `warning` for `warn`; `log.level` in the config is optional (see Fixed). Workarounds that pre-set `Log.Level` before `config.Init` can go.
- `graceful`, all in [background-work.md](docs/upgrades/background-work.md):
  - The shared deadline (`GRACEFUL_TIMEOUT`, default 6m) is enforced. A closer still running 2s after it is abandoned with an error log, and every closer that starts after the deadline gets only those 2s with an expired context. Before, each closer ran to completion. Make closers honor their context, and check that `PRE_STOP` + request drain + background grace + what the dependency closers need fits into `GRACEFUL_TIMEOUT`; raise it (and `terminationGracePeriodSeconds`) if a late closer legitimately needs more.
  - A panicking closer is recovered and logged and the remaining closers run. If you relied on the crash for a non-zero exit code, return an error instead.
  - Closers run in their own goroutine (one at a time, still last-in first-out). Matters only to a closer that depended on running on the goroutine that called `graceful.Start`.
  - A closer registered with `AddCloser` while the shutdown is running is run by that shutdown (it was never run).
  - `Close()` stops every running `Start`/`Run` (it woke only one), and a `Close()` issued after some `Start` has already shut down and while none is running is dropped (it stayed pending and made the next `Start` return immediately). With several `Start`s shutting down at once, the later ones wait until the closers have run. In tests that start more than one server per process, call `graceful.Close()` only after the server is known to run (wait for `/readyz`) or cancel its context; `go gs.Start(); defer graceful.Close()` without waiting can lose the `Close`. Production processes have one lifecycle and are not affected.
- `dependencies/sql` and `dependencies/mongo` behaviour, all in [2026-Q4-storage.md](docs/upgrades/2026-Q4-storage.md):
  - SQL times are written with microseconds, and on PostgreSQL with the UTC offset of the `loc` zone; conditions, `database.D` updates and `sql.TransformSQLArgs` format times the same way. A column without fractional precision (`datetime`, `timestamp(0)`) now rounds where it received a truncated value; truncate in the application if that matters (S2, S12).
  - Error codes: MySQL duplicate key is `AlreadyExists` (was `Unknown`); deadlock, lock-wait timeout, serialization failure and MongoDB write conflicts are `Aborted`; a context deadline is `DeadlineExceeded`; the SQL `NotFound` message is "record not found" (was empty); `StartTransaction` failures are gRPC status errors (they were raw driver errors, so `errors.Is` against a driver error no longer matches). Replace checks on MySQL error text or `codes.Unknown` with `database.IsAlreadyExists` / `database.IsConflict` (S5).
  - SQL `Update`, `UpdateOne` and `Delete` with no condition and no project return `InvalidArgument`, as do `Update`, `UpdateOne` and `ReplaceOne` with no column to set, and `In`/`Nin` with a value that is not a slice (it panicked). All of these were engine syntax errors before. An empty `In` is false and an empty `Nin` true. To delete everything on SQL, pass a condition that is always true or run the statement yourself (S6, S11).
  - MongoDB transactions are real and need a replica set or mongos; on a standalone server the first operation in a transaction fails (S4).
  - Mock: `Eq`, `Ne`, `In` compare times as instants, numbers by value and named types like their underlying type; `Lt`/`Gt` and sorting work for times, bools and mixed numeric types; `Rollback` restores the whole mock to its state at `StartTransaction`. Tests that passed because a condition silently did not match may now see the rows (S7, S8).
- `tools/routerlimit`: a request limited by `routerlimit.NewHandler` now carries `Retry-After`. Rules, keys and fixed-window semantics are unchanged.
- `grpcmux.Server.Start` logs a server that failed to start or serve at error level (was warn). It still exits 0; use the new `Run()` to exit non-zero.
- Module graph: `go.opentelemetry.io/otel/sdk` and the OTLP trace exporters (gRPC and HTTP) are new dependencies of the library module, linked into a binary only if it imports `github.com/ti/common-go/tracing`. Run `go mod tidy`.
- New Prometheus collectors on the default registry: `db_client_operation_duration_seconds` the first time a `database.Repo` is used, the `background_*` series the first time package `background` is used, and `ratelimit_requests_total` / `ratelimit_store_errors_total` when a limiter is configured. Nothing to do unless a metric of the same name is already registered with other labels.

### Fixed

- `config.Init` data race (`1d615f6`, found by `go test -race` in a consumer): the file watcher was given the caller's struct, so it re-read and rewrote the whole struct, dependency fields included, while `Init` was still setting them and later while handlers used them (it also JSON-encoded and deep-compared the live dependency clients on every change). The watcher now works on a private copy. It never touches the caller's struct before `Init` returns, never reads or writes dependency fields, and on a change assigns only the top-level fields that changed, as fresh values, under a lock that the new `config.RLock()` / `config.RUnlock()` take for readers of hot-reloaded fields. `Init` now returns an error for a config that is not a pointer to a struct (it panicked).
- REST `PATCH` (`35133b6`): a JSON body member the message does not declare is ignored and left out of the derived update mask, at any depth, instead of failing the request with 400 (also when an explicit `update_mask` was given). Unknown members were already ignored in every other JSON body, so a newer client can now `PATCH` an older server.
- `log.SetLevel` panicked on an empty or unknown level name, so `config.Init` crashed at startup when the config struct had a `Log` field and the file no `log.level`, and a typo in a hot-reloaded level killed the process. The level is now optional; an unknown name is an error from `config.Init` and a logged no-op on reload.
- `config.Init` with a `Log` field that has no string `Level` panicked; it is now ignored. `Log` may be a pointer (left nil when the source has no `log` key) and `Level` a named string type; both are applied at startup and on reload.
- With `logBody`, POST/PATCH bodies over about 1 MB on gateway/REST routes were truncated before the handler read them; the handler now always gets the whole body.
- `graceful`: a panicking closer crashed the process mid-shutdown and skipped the remaining closers; a closer that ignored its context blocked the others forever. Panics are now recovered and logged, and a closer still running 2s after the shared deadline is abandoned so that the rest run.
- `graceful.Close()` called after a `Start` had already shut down stayed pending and made the next `Start` in the process exit immediately; with two `Start`s running, one `Close` stopped only one of them. `Close` now wakes every running `Start` and is ignored when none is running after a shutdown.
- `async.Future.Async` crashed the process (`reflect.Value.Set on zero Value` in the errgroup goroutine) when the function returned a nil pointer with a nil error; the result now keeps its zero value. The returned pointer is never nil, so a "not found" result is the zero value.
- Rate limiting ([docs/upgrades/rest-and-rate-limiting.md](docs/upgrades/rest-and-rate-limiting.md)): `redis.RateLimitN`'s fallback had a data race (and the wrong refill rate, see Security); `routerlimit`'s default in-memory store admitted more than the quota under concurrency and never dropped a key; `redisrate.Limiter` divided by zero for periods below one second; `ratelimit.RateLimiter.Allow` was not atomic.
- Storage layer, verified against PostgreSQL 17, MySQL 8.4 and MongoDB 8 ([docs/upgrades/2026-Q4-storage.md](docs/upgrades/2026-Q4-storage.md)):
  - `dependencies/mongo`: `Lt`/`Lte`/`Gt`/`Gte` conditions were silently treated as equality, so queries that use them now return the intended rows, and workarounds that put raw operators in the value (`bson.M{"$gt": x}`) keep working and can be simplified; transactions never started (writes were applied immediately, `Commit`/`Rollback` failed); `Commit` and `Rollback` use a context detached from the request, so rolling back after a cancelled request reaches the server; `Find` accepts `*[]T`.
  - `dependencies/sql`: times were truncated to whole seconds on write; reads on a transaction handle ran outside the transaction, and reading a time column there panicked; `Exist` needed an `_id` column; reads without a condition were a syntax error; bulk `Replace` ignored its index keys; MySQL duplicate keys were `Unknown` instead of `AlreadyExists`; MySQL times with fractional seconds read without `parseTime` were silently zero; `Find` accepts `*[]T` and a wrong result type is `InvalidArgument` instead of a panic.
  - Mock: `Find` rejected `*[]*T`; times and mixed numeric types did not compare; `Rollback` kept the writes; a stored nil panicked on read.
  - `query.PageQuery`/`StreamQuery` rejected a `*database.DB` dependency field.

### Added

- `grpcmux.Server.Run()` and `graceful.Run()`: like `Start`, but return the error of the server that failed to start or serve, so `main` can exit non-zero. With `Start` a process whose listener could not bind shut down and exited 0.
- Drain hook ([guide](docs/guides/server.md#long-lived-streams-and-the-drain), [upgrade note](docs/upgrades/server-platform.md)): `grpcmux.Draining(ctx)` / `gs.Draining()` signal when the server begins to drain (after `PRE_STOP`), and `WithDrainStreams(grace)` / `drainStreams`, `drainStreamsGrace` ends open streams with `UNAVAILABLE "server is draining"` (`grpcmux.ErrServerDraining`) as a regular end of stream on gRPC, Connect and gRPC-Web, instead of holding the shutdown until `GRACEFUL_TIMEOUT`. `graceful.Draining()` fires at the same moment. Off by default: without it, open streams still hold the shutdown.
- `grpcmux.RegisterConnectStreams`: streaming methods on the HTTP port (Connect, gRPC-Web, gRPC) from the generated gRPC handlers, without connect-go codegen.
- `WithReflection()` / `reflection`: gRPC server reflection (v1 and v1alpha) on the gRPC port and through the HTTP port; authenticated like any method, `ReflectionMethods` to exempt it.
- `WithNoAuthMethods` / `noAuthMethods`: exact and whole-service auth exemptions (`/pkg.Service/Method`, `/pkg.Service/*`); `mux.MatchPath`. `WithNoAuthPrefixes` keeps its prefix semantics; review existing prefixes for methods they exempt by accident ([server-platform.md](docs/upgrades/server-platform.md) 3.2).
- `WithProtocolErrors()` / `protocolErrors`: auth failures and recovered panics on Connect streams, gRPC and gRPC-Web calls are answered in that protocol instead of an HTTP 401 JSON body.
- `WithoutQueryAccessToken()`, `WithoutMethodOverride()`, `WithDebugHandlers(bool)` and their config keys (`disableQueryAccessToken`, `disableMethodOverride`, `debugHandlers`).
- Package `tracing` ([guide](docs/guides/tracing.md)): `tracing.Init` installs a TracerProvider with an OTLP exporter (gRPC or HTTP), sampler and resource from the standard `OTEL_*` environment, drops health-probe spans and flushes on shutdown; `tracing.Enabled`, `tracing.IsProbeSpan`. With `tracing: true` request log lines carry `trace_id` and `span_id` on the HTTP and gRPC paths (`mux.TraceFields`), and probes create no spans.
- `log.TrySetLevel`, `log.ParseLevel`, `log.Level`, `log.SetOutput`.
- REST from annotations ([guide](docs/guides/rest.md), [upgrade note](docs/upgrades/rest-and-rate-limiting.md)): `grpcmux.WithREST()` / `rest: true` serves every registered method that has a `google.api.http` annotation as a REST route, built from the descriptors at registration: no generated gateway code, no per-service call. Path, query, body, `response_body`, PATCH field masks and `additional_bindings` as in grpc-gateway; the HTTP bridges' interceptor chain; auth exemptions, rate limits and the log action by RPC name; server streaming as newline-delimited JSON. Opting in changes three things on that server: an unrouted path answers HTTP 404 (it answers 200 with a `not_found` body otherwise), so point monitors that expect 200 from `/` at `/healthz`; error `details` are typed on the whole HTTP port, so tell published REST clients that decode `details` strictly; the access log's `action` of a REST call is the RPC's full method instead of the first two path segments. The examples generate their OpenAPI document with pinned buf plugins, in the server's JSON naming, and test it against the served routes.
- `grpcmux.WithTypedErrorDetails()` / `typedErrorDetails` (and `mux.WithTypedErrorDetails`): each `details` entry of a JSON error body carries `"@type"`, so a client can find the `google.rpc.ErrorInfo` among them as it can in a Connect error. Off by default: the default body is unchanged, byte for byte. Implied by `WithREST`.
- Declarative rate limiting ([guide](docs/guides/rate-limiting.md)): `grpcmux.WithRateLimit` / `rateLimit` with a default and per-method or per-service rules (rate, burst), keyed by authenticated subject with fallback to the client IP (`WithRateLimitSubject` for another identity), or by IP before authentication for public methods; token buckets (GCRA) in memory or, with `WithRateLimitStore(redis.RateLimiter())`, in Redis so limits hold across replicas (falling back to memory during an outage). A limited call is `RESOURCE_EXHAUSTED` with `google.rpc.RetryInfo` and `ErrorInfo` details in each protocol's own form (HTTP 429 + `Retry-After` for REST and Connect unary), counted once per request and once per stream; metrics `ratelimit_requests_total` and `ratelimit_store_errors_total`. The Redis script is one file (`tools/ratelimit/gcra.lua`) and the algorithm is pinned by language-neutral cases (`tools/ratelimit/testdata/gcra_cases.json`), for backends in other languages. The client IP is the connection's peer unless `trustedProxies` names the proxies whose `X-Forwarded-For` is believed (`tools/ip.TrustedProxies`, `ParseTrustedProxies`; nobody by default), and IPv6 clients are limited per /64 (`ipv6Prefix`). Behind an L7 proxy, set `trustedProxies` or all clients share one bucket. `WithLimiter` / `routerlimit` is independent and not deprecated; do not run both on the same traffic.
- `grpcmux.WithTimeouts` / `timeouts`: server-side deadlines for unary calls per method or service on every protocol; streams are never bounded.
- `mux.WithRouteResolver`, `mux.WithPreAuth`, `mux.WithNotFoundStatus`: the hooks grpcmux uses for REST, rate limiting and the 404.
- `ratelimit.RateLimiter.Stop()` ends its eviction goroutine; call it on limiters that are created and dropped at run time.
- Package `background` for work that outlives the request ([guide](docs/guides/background-work.md), [upgrade note](docs/upgrades/background-work.md)): `Go` (supervised goroutine: panic recovery with stack and metric, context detached from the request and cancelled at shutdown, trace link to the request), `Loop` (runs until shutdown, restarted with backoff), `Every` (jitter, no overlap, optional single runner across replicas through a `Locker`), and `Queue` (bounded in-process job queue: status, progress, `Watch` for streaming RPCs, cancel, retries with backoff for `Retryable` errors, per-attempt timeout, idempotent submission by key, explicit overflow). Jobs are in memory by default; `Store` is the seam for a durable store, with lease-based recovery (`LeaseTTL`, `RestartFail`/`RestartRequeue`) and a conformance test in `background/storetest`. Example: `examples/internal/reportservice` (start + watch RPCs). `terminationGracePeriodSeconds` must also cover the background grace period (default 10s).
- `graceful.Draining()`, `IsDraining()`, `Drain()`, `DeferDrain()`: a process-wide "stop taking new work" signal that background work and servers share. With a grpcmux server it fires when the server begins to drain, after the `PRE_STOP` wait; without one, when shutdown is requested. `DeferDrain` returns its release function and is tied to the closer registered before it. `graceful.AddWorkCloser`: closers of background work that run after the servers have stopped serving and before the dependency closers, whatever the registration order (so a queue or runner first used inside a request handler is not shut down during `PRE_STOP`).
- `async.Future.Limit(n)` bounds a Future's concurrency.
- Repository layer on `dependencies/database` ([guide](docs/guides/database.md#repositories), worked example `examples/internal/notestore`):
  - `database.Collection[T]` / `Repo[T]` (`database.NewCollection`): typed get/create/replace/patch/delete/list per entity; `Scope(owner)` restricts every operation to one owner or tenant and `Unscoped()` is the explicit exception.
  - Optimistic concurrency: `Replace`/`Patch`/`Delete` compare-and-swap on a version field in one statement; a stale version is `database.IsConflict` (gRPC `ABORTED`).
  - Keyset paging: `Repo.List` with opaque, sealed page tokens bound to the query (AIP-158), `Repo.ListAfter` and `database.FindAfter`, identical on SQL, MongoDB and the mock; `database.Contains` for array membership.
  - `dependencies/sql/migrate` and `(*sql.SQL).Migrate`: embedded forward-only migrations with checksums and a cross-replica lock; `database.EnsureIndexes` for MongoDB, the mock (unique constraints) and SQL.
  - `database.Transact`, `database.HealthCheck` (for `grpcmux.AddHealthChecker`), `database.IsConflict`, and a span plus the `db_client_operation_duration_seconds` histogram per repository operation.
  - `dependencies/database/dbtest`: the conformance suite all four backends pass; real engines run with `TEST_POSTGRES_URI`, `TEST_MYSQL_URI`, `TEST_MONGODB_URI`.

### Removed

- `examples/gen/go/example/user/v1/user.pb.gw.go`: the example serves REST with `WithREST` and no longer generates gateway code. The library still works with generated gateways.

## OIDC relying party (`1247dd8` to `80d3e63`, 2026-11-06 to 2026-11-16)

Unreleased. Commits: `1247dd8`, `66d306a`, `0eafc30`, `9b6736f`, and two documentation commits (`3b1246e`, `80d3e63`).

### Added

- `dependencies/oidc` (from the scaffold project): OIDC relying party configured by an `oidc://` URI ([guide](docs/guides/oidc.md)). It covers discovery, JWKS with rotation, RS256 validation, claim access rules (`groups=a%20b`, dotted paths, AND/OR), OAuth exchange/authorization/logout URLs, `net/http` middleware, and `Provider.AuthFunc()` for grpcmux. With `AuthFunc`, the claims go into the context and `user_id`/`client_id`/`project_id` go into the logs; a nil provider means auth is off. `WithLazyDiscovery(ttl)` and `Provider.Discover` are for issuers that are unreachable at startup (for example, the service itself), with TTL refetch and a stale-cache fallback. The default stays eager and fails closed.

### Changed

- **Breaking**, within this section (`0eafc30`): `dependencies/oidc` access rules no longer alias `group` and `groups`. A rule reads exactly the claim it names, so `groups=labs%20admin` reads only the `groups` claim; rename `group=` rules to `groups=` for issuers (account.nx.run, Cognito, Keycloak) that emit `groups`. `Claims.AllGroups` is removed; use `Claims.Groups` or `Claims.Strings("groups")`. Only consumers pinned to `1247dd8` or `66d306a` ever had the alias.
- `AGENTS.md` is the agent entry file; `CLAUDE.md` points to it.

### Fixed

- `grpcmux/mux` (`9b6736f`): the response writer the interceptor wraps around a request has `Unwrap`, so `http.ResponseController` reaches `SetWriteDeadline` / `SetReadDeadline`. Without it a streaming handler could not bound a write to a peer that stopped reading.
- Mock database (`9b6736f`): `Find`, `FindOne`, `FindRows`, `Exist` and `Count` created the table on first touch while holding only the read lock, a data race between two concurrent readers of a table nobody had written yet. Reads never create tables now.

## 2026-Q4 modernization (`d1943b1` to `299d0fc`, 2026-11-05)

Unreleased. Seventeen commits, all dated 2026-11-05. Upgrade guide: [docs/upgrades/2026-Q4.md](docs/upgrades/2026-Q4.md); its section 2 (B1 to B13) is the list of what a consumer must check, and its section 3 the Kubernetes settings that make the drain work.

### Security

- Fixed 10 vulnerabilities reachable from library code by upgrading grpc (GO-2026-6061, -6348, -6443), x/net (GO-2026-6603, -6610, -6611, -6612, -6617), x/text (GO-2026-5970) and the toolchain to go1.27.3 (crypto/x509, GO-2026-6809). mongo-driver v2.9.3 also includes fixes for CVE-2026-81521, -88031, -107324 and -107325. Bump and run `govulncheck` on the consumer.

### Fixed

- **Graceful shutdown never ran**: `graceful.Start` installed its signal handler only after every server had returned, so SIGTERM killed the process with no health flip, no `PRE_STOP` wait, no drain and no closers. The drain now happens, so configure it: `terminationGracePeriodSeconds` > `PRE_STOP` + the longest request, and readiness on `/readyz` or gRPC health ([2026-Q4.md](docs/upgrades/2026-Q4.md) section 3).
- Data race in `graceful.AddCloser` during concurrent dependency initialization.
- `dependencies/http`: `?proxy=` mutated the process-global `http.DefaultTransport`. A client passed with `WithHTTPClient` was mutated too. `?tracing=true` never wrapped the transport. `WithProxy(ctx)` built a new transport, and leaked its connections, on every request. If other clients relied (unknowingly) on one client's proxy, give them their own `?proxy=`; `WithHTTPClient(&http.Client{})` now opts out of the tuned transport, so drop it unless you need a custom one (B7).
- gRPC client: any URI scheme ending in "s" (including `dns://`) enabled TLS; `dns:///host` targets were empty. TLS is now used only for `secure=true`, `https://` or `grpcs://`. If a `dns://` target relied on the implied TLS, add `?secure=true` (B3).
- `Server.Conn()` (in-memory connection) only reached the health service.
- A second `NewServer` or `NewClientConn` with metrics in the same process panicked on duplicate Prometheus registration; client exemplar labels were dropped.
- An empty metrics address bound port 80 instead of disabling the metrics listener; the metrics server was never shut down.
- REST error responses copied raw gRPC trailers (binary `grpc-status-details-bin`) into HTTP headers, which HTTP/1.1 clients rejected as malformed. Header and trailer metadata now pass the same filter as on success (`x-*` and standard names). Nothing to do unless a client read `Grpc-Trailer-*` headers (B11).
- JSON for caller-owned types (HTTP client bodies, mqlru, SQL params, Mongo page results, codecs) silently changed to json/v2 semantics (case-sensitive fields, `[]` for nil) in `c9386fc`; restored v1 semantics. Revert workarounds added for the json/v2 behaviour (B8).
- `chainUnaryInterceptors` broke interceptors that call the handler more than once; the in-memory listener raced and blocked after Close.
- Mock database: errors had no gRPC code, and `FindRows` decoded to `map[string]any` instead of the requested type. Tests that expected `codes.Unknown` from the mock now see the real code, and `map[string]any` handling written for the mock can go (B9, B10).
- `routerlimit.UnaryServerInterceptor`/`StreamServerInterceptor` panicked without a `PersistenceFn`; they now default to the in-memory store like the HTTP middleware.
- `log.Fatal` dropped the logger's fields (it used the standard library logger). It now writes a JSON error line with `fatal: true` and exits 1.
- `dependencies/sql`: `log=` was ignored, and package options were left in the driver DSN unless another option was set. An invalid `log=` value is now an error from `Init`. `Init` pings with its context.

### Added

- Interceptor parity: the unary interceptor chain (protovalidate, PGV, authz, metrics, custom interceptors, recovery) runs on the ConnectRPC bridge, auto-HTTP routes and connect-go v2 handlers; `WithoutHTTPInterceptors()` / `disableHTTPInterceptors` opts out. Requests that skipped validation over Connect/HTTP are now validated, and Connect and auto-HTTP calls appear in the `grpc_server_*` series; check that custom unary interceptors do not assume a real gRPC transport (B2). The `WithLimiter` rate limiter is not part of the chain on the HTTP port: HTTP traffic is limited by `routerlimit.NewHandler`, so each Connect call is counted once.
- protovalidate (`buf.validate`) enforcement on every protocol, answering `INVALID_ARGUMENT` with violation details; generated `Validate()` methods from protoc-gen-validate are still honored. Hand-written `req.Validate()` calls in handlers become redundant.
- Connect bridge: gzip, `Connect-Timeout-Ms`, protocol-version check, GET for `NO_SIDE_EFFECTS` methods, error details, header/trailer metadata, 415 for streaming content types, `WithMaxRequestBodyBytes` / `maxRequestBodyBytes` (default 32 MiB).
- `Server.ConnectServer()`: connect-go v2 `connect.Server` mounted on the HTTP port (Connect, gRPC-Web, gRPC), with the interceptor chain and gRPC-status-to-`connect.Error` conversion.
- `/readyz` (readiness, follows drain and health checkers); `/healthz` stays liveness. gRPC health is `NOT_SERVING` until the server serves and during the drain. Point load-balancer health checks at `/readyz`.
- Server options: `WithHTTPTimeouts`, `WithMaxConcurrentStreams`, `WithKeepalive` (default enforcement accepts 10s pings).
- gRPC client URI options: `keepalive=`, `waitForReady=`, `retryPolicy=native`; `loadBalancingConfig` service config; `unix://` targets.
- HTTP client: tuned per-client transport, `maxIdlePerHost=`, `idleTimeout=`, `h2c=`, `backoff=`, `retryNonIdempotent=`.
- `async.Future.Go`; `database.IsNotFound` / `IsAlreadyExists`; `graceful` `GRACEFUL_TIMEOUT`.
- `examples/` module (UserService on all protocols with streaming, protovalidate, AIP-193 errors, Kubernetes and Envoy manifests, browser client) and `docs/guides/`.
- CI (tidy, build, vet, race tests, golangci-lint v2.15.0, `go fix -diff`, govulncheck, examples, English-only check), tracked `go.sum` (it was gitignored), quarterly maintenance playbook and scan script.

### Changed

- **Breaking:** `WithConnectOptions` (connect-go v1) removed; use `gs.ConnectServer()` with connect-go v2 generated code (`connect-go-v2-migrate` rewrites handlers, B1). `RegisterConnectHandler` still mounts any `http.Handler`, including v1 handlers, without the interceptor chain. connect-go v1 is no longer a dependency. Services that only use `RegisterConnectService` need no change.
- `dependencies/http` retries: `try=N` retries with jittered exponential backoff (`backoff=`, default 100ms) and honors the context; 502/503/504 and dial errors are retried; non-idempotent requests (POST, PATCH) are retried only after dial errors, with an `Idempotency-Key` header, or with `retryNonIdempotent=true`. Before, every error was retried immediately, POST included, and 5xx never. If a POST endpoint relied on blind retries, send an `Idempotency-Key` or add `retryNonIdempotent=true` to the URI (B6).
- HTTP/2 on the HTTP port uses only the standard library (`http.Protocols`, `http.HTTP2Config`); `golang.org/x/net/http2` is no longer used by the server.
- `PRE_STOP=0` means no wait (was 1 minute); values over 5 minutes are capped (were reset to 1 minute). Matters only if you set either (B5).
- `graceful.Start` handles signals in any goroutine, returns after shutdown, and shuts down when a server fails to start; closers run last-in first-out, once, and share one deadline. Code after `gs.Start()` in `main` now runs at exit: keep it short or remove it (B4).
- HTTP client metrics drop the query string from the path label. Update dashboards or alerts that matched on query strings (B12).
- All dependencies upgraded (grpc v1.85, grpc-gateway v2.33, OpenTelemetry v1.47, mongo-driver v2.9.3, sarama v1.61, prometheus client v1.25, ...); `go fix` modernizers applied. Upstream behaviour that reaches consumers: grpc-gateway rejects duplicate query parameters for non-repeated fields with 400, and grpc load-balancing policy names are case-sensitive (use `round_robin`) (B13).

### Removed

- `docs/tutorial` and `docs/examples` (replaced by `examples/` and `docs/guides/`); `docs/GO_1_27_UPGRADE.md` moved to `docs/upgrades/go-1.27.md`.
- `dependencies/proxy` (a `package main` forward proxy and a Cloudflare VLESS script) and `dependencies/http/example` (now `examples/cmd/httpclient`).

## Go 1.27 and request tracing (`6c0a7ab` to `74162f8`, 2026-07-12 to 2026-08-03)

Commits: `6c0a7ab`, `043886a`, `c9386fc`, `bd78c3f` (merged by `74162f8`).

### Changed

- **Breaking** (`c9386fc`): the module requires Go 1.27. `async.Future.Async` is a generic method: `f.Async(fn, in)` replaces the package function `async.Async(f, fn, in)` and the reflection-based `f.Async(fn any, params ...any) any`. Set `go 1.27` in the consumer's `go.mod` and rewrite the call sites ([docs/upgrades/go-1.27.md](docs/upgrades/go-1.27.md)).
- Internal JSON moved to `encoding/json/v2`, and `github.com/google/uuid` to the standard library `uuid` package. The json/v2 defaults also reached caller-owned types by mistake; that part is reverted in the 2026-Q4 modernization section. `tools/snowflake` seeds `math/rand/v2` from `crypto/rand`.
- The access log's `action` for hand-mounted HTTP routes is the first two path segments instead of the whole path (`bd78c3f`), so `/pkg.Service/Method/{id}/...` no longer creates one action per id. gRPC and Connect paths are unchanged. Dashboards that grouped such routes by full path now group by prefix.

### Added

- With `tracing: true`, the HTTP handler is wrapped with `otelhttp` (span `<METHOD> <path>`), so Connect and gRPC-Web calls on the HTTP port produce spans; before, only native gRPC was traced (`6c0a7ab`). Nothing is exported unless the application installs a TracerProvider.
- `grpcmux.WithDisableClientPriority()`: turns off RFC 9218 HTTP/2 client priority handling.

### Fixed

- Requests rejected by auth were logged with only `msg` and `status`. The request fields (`action`, `ip`, `peer`, `protocol`, `request_id`) are now injected before the AuthFunc runs, the identity fields after it succeeds (`043886a`).

## Go 1.26 cleanup (`3b6ceaa` to `e005efd`, 2026-06-08)

Thirteen commits including four merge commits (pull requests #1 to #4), all dated 2026-06-08.

### Added

- `dependencies/http`: `WithProxy(ctx, uri)` and `ProxyFromContext(ctx)` select a proxy per request; it takes priority over the client's `?proxy=`.
- `database.PageResult[T]` and `StreamResult[T]` aliases; `database.PageQuerier` / `StreamQuerier` interfaces for query dispatch.

### Changed

- `async.Future` is built on `errgroup`.
- The server enables h2c through `http.Server.Protocols` instead of `h2c.NewHandler`; internal packages log through `log/slog`.
- `log` methods (`Debug`, `Info`, `Warn`, `Error`, `Fatal`) accept a non-constant message without a `go vet` printf warning, so `logger.Info(method)` needs no `"%s"` wrapper.
- Dependencies upgraded; all Chinese comments and documentation translated to English.

### Fixed

- `async.Future` leaked goroutines.
- All `go vet` and golangci-lint findings; `uri.Unmarshal` guards against a nil target.

## ConnectRPC, CORS, mongo-driver v2 (`0e201fa` to `4b40ff4`, 2026-03-03 to 2026-04-24)

Eighteen commits.

### Added

- `Server.AddHealthChecker`: custom health check functions; if any returns an error, gRPC health answers `NOT_SERVING` (`0e201fa`).
- `grpcmux.RegisterConnectService`: serves a registered gRPC service over the Connect protocol on the HTTP port without connect-go code generation (`08a9c5f`), in JSON and, from `3215fad`, binary protobuf, chosen by `Content-Type`. Error responses are always JSON; the body limit is 32 MB (was 1 MB). `RegisterConnectHandler` mounts a generated connect-go handler. (`WithConnectOptions`, added here, is removed in the 2026-Q4 modernization.)
- `grpcmux.WithTLS(certFile, keyFile)` and `tlsCertFile` / `tlsKeyFile`: the HTTP port serves TLS instead of h2c (`ab233cb`).
- `Server.HandleWebSocket`: WebSocket handlers on the HTTP port, routed before HTTP/2 handling. The auth middleware is not applied to them (`30a5b05`).
- `grpcmux.WithCORS(CORSConfig)` and the `cors` config key: allowed origins, extra allowed headers, exposed headers, or `Disabled` when a proxy handles CORS (`daf0684`).
- `grpcmux.WithPreHTTPMiddleWares` (and `mux.WithPreMiddleWares`): HTTP middleware that runs before the AuthFunc, for example to turn a cookie into a bearer token. `WithHTTPMiddleWares` still runs after it (`4b40ff4`).
- `dependencies/redis`: `rediss://` URIs connect with TLS (`a4cdc59`).

### Changed

- **Breaking** (`8ebb3db`): `dependencies/mongo` uses `go.mongodb.org/mongo-driver/v2`. Code that passes driver types to or from the package (`bson`, options, `primitive.ObjectID`) moves to the v2 import paths and types (`bson.ObjectID`, option builders).
- `tools/routerlimit`: the quota key is the header values joined with `.`, without the path prefix (`68d3ca7`). Counters stored under the old key format start again.

### Deprecated

- `mux.WithOutCORS`: use `WithCORS(CORSConfig{Disabled: true})`.

### Fixed

- `ReadTimeout` and `WriteTimeout` on the HTTP server cut long-lived HTTP/2 streams without an end-of-stream message (`ConnectError: missing EndStreamResponse`); both are removed, `ReadHeaderTimeout` and the idle timeout stay (`d9ecffa`).
- Mock database: `Replace` always inserted and `ReplaceOne` did nothing when no document matched; both now upsert like MongoDB. Numeric fields stored with another numeric type (int for an int64 field) were dropped on read (`2c4824c`).

## Mock database and camelCase JSON (`4a9b6a4` to `bba6d1a`, 2026-01-30 to 2026-02-02)

Seven commits, mostly README and tutorial work (the tutorial is removed in the 2026-Q4 modernization).

### Added

- `dependencies/database/mock`: an in-memory `database.Database` for tests, with CRUD, `PageQuery` / `StreamQuery`, transactions and key normalization between camelCase and snake_case (`10301e7`).
- `grpcmux.WithUseCamelCase()` / `useCamelCase`: camelCase JSON on the HTTP port; the default stays snake_case (`10301e7`).
- Tutorial: UserService CRUD with page and stream queries and custom error codes registered through `mux.RegisterErrorCodes`.

## Initial publication (`fdfddd6` to `41d53e1`, 2025-01-08 to 2025-07-04)

Five commits.

### Added

- First public version (`fdfddd6`, 2025-01-08): `grpcmux` (gRPC server with grpc-gateway on one process, auth, logging, metrics), `config`, `dependencies` (URI-driven clients for SQL, MongoDB, Redis, Kafka, HTTP), `graceful`, `async`, `log`, and `tools` (`ratelimit`, `routerlimit`, `ip`, `snowflake`, `stacktrace`).
- `grpc.health.v1` `List` (`b35cadc`, 2025-06-25).

### Changed

- grpc v1.73, grpc-gateway v2.27, protobuf v1.36.6 (`b35cadc`).

### Fixed

- CORS: a cross-origin request with credentials was answered with `Access-Control-Allow-Origin: *`, which browsers reject together with credentials; the request's origin is echoed instead (`1d87fb0`, 2025-01-09).
- The gateway mux cleared every request header before routing, so handlers registered with `HandlePath` saw none (`41d53e1`, 2025-07-04).
