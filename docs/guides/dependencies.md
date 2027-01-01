# Dependencies

`dependencies` turns a map of URIs into ready-to-use clients. You declare *what* you need as struct fields; configuration says *where* each one is.

```go
type Dependencies struct {
	dependencies.Dependency                         // optional marker (needed for config.Init)
	DB      database.Database                       // required
	Cache   *redis.Redis      `required:"false"`    // skipped when not configured
	Users   *dephttp.HTTP
	Billing pbbilling.BillingServiceClient          // gRPC client
	Events  *broker.Broker
}

var deps Dependencies
err := dependencies.Init(ctx, &deps, map[string]string{
	"db":      "postgres://app:secret@db:5432/app?sslmode=disable",
	"cache":   "redis://:secret@redis:6379?db=0",
	"users":   "http://users.svc:8080?timeout=3s&try=2",
	"billing": "dns://billing.svc:8081?timeout=5s",
	"events":  "kafka://kafka-0:9092,kafka-1:9092/app-events",
}, dependencies.WithNewFns(database.New, pbbilling.NewBillingServiceClient))
```

With `config.Init`, the map is the struct's section in the config file and `Init` is called for you ([configuration.md](configuration.md)).

## How a field is resolved

Field names are matched to map keys case-insensitively (`DB` ← `db`). Fields must be pointers or interfaces. For each field with a URI:

1. If the pointer type has `Init(ctx, *url.URL) error` (or `Init(ctx, string) error`), a new value is allocated and `Init` is called. All clients in this repository work this way: `*dephttp.HTTP`, `*redis.Redis`, `*broker.Broker`, `*mongo.Mongo`, `*mqlru.Lru`, `*database.DB`.
2. Otherwise a constructor registered with `dependencies.WithNewFns` is used, matched by its return type:
   - `func(context.Context, *url.URL) (T, error)` or `func(context.Context, string) (T, error)`, such as `database.New` for `database.Database` fields;
   - a generated gRPC constructor `pb.NewXxxClient(grpc.ClientConnInterface) pb.XxxClient`. The connection is created with [`grpcmux.NewClientConnWithURI`](grpc-client.md), so all its URI parameters apply.
3. If neither applies, `Init` returns an error that says which `WithNewFns` constructor to add.

Fields are **required** unless tagged `required:"false"`; a missing URI for a required field is an error, and with `config.Init` so is a source without the section. A field that is already non-nil is left alone, and a field of type `dependencies.Dependency` is skipped.

Fields are initialized **concurrently** (with `async.Future`); the first error is returned.

Every dependency whose type has `Close(ctx) error`, and every gRPC connection created this way, is registered with `graceful.AddCloser`, so it is closed when the process shuts down, after the servers have drained ([server.md](server.md#graceful-shutdown)). You may close a database or a `*redis.Redis` yourself before that: a second `Close` does nothing.

## Groups: `InitMulti`

For larger services, group dependencies by area:

```go
type Deps struct {
	Storage struct {
		DB    database.Database
		Cache *redis.Redis `required:"false"`
	}
	Upstream struct {
		Users *dephttp.HTTP
	}
}
err := dependencies.InitMulti(ctx, &deps, map[string]map[string]string{
	"storage":  {"db": "mongodb://mongo:27017/app"},
	"upstream": {"users": "http://users.svc:8080"},
})
```

Group names are matched case-insensitively; groups without configuration are skipped.

## A password in a variable

A password does not have to stand in the configuration. With `dependencies.WithVariables` a URI names a variable, `${NAME}`:

```go
err := config.Init(ctx, "", &cfg, dependencies.WithVariables(os.LookupEnv))
```

```yaml
dependencies:
  db: postgres://app:${DB_PASSWORD}@db:5432/app
  hook: https://hooks.example.com/services/${HOOK}
  cache: ${CACHE}          # the whole URI
```

- **Inside a URI** a variable is one part of it: a name, a password, a segment of the path or a value in the query. It may have any character. The variable has the password as it is, and the library escapes it. A host with its port is two parts, so it takes two variables or the next form.
- **A URI that is one variable** and nothing else is the value as it is: a whole URI, in which special characters are escaped already. An empty one counts as no URI, so the field stays nil, or is missing when it is required.
- **A variable that is not set** is an error at the start, `dependency DB: the variable DB_PASSWORD is not set`, also for a field that is not required. So is a `${` without a name.
- **In an error** of a dependency that cannot be initialized, `${NAME}` stands for the value again. Whoever logs the URI or hands it on has to leave the value out without this help.

The function looks up a name; `os.LookupEnv` is one, and a store of secrets can be another. Without the option `${NAME}` has no meaning.

## URI reference

| Field type | Scheme | Example | Notes |
|---|---|---|---|
| `database.Database` (+ `WithNewFns(database.New)`) or `*database.DB` | `mysql` | `mysql://user:pass@host:3306/db?charset=utf8mb4&parseTime=true` | blank-import `dependencies/sql`; see [database.md](database.md) |
| same | `postgres` | `postgres://user:pass@host:5432/db?sslmode=disable` | blank-import `dependencies/sql` |
| same | `sqlite` | `sqlite:///var/lib/app/app.db`, `sqlite:data/app.db`, `sqlite::memory:` | blank-import `dependencies/sql/sqlite` (pure Go driver); an embedded database in one file |
| same, or `*mongo.Mongo` | `mongodb` | `mongodb://user:pass@host:27017/db?authSource=admin` | blank-import `dependencies/mongo`; the path (database) is required |
| same | `mock` | `mock://local/db` | in-memory; blank-import `dependencies/database/mock` |
| `*redis.Redis` | `redis`, `rediss` (TLS) | `redis://user:pass@h1:6379,h2:6379?db=0&client=app` | the database is `?db=N` or the path `/N` (0 without either; two different ones are an error), `master=` (Sentinel), `cache=true` (client-side cache), `shuffle=true`, `timeout=3s` ([how long an answer may take](#when-redis-does-not-answer)) |
| `*broker.Broker` | `kafka` | `kafka://user:pass@b1:9092,b2:9092/default-topic?v=2.8.0&tls=true` | blank-import `dependencies/broker/kafka`; see [kafka.md](kafka.md) for `acks`, `idempotent`, `maxMessageBytes`, `timeout`, `lazy` and how to lose no message. The protocol version defaults to 2.0.0; `ca=/path/ca.crt` (with `tls=true`) for brokers whose certificates an authority of your own has signed; [a client of your own](#a-kafka-client-of-your-own) |
| `*mqlru.Lru` | `cache` or a broker scheme | `cache://memory?ttl=5m&capacity=10000` | in-process TTL cache; with a broker URI (`kafka://host:9092/topic?ttl=5m`) invalidations are shared across instances, and the topic is required; `touch=false`, `mq=false` |
| `*dephttp.HTTP` | `http`, `https`, custom resolvers | `http://host:8080/base?timeout=3s&try=2` | see [http-client.md](http-client.md) |
| `*oidc.Provider` | `oidc` | `oidc://client:secret@account.example.com?groups=admin` | OIDC token validation and access rules; see [oidc.md](oidc.md) |
| `pb.XxxClient` (+ `WithNewFns(pb.NewXxxClient)`) | `dns` and other gRPC resolvers | `dns://svc.ns.svc:8081?timeout=5s&try=3` | see [grpc-client.md](grpc-client.md) |

### When Redis does not answer

Without `timeout` a command waits for as long as its context lives. The driver sends one that only reads again and again, and needs about 11 seconds to see that nothing comes on a connection. A handler whose context has no end hangs for as long as Redis is away.

With `redis://...?timeout=3s` a command that has no answer after three seconds fails with `redis.ErrNoAnswer`. That goes for `Client()`, `Cmdable()`, `RateLimiter()` and the methods of `*redis.Redis`. An outage costs one such wait, not one for each command: when 2/5 of it are over, a `PING` finds out whether Redis answers at all, and while it does not, every other command fails at once. Redis is asked again and again, half a second apart, until it answers.

- The error says that nothing is known. It does not say that a key is missing, nor that a write was without effect.
- It comes at once during an outage. A loop that asks Redis has to pause by itself.
- A command that waits for news by itself has the time of its `BLOCK` on top (`XREAD`, `XREADGROUP`). For the others that wait (`BLPOP`), for a subscription, a stream of results and a dedicated client the context says how long. The locker has times of its own.
- For a client that is made in another way there is `redis.WithTimeout(client, 3*time.Second)`.

## A Kafka client of your own

`broker.Broker` has what most services need ([kafka.md](kafka.md)). One that keeps its position itself, or needs transactions, makes a [sarama](https://github.com/IBM/sarama) client from the same URL:

```go
import "github.com/ti/common-go/dependencies/broker/kafka"

addrs, config, err := kafka.Config(u) // addresses, version, SASL, TLS and what else the URL says, as the broker takes them
if err != nil {
	return err
}
config.Consumer.Offsets.Initial = sarama.OffsetOldest
client, err := sarama.NewClient(addrs, config)
```

Each call returns a new configuration, which you may change.

## Options

- `dependencies.WithNewFns(fns...)`: constructors, as above. Panics at startup if a function has an unsupported signature.
- `dependencies.WithGRPCDialOptions(opts...)`: extra `grpc.DialOption`s for every gRPC client created from a URI.
- `dependencies.WithVariables(lookup)`: `${NAME}` in a URI is the value of a variable ([a password in a variable](#a-password-in-a-variable)).
- `dependencies.WithSync()`: initialize fields one after another instead of concurrently (useful when debugging start-up order).

## Writing your own dependency

Give the type an `Init(ctx context.Context, u *url.URL) error` method (and optionally `Close(ctx context.Context) error`), and use a pointer field:

```go
type Search struct{ client *search.Client }

func (s *Search) Init(ctx context.Context, u *url.URL) error {
	c, err := search.Dial(ctx, u.Host, u.Query().Get("index"))
	s.client = c
	return err
}

func (s *Search) Close(ctx context.Context) error { return s.client.Close() }
```
