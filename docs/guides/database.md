# Databases

`database.Database` is one interface for MySQL, PostgreSQL, SQLite, MongoDB and an in-memory mock, so application code doesn't change when the store does. The URI scheme picks the driver.

## Drivers

Blank-import the drivers you use; each registers its schemes:

| Scheme | Import | Notes |
|---|---|---|
| `mysql://` | `_ "github.com/ti/common-go/dependencies/sql"` | go-sql-driver/mysql |
| `postgres://` | `_ "github.com/ti/common-go/dependencies/sql"` | lib/pq |
| `sqlite:` | `_ "github.com/ti/common-go/dependencies/sql/sqlite"` | modernc.org/sqlite (pure Go, no cgo); an embedded database in one file |
| `mongodb://` | `_ "github.com/ti/common-go/dependencies/mongo"` | mongo-go-driver v2 |
| `mock://` | `_ "github.com/ti/common-go/dependencies/database/mock"` | in-memory, for tests and local development |

Importing `github.com/ti/common-go/dependencies/database/query` (for `PageQuery`/`StreamQuery`) also registers all of them except `sqlite:`, whose driver is only linked by its own import.

```go
db, err := database.New(ctx, "postgres://app:secret@localhost:5432/app?sslmode=disable")
```

or as a dependency field `DB database.Database` with `dependencies.WithNewFns(database.New)` ([dependencies.md](dependencies.md)).

## Connection strings

```yaml
dependencies:
  # In-memory
  db: mock://local/app

  # MongoDB (the path is the default database and is required)
  db: mongodb://localhost:27017/app
  db: mongodb://user:pass@localhost:27017/app?authSource=admin
  db: mongodb://m1:27017,m2:27017,m3:27017/app?replicaSet=rs0&authSource=admin&tls=true&maxPoolSize=100
  db: mongodb://localhost:27017/app?timeoutMS=10000 # a call may take 10 s; without it 30 s

  # MySQL: write host:port; the adapter turns it into the driver's tcp(host:port) form.
  # (The driver-style "user:pass@tcp(host:3306)" does not parse as a URL.)
  db: mysql://user:pass@localhost:3306/app?charset=utf8mb4&parseTime=true&loc=UTC
  db: mysql://user:pass@db:3306/app?charset=utf8mb4&parseTime=true&timeout=5s&readTimeout=30s&writeTimeout=30s

  # PostgreSQL
  db: postgres://user:pass@localhost:5432/app?sslmode=disable
  db: postgres://user:pass@db:5432/app?sslmode=require&connect_timeout=10&application_name=app

  # SQLite: a file (created when missing; its directory must exist) or memory.
  db: sqlite:///var/lib/app/app.db
  db: sqlite:data/app.db
  db: sqlite::memory:
```

Driver options are passed through to the driver (see their documentation). Options read by the SQL adapter itself: `loc` (time zone for time values, default local), `compact` (MariaDB-compatible queries), `bustedIndex` (no JSON indexes, MySQL 5.7 and older), `updateTime` (names a field that each of your writes changes, so that an update which changes nothing is `NotFound`; the adapter does not write it), and the limits of the pool:

| Parameter | Default | Meaning |
|---|---|---|
| `maxIdleConns=N` | `16` | Idle connections kept (`0`: none). With fewer than the calls that run at a time, connections are closed and opened again all the time |
| `connMaxIdleTime=3m` | `3m` | How long an idle connection is kept (`0`: for good) |
| `maxOpenConns=N` | `0`, no limit | The most connections at a time. Set it when many replicas share a server with few connections, and see the note below |

They are for MySQL, PostgreSQL and SQLite; the driver of MongoDB has `maxPoolSize`, `minPoolSize` and `maxIdleTimeMS`. A call over `maxOpenConns` waits until a connection is free or its context ends. A program that needs a second connection while it holds one can then wait for ever: a statement on the `db` itself inside of `WithTransaction`, or while the rows of `FindRows` are open. There is no limit by default for that reason.

A user name or a password with special characters has to be escaped once, as in every URL (`p%25w%40rd` for `p%w@rd`); `url.UserPassword(user, password).String()` does it.

SQLite is one writer at a time on one host. The adapter opens it in WAL mode with a 5 s busy timeout, foreign keys on and immediate transactions; every default can be overridden in the URI (`?_pragma=busy_timeout(10000)`). Details: [dependencies/sql](../../dependencies/sql/README.md#sqlite).

### How long a call to MongoDB may take

A call ends after 30 s, or with its context when that is earlier, and is `DeadlineExceeded` then. Without a limit of its own a call to a server that stands still, or whose machine is gone, waits for as long as its context lets it: in a job that may take an hour, for that hour. `timeoutMS` in the URI sets another number for every call, `0` is no limit.

- **Reading is not cut off.** Records come in parts, and each part is a call of its own: `FindRows` may go through millions of them.
- **`Insert`, `Delete` and `Count` are one call each**, however many records they touch, and so is `Update` where it can change them all at once. If one takes longer than the limit, do it in smaller steps, or open a second database with a `timeoutMS` of its own. What a `Delete` had deleted before it was cut off stays deleted, unless it was in a transaction.
- An index has an hour, because building it takes as long as there are records. A commit, an abort and closing a cursor have 10 s at most.
- **While a server is replaced, a call is tried again until its time is over.** The driver does so for every call that has an end; one without it was tried once more. It also tells the server how long the call may take, except where many records are read, so a slow one does not go on there after it was cut off here.
- **A lease needs a shorter limit.** A call that may take 30 s cannot renew a lease of 30 s in time: give it a context that ends well before the lease does.
- What you ask of the driver itself (`(*mongo.Mongo).Collection`) has its rules: no limit without `timeoutMS`, and with it none in a context that has a deadline, however far away. A change stream in which nothing happens for that long ends with an error.

## Interface

```go
type Database interface {
	GetDatabase(ctx, project string) (Database, error)       // a per-tenant view
	Insert(ctx, table string, docs any) (count int, err error) // one document or a slice
	InsertOne(ctx, table string, data any) error
	Update / UpdateOne(ctx, table string, cond C, doc any) (int, error) // doc: database.D or a struct pointer
	Replace(ctx, table string, indexKeys []string, docs any) (int, error)
	ReplaceOne(ctx, table string, cond C, data any) (int, error)
	Delete / DeleteOne(ctx, table string, cond C) (int, error)
	Find(ctx, table string, cond C, sortBy []string, limit int, slicePtr any) error
	FindOne(ctx, table string, cond C, data any) error
	FindRows(ctx, table string, cond C, sortBy []string, limit int, oneData any) (Row, error)
	Exist(ctx, table string, cond C) (bool, error)
	Count(ctx, table string, cond C) (int64, error)
	IncrCounter / DecrCounter / GetCounter(...)
	StartTransaction(ctx) (Transaction, error)
	WithTransaction(ctx, tx Transaction) Database
	Close(ctx) error
}
```

Optional capabilities are separate interfaces, implemented by all four backends and reached through package functions: `database.FindAfter` (keyset query), `database.InsertNew` and `database.Upsert` ([a record that may be there](#a-record-that-may-be-there)), `database.EnsureIndexes`, `database.HealthCheck`, `database.Transact`. `database.WithLock` ([locks](#locks)) is for SQL only. The typed layer for entities is `database.Collection[T]` / `database.Repo[T]`, see [Repositories](#repositories).

Documents are Go structs; field names come from `json` tags. Conditions are `database.C`, a list of `database.CE{Key, Value, C}` where `C` is `database.Eq` (default), `Ne`, `Lt`, `Lte`, `Gt`, `Gte`, `In`, `Nin`, `Contains`, `ContainsAll` or `ContainsAny`. All of them must hold; `database.AnyOf` makes one of alternatives. `sortBy` entries are field names, with a `-` prefix for descending. Partial updates use `database.D{{Key: "name", Value: "Ada"}}`; a list or a number that several writers change is changed [in one step](#changes-in-one-step).

```go
var u User
err := db.FindOne(ctx, "users", database.C{{Key: "user_id", Value: id}}, &u)
if status.Code(err) == codes.NotFound { ... }

var adults []User
err = db.Find(ctx, "users", database.C{{Key: "age", Value: 18, C: database.Gte}}, []string{"-created_at"}, 100, &adults)

// status = 'open' AND (assignee = me OR (team IN (...) AND shared = true))
mine := database.C{
	{Key: "status", Value: "open"},
	database.AnyOf(
		database.C{{Key: "assignee", Value: me}},
		database.C{{Key: "team", Value: teams, C: database.In}, {Key: "shared", Value: true}},
	),
}

_, err = db.UpdateOne(ctx, "users", database.C{{Key: "user_id", Value: id}}, database.D{{Key: "name", Value: "Ada"}})
```

Errors are gRPC status errors (for example `NotFound` when `FindOne` matches nothing), so handlers can return them directly or map them; see [Errors](#errors).

### Some fields of a record

`Find`, `FindOne`, `FindRows` and `FindAfter` fill the fields that the type has, so a list can have a type of its own with the few fields that it shows. SQL reads the columns of the type and no others. MongoDB sends whole records, long texts too, unless the type says that it is a part of its record:

```go
// DocumentTitle is what a list of documents shows.
type DocumentTitle struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (DocumentTitle) PartOfRecord() {} // database.PartOfRecord

var titles []*DocumentTitle
err := db.Find(ctx, "documents", database.C{{Key: "owner", Value: me}}, []string{"-created_at"}, 100, &titles)
```

Conditions and the order can use fields that the type does not have. An index that has all of them, and the fields of the type, answers alone.

The whole record can be made of its part. The fields of an embedded struct, whose type has to be exported, are fields of the record on every backend. MongoDB takes only the first field apart by itself; anywhere else it needs the tag `bson:",inline"`:

```go
type Document struct {
	DocumentTitle        // PartOfRecord comes with it, and all of the fields are read
	Text          string `json:"text"`
}
```

## Conditions and portability

| Condition | Meaning | Notes |
|---|---|---|
| `Eq` (default), `Ne` | equal / not equal; with nil: the field has no value / has one | times compare as instants |
| `Lt`, `Lte`, `Gt`, `Gte` | range | all backends; MongoDB used to treat these as equality, see [upgrades](../upgrades/2026-Q4.md) |
| `In`, `Nin` | value in / not in a slice | a nil in the slice stands for a field without a value |
| `Contains` | the list in the field holds the value | `text[]`/`bigint[]` on PostgreSQL, a JSON column on MySQL 8.0.17+, JSON text on SQLite, an array in MongoDB. An index for these three: [dependencies/sql](../../dependencies/sql/README.md#conditions-on-lists), on MongoDB the usual one on the field |
| `ContainsAll`, `ContainsAny` | it holds all / at least one of the values of a slice | every record has all of an empty slice, none has one of it. Without a slice, or with a nil in it, `InvalidArgument` |
| `AnyOf(C{...}, C{...})` | at least one of the alternatives holds, each a list of conditions that hold together | it never comes to mean "every record": an alternative without a condition is left out, and without an alternative nothing matches. Alternatives can contain `AnyOf` |

Conditions are combined with AND, also several on one field (`rank > 2`, `rank <= 5`). What is the same on every backend, and what is not:

| Topic | Portable | Engine-specific |
|---|---|---|
| Result slices | `Find` fills `*[]T` and `*[]*T` | |
| Errors | gRPC codes, see [Errors](#errors) | message texts |
| `time.Time`, `*time.Time` | round-trips at **microsecond** precision on SQL; a nil pointer is no value | MongoDB stores **milliseconds** (BSON date): truncate before writing if you compare what you wrote with what you read. A `*timestamppb.Timestamp` is stored to the second on SQL. On SQL, times are written in the `loc` zone; use `timestamptz` on PostgreSQL, `datetime(6)` on MySQL, and set `loc=UTC`. SQLite stores text in UTC (`text` column), whatever `loc` is |
| Slices of texts, numbers and bools (`[]string`) | read and written as a Go slice | PostgreSQL column type is an array (`text[]`), MySQL `json`, SQLite `text` (JSON) |
| Pointers to a text or a bool (`*string`, `*bool`) | not on SQL: use the type itself, whose empty value is NULL there | SQL writes them as JSON, a `*string` with its quotes, so a condition with the text does not find it. MySQL refuses a `*bool` |
| Structs, maps, `json.RawMessage`, slices of structs, of times and of slices | stored as JSON (`jsonb`/`json`) or a sub-document | conditions inside them (`a.b`, `a[*].b`, `a[2].b`) work on MongoDB and SQLite, on MySQL [with fewer operators](../../dependencies/sql/README.md#inside-a-json-column), and are `Unimplemented` on PostgreSQL and in the mock |
| String comparison | case-sensitive, bytewise order on PostgreSQL (with `COLLATE "C"` for ordered ids), SQLite, MongoDB and the mock | MySQL's default collation is case-insensitive: declare id, owner and version columns `COLLATE utf8mb4_bin`, or `Alice` reads `alice`'s records |
| Empty values | They read back as zero values. An empty field whose tag says `omitempty` is left out: an insert does not store it, an update with a struct leaves it as it is | A field without `omitempty`: on SQL an insert and an update with a struct leave it out as well (an insert gives the default of the column), MongoDB and the mock store it empty. To set a field to empty everywhere, name it in a `database.D` |
| An update that matches and changes nothing (`AddToSet` of a member that is there) | no error | the count is 1 on PostgreSQL, SQLite and the mock, 0 on MySQL and MongoDB: do not take 0 for "not there" or "too late" unless the update always changes a field. `Repo` does not depend on it |
| A field without a value (NULL, or absent) | `Eq` with nil finds it. It is in no range: `Lt`, `Lte`, `Gt` and `Gte` do not find the record, so "due before now" leaves out what has no date | `Ne` and `Nin` with a value find it on MongoDB and the mock, not on SQL. Ascending order puts it first, on PostgreSQL last |
| `Insert` of a slice | each record as `InsertOne` writes it, all of them or none | a MongoDB without transactions (no replica set) writes what it can, and the error is a `*database.BulkError` with the others |
| `UpdateOne`, `DeleteOne` when several records match | name one record, by a unique key | SQL changes all of them, MongoDB and the mock one |
| `UpdateOne` when nothing matches | | SQL and the mock return `0, nil`; MongoDB returns `NotFound`. `Repo` hides the difference |
| `ReplaceOne` | | upserts on MongoDB and the mock; use `Repo.Replace` for a replace that never inserts |
| `Replace` (in bulk, by index keys) | writes whole records over those with the same values in `indexKeys`, empty fields too, and inserts none; the count is how many were there, also when they were the same already | an error for some of them is a `*database.BulkError`; the others are written |
| `Update`/`Delete` with an empty condition | | SQL refuses it (`InvalidArgument`); MongoDB and the mock affect every record |
| `Close` | may come while calls are under way: each of them ends, with its result or an error, a later call fails, and a second `Close` does nothing | the error is the driver's (`client is disconnected`, `sql: database is closed`), `Unavailable` on the mock |
| regex/LIKE | not in the interface | use the engine handle (`*sql.SQL`, `*mongo.Mongo`) behind your store interface |
| Field names from a request | `Repo` accepts only declared fields | On the raw interface SQL checks every identifier against a strict grammar (`InvalidArgument` otherwise); MongoDB passes keys through, including operators such as `$or` and `$where`, so never hand it a request-supplied key unchecked |

## Changes in one step

Two replicas that each read a record, change its list and write the list back lose one of the two changes. `database.AddToSet`, `database.Pull` and `database.Inc` are values that the server works out from what the record holds, in the one statement of the update. Of two changes at the same time both are kept:

```go
_, err := db.UpdateOne(ctx, "projects", database.C{{Key: "id", Value: id}}, database.D{
	{Key: "members", Value: database.AddToSet("ada")}, // at the end, unless the list holds it
	{Key: "invited", Value: database.Pull("ada")},     // each time the list holds it
	{Key: "revision", Value: database.Inc(1)},         // Inc(-1) subtracts
	{Key: "changed_by", Value: me},                    // beside them, other fields
})
```

- They are values for `Update`, `UpdateOne` and `Repo.Patch`, one for each field, in a `database.D` or a `map[string]any`. In a struct, or twice for one field, they are `InvalidArgument`, and nothing is written. An insert or a replacement takes none.
- A field without a value (NULL, absent) counts as an empty list, or as 0.
- The members of a list are strings or numbers, as for `Contains`, with the same column types: `text[]`/`bigint[]` on PostgreSQL, `json` on MySQL, `text` on SQLite.
- `Repo.Patch` compares the change with the declared field: `Inc` is for a number, and a list takes members of its type. The raw interface leaves that to the engine, and SQLite adds 1 to a text.
- A limit belongs into the condition, not into a read before it. This takes one of the places that are left, and never one too many:

  ```go
  n, err := db.UpdateOne(ctx, "projects",
  	database.C{{Key: "id", Value: id}, {Key: "places", Value: 0, C: database.Gt}},
  	database.D{{Key: "places", Value: database.Inc(-1)}}) // nothing left: n is 0, on MongoDB the error is NotFound
  ```

- When what you write depends on more than that, read the record and write it with its version: [Optimistic concurrency](#optimistic-concurrency).

| | What it does | Not supported (`InvalidArgument`) |
|---|---|---|
| MongoDB | `$addToSet`, `$pull`, `$inc`, also inside a document (`profile.tags`). These operators refuse a field that is null. There the backend sets what comes out, and the filter says that the field is null, so it is one step as well; when other writers were faster ten times it is `Aborted` | |
| PostgreSQL | `array_append`, `array_remove`, `COALESCE(n, 0) + ?` | a path inside a column |
| MySQL | JSON functions, `COALESCE(n, 0) + ?` | a path inside a column; lists with the option `compact` (MariaDB) |
| SQLite | JSON functions, `COALESCE(n, 0) + ?` | a path inside a column |
| Mock | the same under its lock | a path inside a field; a change that does not fit the value |

## A record that may be there

An insert that fails with `AlreadyExists` ends a transaction on PostgreSQL, and "look, then insert" is wrong as soon as two callers do it. `InsertNew` is one step:

```go
first, err := database.InsertNew(ctx, db, "members", []string{"group_id", "user_id"}, member)
// first is false when this user was in the group already: nothing has happened, and it is no error
```

`Upsert` inserts the record too, or changes the one that is there. What it changes counts from the stored value ([changes in one step](#changes-in-one-step)), so of several callers at once each one counts:

```go
err := database.Upsert(ctx, db, "visits", []string{"page", "day"}, &Visit{Page: page, Day: day, Count: 1},
	database.D{{Key: "count", Value: database.Inc(1)}})
```

- The table needs a unique index on exactly these fields, in any order. Without it PostgreSQL and SQLite refuse the call, MySQL inserts another record each time, and MongoDB when two callers come at once.
- The record has a value in each of these fields. 0 and an empty text are values, but a field with `omitempty` is not stored when it is empty, and MongoDB and the mock refuse that.
- Another unique index that refuses the record is `AlreadyExists`. On SQL a transaction can go on after it.
- In a transaction on MongoDB nobody waits for another one that writes the same record: of several at once one gets through, and the others are `Aborted`, as with every write there. Begin such a transaction again.
- `Upsert` does not say which of the two it did. On MongoDB it is two steps, of which one does something: a change, else an insert. They are tried again when another caller comes between them, up to ten times, then it is `Aborted`.

## Errors

Every backend reports failures as gRPC status errors with the same codes, so a handler can return them unchanged and a repository can branch on them:

| Code | Meaning | Helper |
|---|---|---|
| `NotFound` | no record matches | `database.IsNotFound` |
| `AlreadyExists` | a unique key is taken (needs the unique index) | `database.IsAlreadyExists` |
| `Aborted` | the write lost a race: version mismatch, serialization failure, deadlock, a lock that did not come. Read again and retry. ([AIP-154](https://google.aip.dev/154) prescribes `ABORTED` for an etag mismatch.) | `database.IsConflict` |
| `InvalidArgument` | bad page token, negative page size, empty scope, a value that a field cannot have | `database.IsInvalidPageToken` |
| `Canceled`, `DeadlineExceeded` | the context ended; `DeadlineExceeded` also when the server gives up a statement (`statement_timeout`, `max_execution_time`), and when a call to MongoDB takes longer than [it may](#how-long-a-call-to-mongodb-may-take) | |
| `Unavailable` | the server is not there, shuts down, or takes no more connections | |
| `Unimplemented` | the backend lacks an optional capability, or has no such condition | |

## Repositories

`database.Database` is deliberately small and untyped. For an entity with an id, an owner and concurrent writers, use the typed layer on top of it. It is not an ORM: it issues the same five statements you would write by hand, and your own queries stay available.

The recommended shape, with the scaffold template's `note.v1.NoteService` as the worked example ([`examples/internal/notestore`](../../examples/internal/notestore)):

1. **The interface lives in the domain package**, next to the entity and the domain errors, and knows nothing about databases. The service depends on it.
2. **One implementation on `database.Database`** serves PostgreSQL, MySQL, SQLite, MongoDB and the mock; the URI of the dependency picks the engine.
3. **Tests run the same behaviour suite** against `mock://` always and against real engines when a URI is configured.

```go
// note.go: the domain. No database import.
type Store interface {
	Insert(ctx context.Context, n Note) error
	Get(ctx context.Context, owner, id string) (Note, error)
	List(ctx context.Context, owner, label string, after Cursor, limit int) ([]Note, error)
	Replace(ctx context.Context, n Note, etag string) error // ErrEtagMismatch when the etag is stale
	Delete(ctx context.Context, owner, id, etag string) error
}
```

```go
// store_db.go: the implementation.
type noteRow struct { // json tags are the column / field names
	ID         string    `json:"id"`
	Owner      string    `json:"owner"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Labels     []string  `json:"labels"`
	Etag       string    `json:"etag"`
	CreateTime time.Time `json:"create_time"`
	UpdateTime time.Time `json:"update_time"`
}

notes, err := database.NewCollection[noteRow](db, database.Schema{
	Table:   "notes",
	Key:     "id",                              // default
	Scope:   "owner",                           // owner / tenant field
	Version: "etag",                            // optimistic-concurrency field
	OrderBy: []string{"-create_time", "-id"},   // list order; the key is appended as tiebreaker if missing
})

func (s *DBStore) Get(ctx context.Context, owner, id string) (Note, error) {
	row, err := s.notes.Scope(owner).Get(ctx, id)
	if err != nil {
		return Note{}, translate(err) // IsNotFound -> ErrNotFound, IsConflict -> ErrEtagMismatch
	}
	return fromRow(row), nil
}

func (s *DBStore) Replace(ctx context.Context, n Note, etag string) error {
	return translate(s.notes.Scope(n.Owner).Replace(ctx, toRow(n), etag))
}
```

### Scoping that cannot be forgotten

A `Collection` has no data methods. Every call site chooses `Scope(owner)` or, visibly, `Unscoped()`:

- `Scope(v)` adds `owner = v` to every read and write. Another owner's record is `NotFound` for `Get`, `Replace`, `Patch` and `Delete` alike, so ids cannot be probed. `Create` stamps the owner on the record and rejects a record that names another one. The scope and the key of a record never change.
- An empty value (`Scope("")`) fails every operation with `InvalidArgument`; it never widens to all records.
- `Unscoped()` is for jobs and administration and is easy to find in review.
- For a query the `Repo` has no method for, `repo.Cond(extra)` returns the scope condition plus yours, to pass to `db.Find`/`db.Count`. For a repository that fails (an empty scope) the condition matches nothing; it is never empty.
- Field names are checked: `Patch`, `List`, `ListAfter` and `Count` accept only exact declared fields of the entity (the `json` tags) in patches, filters and orders; anything else is `InvalidArgument`. You can therefore map a request's update mask or filter onto them, though a service should still decide which fields a caller may filter or change. `Cond(extra)` is not checked: it is for conditions written in code.

`GetDatabase(ctx, project)` is the older, coarser mechanism (a `project` column added by the SQL and MongoDB backends). It still works; the mock ignores it. Prefer `Schema.Scope` for owner and tenant fields.

### Optimistic concurrency

`Replace(ctx, doc, expected)`, `Patch(ctx, id, expected, set)` and `Delete(ctx, id, expected)` compare-and-swap on `Schema.Version`:

- The comparison and the write are one atomic statement (`UPDATE ... WHERE id = ? AND owner = ? AND etag = ?`, the equivalent filter on MongoDB), so two writers cannot both win.
- A stale `expected` is a conflict: `database.IsConflict(err)`, gRPC `ABORTED`. A missing or foreign record is `NotFound`. A conditional write is reported as done only when the engine counted it.
- The write must carry a new version (`database.NewVersion()` returns a random one; an incrementing integer works too, with `Patch` it is `database.Inc(1)`). Writing the same version is `InvalidArgument`.
- A nil or zero `expected` writes unconditionally.
- `Replace` writes every field, so empty values overwrite stored ones; `Patch` writes only the fields in `set`.

The usual read-modify-write loop reads, applies the change and retries on conflict:

```go
for range attempts {
	cur, err := repo.Get(ctx, id)
	if err != nil {
		return err
	}
	next := *cur
	next.Title, next.Etag = title, database.NewVersion()
	if err = repo.Replace(ctx, &next, cur.Etag); !database.IsConflict(err) {
		return err
	}
}
```

### Paging

`Repo.List` is keyset ("seek") paging with page tokens, following [AIP-158](https://google.aip.dev/158), identical on every backend:

```go
page, err := notes.Scope(owner).List(ctx, database.ListRequest{
	Filter:    database.C{{Key: "labels", Value: "work", C: database.Contains}},
	PageSize:  int(req.GetPageSize()),   // 0 = default (20), above the maximum (100) is lowered, negative is InvalidArgument
	PageToken: req.GetPageToken(),       // "" = first page
})
// page.Items []*noteRow, page.NextPageToken ("" on the last page)
```

- The order is `Schema.OrderBy` (or `ListRequest.OrderBy`), always ending in the key, so it is total. Order fields must be strings, numbers, bools or `time.Time` (not pointers: a keyset has no place for NULL); other types are refused by `NewCollection` and by `List`.
- The position is the last record of the page, not an offset: records created or deleted while a client pages never shift or repeat later pages. Create the matching index, e.g. `(owner, create_time DESC, id DESC)`. An order in one direction reads the least: in both, PostgreSQL and SQLite read again on each page what has the same first value.
- Tokens are opaque (AES-GCM sealed) and bound to the query: a token that was altered, or is used with another scope, filter or order, is `InvalidArgument` (`database.IsInvalidPageToken`). The page size may change between pages.
- Set `Schema.TokenKey` (the same secret on every replica) to make tokens unforgeable. Without it they are sealed with a constant of the library: still opaque and still bound to the query, but forgeable by somebody who reads the source. That is acceptable when a position is not sensitive, because scope and filter are applied by the server on every page.
- Tokens do not expire and are not valid across a change of `TokenKey`.

A service that owns its token format (the scaffold's note service does) uses the keyset query directly: `repo.ListAfter(ctx, filter, orderBy, []any{lastCreateTime, lastID}, limit)`, or `database.FindAfter` on the raw interface.

The older helpers remain for existing code: `query.PageQuery` (page numbers with a total; fine for small admin tables) and `query.StreamQuery` (cursor on the engine's `_id`; on SQL it needs an auto-increment `_id` column, and its token is neither sealed nor bound to the query).

```go
page, err := query.PageQuery[User](ctx, db, "users", &database.PageQueryRequest{
	Filters: database.C{{Key: "status", Value: "active"}},
	Sort:    []string{"-created_at"},
	Page:    1,
	Limit:   20,
})
```

For exports and batch jobs, iterate with `FindRows` to keep memory flat, and look at the error of `Close` after the loop: it says when something has ended the records before the last one.

## Counters

`IncrCounter`, `DecrCounter` and `GetCounter` keep named integers in a table of their own, for sequence numbers, quotas and statistics; a number that belongs to a record is a field of it, for `database.Inc` ([Changes in one step](#changes-in-one-step)). The contract is the same on every backend and is part of the conformance suite:

```go
err := db.IncrCounter(ctx, "counters", "orders", 1000, 1) // 1000, then 1001, 1002, ...
err := db.DecrCounter(ctx, "counters", "orders", 1)
n, err := db.GetCounter(ctx, "counters", "orders")
```

- `IncrCounter(table, key, start, count)` adds `count`. On a counter that does not exist yet the first increment of 1 yields `start`, so the value becomes `start + count - 1`; `start` is ignored afterwards.
- `DecrCounter` subtracts `count`. It does nothing to a counter that does not exist. A counter may reach zero and go below it; it is never removed implicitly.
- `GetCounter` of a counter that does not exist is `0`.
- Increments are atomic and none is lost under concurrency. Callers racing to create the same counter need a unique key on `(project, key)`: on SQL the table from `(*sql.SQL).EnsureCounterTable(ctx, table)` has it as its primary key; on MongoDB create it with `database.EnsureIndexes(ctx, db, table, database.Index{Fields: []string{"project", "key"}, Unique: true})`.
- Counters take part in transactions, and the views of `GetDatabase` have counters of their own (the mock ignores the project, as everywhere).

## Schema and indexes

**SQL: forward-only migrations**, embedded in the binary and applied at startup ([`dependencies/sql/migrate`](../../dependencies/sql/migrate/migrate.go)):

```go
//go:embed migrations/*.sql
var migrations embed.FS

err := db.(*sql.SQL).Migrate(ctx, migrations, migrate.WithDir("migrations"))
```

- Files are `NNNN_name.sql`, or `NNNN_name.postgres.sql` / `NNNN_name.mysql.sql` / `NNNN_name.sqlite.sql` when the dialects differ. They are applied in version order, once, and recorded with a SHA-256 in `schema_migrations` (`migrate.WithTable` for a component of its own). An applied file that was edited or removed fails the run; fix mistakes with a new migration. There are no down migrations.
- Safe with several replicas starting at once: the run holds a session lock (`pg_advisory_lock` / `GET_LOCK`) on a dedicated connection, so replicas migrate one after the other. SQLite has no session locks: there the whole run is one write transaction (`BEGIN IMMEDIATE`), which waits for other writers the same way.
- On PostgreSQL a migration and its bookkeeping row are one transaction. MySQL commits implicitly on DDL, so keep MySQL migrations to one statement each or make them idempotent (`IF NOT EXISTS`). On SQLite a failing run leaves nothing behind, including the migrations it applied before the failing one; `VACUUM` and `PRAGMA journal_mode` cannot run in a transaction and do not belong in a migration.
- A statement whose body contains bare semicolons cannot be split: a MySQL procedure, function, trigger or event with `BEGIN ... END`, a SQLite trigger, and a PostgreSQL function with `BEGIN ATOMIC ... END`. Put such an object alone in a file whose first line is `-- migrate:no-split`; the file is then sent as one statement. Without the directive the run fails when the migrations are loaded, naming the file. `DELIMITER` is a command of the `mysql` client, not SQL, and is always refused. PostgreSQL bodies in dollar quotes (`$$ ... $$`) need no directive.
- Statements are split at semicolons and sent one by one; no multi-statement driver mode is needed. The splitter follows each dialect's rules for quotes, comments (`--`, `/* */`, `#` on MySQL), backslash escapes (MySQL strings and PostgreSQL `E'..'`) and PostgreSQL `$tag$` bodies.

**SQL without migrations: tables from structs.** For tests, prototypes and tools, `EnsureTable` derives the table from the struct (name, `json` tags, an optional `sql` tag) and, with `WithSchema`, from the schema of the collection, on all three dialects. It creates what is missing and never alters a table, so a schema that evolves belongs in migrations; `sql.CreateTableSQL(dialect, model)` prints the statements to start one from. See [dependencies/sql](../../dependencies/sql/README.md#tables-from-structs).

```go
err := db.(*sql.SQL).EnsureTable(ctx, &Note{}, sql.WithSchema(notesSchema))
```

**MongoDB and the mock: ensure indexes at startup.**

```go
err := database.EnsureIndexes(ctx, db, "notes",
	database.Index{Fields: []string{"id"}, Unique: true},
	database.Index{Fields: []string{"owner", "-create_time", "-id"}},
)
```

It is idempotent and safe from several replicas (`createIndexes` is a no-op for an identical index). A collection that is not there yet is created: MongoDB does that along with the first index, and where a database that is compatible with it refuses the index instead, `EnsureIndexes` does. An index with the same name or keys but other options is an error: that is drift, not a race. The mock keeps no indexes but enforces the unique ones, so duplicate inserts are `AlreadyExists` in tests as in production. `EnsureIndexes` also works on SQL (the table must exist; `CREATE INDEX IF NOT EXISTS` on PostgreSQL and SQLite, a tolerated duplicate on MySQL), but migrations are the better home for SQL indexes. `NewDBStore` in the example shows one startup path for all engines: migrate on SQL, ensure indexes elsewhere.

**A unique value that not every record has.** On MongoDB and the mock a unique index compares the records without the field too, so the second of them is a duplicate of the first. A `Sparse` index leaves out the records in which one of its fields is not stored: any number can be without it, and no two have the same value.

```go
type Job struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Key  string `json:"key,omitempty"` // not stored when it is empty
}

err := database.EnsureIndexes(ctx, db, "jobs",
	database.Index{Fields: []string{"id"}, Unique: true},
	database.Index{Fields: []string{"kind", "key"}, Unique: true, Sparse: true},
)
```

The field needs the option `omitempty`, for an empty text or a null that is stored is a value. SQL needs no such option: there a NULL is never the same as another one. MongoDB uses a sparse index for the queries that ask for values of all its fields; the others need an index of their own.

## Transactions

```go
err := database.Transact(ctx, db, func(ctx context.Context, tx database.Database) error {
	notes := s.notes.WithDB(tx).Scope(owner) // the same collection on the transaction handle
	if err := notes.Create(ctx, row); err != nil {
		return err // rolls back
	}
	_, err := tx.UpdateOne(ctx, "counters", cond, set)
	return err // nil commits
})
```

`Transact` commits when the function returns nil and rolls back on an error or a panic. Reads through `tx` see the transaction's own writes. MySQL, PostgreSQL and SQLite always support it (SQLite runs one write transaction at a time; the others wait up to the busy timeout); MongoDB needs a replica set or mongos. The mock restores a snapshot on rollback (all-or-nothing for one transaction; it does not isolate concurrent ones). A transaction the engine aborts because of a conflict with another one is `database.IsConflict`.

Most single-record writes do not need a transaction: compare-and-swap on a version is cheaper and works on a standalone MongoDB too.

### Locks

What a transaction has read may be changed by others before it writes. `database.WithLock` returns a handle of the same transaction whose reads (`Find`, `FindOne`, `FindAfter`, `FindRows`, page queries, `Repo.Get`, `Repo.List`) lock the records that they return, until the transaction ends. Others can read them, but not change, delete or lock them.

- `database.ForUpdate` waits for a record that somebody else has locked, and reads what that one has made of it.
- `database.SkipLocked` leaves such records out. This is how several workers take from one queue:

```go
err := database.Transact(ctx, db, func(ctx context.Context, tx database.Database) error {
	queue, err := database.WithLock(tx, database.SkipLocked)
	if err != nil {
		return err
	}
	var jobs []*Job
	if err := queue.Find(ctx, "jobs", database.C{{Key: "state", Value: "open"}}, []string{"create_time"}, 10, &jobs); err != nil {
		return err
	}
	for _, job := range jobs { // nobody else has them
		...
	}
	return nil // the commit releases them
})
```

Such a queue needs an index on the fields of its conditions followed by those of its order, here `(state, create_time)`. MySQL locks every record that it looks at, and without this index it looks at all of them. Outside of a transaction `WithLock` is `FailedPrecondition`. On SQLite it has nothing to do, because a transaction is alone from its beginning. On MongoDB and in the mock it is `Unimplemented`: there, take a job with an update that asks for its state (`{state: open}` → `taken`), which only one caller wins.

## Readiness, tracing and metrics

```go
gs.AddHealthChecker(database.HealthCheck(cfg.Dependencies.DB)) // /readyz and gRPC health follow the database
```

The check pings the engine with a 3 s timeout.

Every `Repo` operation runs in an OpenTelemetry client span named `<operation> <table>` (`get notes`, `list notes`, ...) with `db.system.name`, `db.operation.name` and `db.collection.name`, and is observed in the Prometheus histogram `db_client_operation_duration_seconds{db_system_name, db_operation_name, db_collection_name, error_type}` (the stable `db.client.operation.duration` convention). `NotFound`, `AlreadyExists`, `Aborted` and `InvalidArgument` are recorded in `error_type` but do not mark the span as failed. Calls on the raw `Database` interface are not instrumented.

## Testing

- Unit-test services against the mock: `database.New(ctx, "mock://local/"+t.Name())`. It implements unique indexes (after `EnsureIndexes`), range conditions and conditions on lists, changes in one step, `InsertNew` and `Upsert`, keyset queries and rollback, and returns the same error codes as the real engines. It has no locks: test code that uses `WithLock` with SQLite.
- [`dependencies/database/dbtest`](../../dependencies/database/dbtest/dbtest.go) is the conformance suite every backend of this module passes: CRUD and error codes, conditions, changes in one step, scoping, compare-and-swap under concurrent writers, keyset paging and tokens, transactions, closing (for a backend of your own, set `Options.Open`). Run it against real engines with

  ```bash
  TEST_POSTGRES_URI='postgres://user:pass@host:5432/db?sslmode=disable' \
  TEST_MYSQL_URI='mysql://user:pass@host:3306/db?parseTime=true&loc=UTC' \
  TEST_MONGODB_URI='mongodb://host:27017/db?directConnection=true' \
  go test ./dependencies/...
  ```

  Without the variables those tests are skipped and only the mock and SQLite (embedded, a temporary file) run.
- For tests that need real SQL (migrations, constraints, raw statements) without a server, use SQLite: `database.New(ctx, "sqlite::memory:")`.
- Give your store one behaviour suite and run it the same way; `examples/internal/notestore/store_test.go` is the template.

## Package documentation

- [dependencies/database](../../dependencies/database/README.md): interface details and transactions
- [dependencies/sql](../../dependencies/sql/README.md): MySQL/PostgreSQL/SQLite adapter, tables from structs (`EnsureTable`)
- [dependencies/sql/migrate](../../dependencies/sql/migrate/migrate.go): forward-only migration runner
- [dependencies/database/dbtest](../../dependencies/database/dbtest/dbtest.go): conformance suite
- [examples/internal/notestore](../../examples/internal/notestore): the worked repository example
- [dependencies/database/mock](../../dependencies/database/mock/README.md): in-memory implementation for tests
