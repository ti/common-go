# sql

MySQL, PostgreSQL and SQLite implementation of [`database.Database`](../database/README.md). Importing the package registers the `mysql` and `postgres` schemes; importing [`dependencies/sql/sqlite`](sqlite/sqlite.go) registers `sqlite` and links its driver.

```go
import (
	"github.com/ti/common-go/dependencies/database"
	_ "github.com/ti/common-go/dependencies/sql"
)

db, err := database.New(ctx, "mysql://app:secret@db:3306/app?charset=utf8mb4&parseTime=true")
db, err := database.New(ctx, "postgres://app:secret@db:5432/app?sslmode=disable")

import _ "github.com/ti/common-go/dependencies/sql/sqlite"

db, err := database.New(ctx, "sqlite:///var/lib/app/app.db")
```

`sql.New(ctx, uri)` does the same without the registry. `Init` opens a `database/sql` pool and pings it with the given context. `sql.Over` takes [a pool that is open](#a-pool-of-your-own).

## Connection strings

- MySQL: write `host:port`; the adapter converts it to the driver's `tcp(host:port)` form. The driver-style `user:pass@tcp(host:3306)/db` is not a valid URL and fails to parse. All other query parameters go to [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql#dsn-data-source-name) (`charset`, `parseTime`, `timeout`, `readTimeout`, ...).
- PostgreSQL: a standard [lib/pq](https://pkg.go.dev/github.com/lib/pq) URL (`sslmode`, `connect_timeout`, `application_name`, ...).
- SQLite: see [SQLite](#sqlite).
- Options the adapter reads itself:
  - `loc=UTC`: time zone used for time values (default: the process's local zone; also passed to the MySQL driver; on SQLite only the zone of the values read back);
  - `compact`: MariaDB-compatible query forms;
  - `bustedIndex`: avoid JSON indexes (MySQL 5.7 and older);
  - `updateTime=<field>`: says that every write of yours changes this field, so that an `UpdateOne` which changes nothing has found no record. It is `NotFound` then, and `ReplaceOne` inserts. The adapter does not write the field, and a handle of `GetDatabase` or of a transaction does without the option;
  - `maxIdleConns` (16), `connMaxIdleTime` (3m), `maxOpenConns` (no limit): the pool, see [Databases](../../docs/guides/database.md#connection-strings).

The database name in the path is required for queries; `EnsureDatabase` creates it.

## A pool of your own

`sql.Over(pool, scheme)` is the adapter over a `*sql.DB` that the program has opened itself, for what an address cannot say: a connector that sets an option of the socket, a setting for each connection, a driver that traces. The limits of such a pool are those that the program sets; the defaults of an address do not apply.

```go
connector, err := pq.NewConnector(uri)
...
pool := sql.OpenDB(connector) // database/sql
pool.SetMaxOpenConns(20)
db, err := commonsql.Over(pool, "postgres") // this package
```

- The scheme is `mysql`, `postgres` or `sqlite`. The pool is of the driver that `New` has for it, because the codes of errors come from its types; a driver around it has to pass them on.
- Times are written and read in UTC. The driver of MySQL must not have another `loc`; it is UTC by default.
- On SQLite the program sets what the adapter adds to an address (the table below), `_txlock=immediate` and the `busy_timeout` above all.
- `Close` closes the pool. `EnsureDatabase` and `AutoExpirieData` need an address, and are `FailedPrecondition`.

## SQLite

An embedded database in one file: no server, a good fit for single-instance services, edge deployments, CLIs and tests that want real SQL. The driver is [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite) (pure Go, no cgo, SQLite 3.5x). It is a separate import because it is large; programs that only use MySQL or PostgreSQL do not link it.

| URI | Database |
|---|---|
| `sqlite:///var/lib/app/app.db` | an absolute path |
| `sqlite:data/app.db` | a path relative to the working directory |
| `sqlite::memory:` | in memory, private to the handle, gone when it is closed |

The file is created when it is missing; its directory must exist. `sqlite://data/app.db` (two slashes and a relative path) is an error, because `data` would be a host name.

Query parameters go to the driver and to SQLite: `_pragma=name(value)` (repeatable), `_txlock`, `mode=ro`, ... The adapter adds what a service needs and SQLite does not default to, unless the URI sets it:

| Default | Why |
|---|---|
| `journal_mode(WAL)`, `synchronous(NORMAL)` (files) | readers and the writer do not block each other |
| `busy_timeout(5000)` | a statement waits for a lock instead of failing at once |
| `foreign_keys(1)` | SQLite does not enforce foreign keys otherwise |
| `_txlock=immediate` | a transaction queues for the write lock when it begins; a deferred one that reads and then writes fails without waiting when another writer got in between |

What to know:

- **One writer at a time.** Writes wait for each other up to the busy timeout and are then `Aborted` (`database.IsConflict`). A transaction is alone from its beginning, so `database.WithLock` works and has nothing to do. All replicas must be on the same host: do not put the file on a network file system.
- **Times** are text in UTC with microseconds (`2026-03-04 05:06:07.123456`), whatever `loc` says, so that they compare and sort correctly and work with SQLite's date functions. Declare the column `text` (or `datetime`).
- **Slices, maps and structs** are JSON text; declare the column `text`. Conditions on lists and [inside JSON](#inside-a-json-column) use `json_each` / `json_extract`.
- **Migrations**: files named `NNNN_name.sqlite.sql` are SQLite only. A run is one transaction, see [Migrations](#migrations).
- **In memory**: the connections of the handle share one database (SQLite's `memdb` VFS); two handles opened with `sqlite::memory:` do not.
- `AutoExpirieData` is `Unimplemented` (it needs the MySQL event scheduler), `EnsureDatabase` does nothing, and `GenerateScheme` and the JSON forms of `EnsureIndex` produce MySQL DDL. Cursor queries (`StreamQuery`) need an `_id integer PRIMARY KEY AUTOINCREMENT` column, like on the other engines.

## Mapping

Rows map to structs by `json` tags. Nested structs, slices and maps are stored as JSON columns; `google.protobuf.Timestamp` and wrapper types are supported. Use pointer fields to distinguish NULL from zero values. The fields of an embedded struct, or of a pointer to one, are columns of the same table; its type has to be exported, else they are not stored.

```go
type User struct {
	UserID    string     `json:"user_id"`
	Name      string     `json:"name"`
	Tags      []string   `json:"tags,omitempty"` // JSON column
	CreatedAt time.Time  `json:"created_at"`
	SeenAt    *time.Time `json:"seen_at"`       // NULL when nil
	Age       *int32     `json:"age,omitempty"` // NULL when nil
}
```

- A zero `time.Time` is no value either: an insert leaves the column to its default, a replacement writes NULL.
- A `*string` is stored as JSON, with its quotes, so a condition with the text does not find it. Use a `string` for what you look for.
- A list of messages has the JSON names of their fields (`userId`), a single message those of the proto (`user_id`). A condition inside the column needs the name that is stored: `members[*].userId`, `owner.user_id`. On MongoDB both have those of the proto.
- A value that no column can hold (a function or a channel in a map, a message with a text that is not UTF-8) is `InvalidArgument`, and nothing is written.
- A struct or a message in a column is read without the fields that it does not have here, which a newer version may have written. Who writes this column again writes it without them; an update with a `database.D` leaves the columns alone that it does not name.
- The error for a column that cannot be read has its name, its type and the place in it, `column profile: unreadable as *pb.Profile (line 1:20)`, and not what is there.

## Tables from structs

`EnsureTable` creates the table of a struct, and its indexes, when they do not exist, on PostgreSQL, MySQL and SQLite. The table is named after the struct (`UserAccount` → `user_account`, or the model's `TableName()` method), the columns after the `json` tags, and the column types are the ones in [Column types](#column-types).

```go
type User struct {
	ID        string    `json:"id"`                           // "id" is the primary key by default
	Email     string    `json:"email" sql:"unique"`
	Name      string    `json:"name" sql:"size=100;notnull"`
	Tags      []string  `json:"tags"`
	Balance   float64   `json:"balance" sql:"type=decimal(12,2)"`
	CreatedAt time.Time `json:"created_at" sql:"index"`
}

err := db.(*sql.SQL).EnsureTable(ctx, &User{})                // table "user"
```

The optional `sql` tag is a list separated by semicolons:

| Option | Meaning |
|---|---|
| `pk` | part of the primary key, in field order (default: the column `id`) |
| `unique`, `index` | a unique / plain index on the column |
| `notnull` | `NOT NULL` (other columns are nullable: `InsertOne` omits empty fields) |
| `size=N` | `varchar(N)` instead of the default string type |
| `type=T` | the column type, verbatim, on every dialect |

Options do the same for structs that cannot carry tags (generated code) and for what a tag cannot say:

| Option | Meaning |
|---|---|
| `WithTableName(name)` | the table name |
| `WithPrimaryKey(fields...)` | the primary key |
| `WithIndexes(database.Index{Fields: []string{"owner", "-created_at"}, Unique: false})` | composite and descending indexes |
| `WithColumnType(field, type)` | a column type |
| `WithSchema(schema)` | take table, key and access path from the `database.Schema` of a collection: `Key` is the primary key, `Scope` is `NOT NULL`, and the index that serves `Repo.List` (`Scope`, `OrderBy`, `Key`) is created |
| `WithAutoID()` | add the auto-increment `_id` column that `StreamQuery` pages on; it becomes the primary key and the declared key a unique index |
| `WithProjectColumn()` | add the `project` column of `GetDatabase` views, in front of the primary key and of every index |

```go
var notes = database.Schema{Table: "notes", Scope: "owner", Version: "etag", OrderBy: []string{"-create_time", "-id"}}

err := db.(*sql.SQL).EnsureTable(ctx, &Note{}, sql.WithSchema(notes))
repo := database.MustCollection[Note](db, notes)
```

What to know:

- **It never changes an existing table.** A field added to the struct later is not added to the table. `EnsureTable` suits tests, prototypes and tools; for a schema that evolves, print the statements into a migration file and continue with [migrations](#migrations): `stmts, err := sql.CreateTableSQL(migrate.Postgres, &User{})` returns them for any dialect without a connection.
- It is idempotent (`IF NOT EXISTS`) and may be called by every replica at startup.
- String columns that identify a record (primary key, unique columns, and the `Scope` and `Version` of a schema) compare bytewise on every engine: `COLLATE "C"` on PostgreSQL, `utf8mb4_bin` on MySQL. On MySQL, strings in a key or an index are `varchar(255)`, other strings `text`.
- The fields of an embedded struct are columns of the table, in its place.

## Counters

`IncrCounter`, `DecrCounter` and `GetCounter` ([contract](../../docs/guides/database.md#counters)) work on a table with the columns `project`, `key` and `count` and a unique key on `(project, key)`. `(*SQL).EnsureCounterTable(ctx, table)` creates it on the three dialects; in a migration, write the same table by hand (`dependencies/database/dbtest/migrations/0002_counters.*.sql`).

## Other schema helpers

| Function | Purpose |
|---|---|
| `(*SQL).EnsureDatabase(ctx)` | Create the database if needed |
| `(*SQL).EnsureIndex(ctx, table, fields, unique, reverse)` | Create an index if needed (MySQL forms for array and JSON-key indexes); prefer `EnsureIndexes` |
| `(*SQL).AutoExpirieData(ctx, table, expiresAtField)` | Delete rows after the time in `expiresAtField` (MySQL) |
| `sql.GenerateScheme`, `sql.TransformScheme` | Deprecated: MySQL only, no keys or indexes. Use `CreateTableSQL` / `EnsureTable` |

## Migrations

```go
//go:embed migrations/*.sql
var migrations embed.FS

err := db.(*sql.SQL).Migrate(ctx, migrations, migrate.WithDir("migrations"))
```

[`migrate`](migrate/migrate.go) applies `NNNN_name.sql` files (or `NNNN_name.postgres.sql` / `NNNN_name.mysql.sql` / `NNNN_name.sqlite.sql`) in order, once, forward only. Applied files are recorded with a checksum in `schema_migrations` and may not be edited afterwards. The run holds a session lock (`pg_advisory_lock` / `GET_LOCK`; on SQLite the run is one `BEGIN IMMEDIATE` transaction, so a failing run leaves nothing behind), so every replica can call it at startup. Files are split at semicolons; an object whose body contains semicolons (MySQL `BEGIN ... END`, a SQLite trigger, PostgreSQL `BEGIN ATOMIC`) goes alone into a file that starts with `-- migrate:no-split`. `migrate.Up(ctx, *sql.DB, dialect, fsys)` works with any `database/sql` pool.

A program that is older than its tables does not start: a replica of the release before that is started again while a new one is rolled out, or a way back. `migrate.WithNewer()` lets it start. Then a migration has to keep the release before it working: it adds, and what nobody reads any more goes with a later release.

## Column types

| Go field | PostgreSQL | MySQL | SQLite |
|---|---|---|---|
| `string`, numbers, `bool` | `text`/`varchar`, `bigint`, `boolean` | `varchar`, `bigint`, `tinyint(1)` | `text`, `integer`, `real` |
| `time.Time`, `*time.Time`, `*timestamppb.Timestamp` | `timestamptz(6)` | `datetime(6)` | `text` |
| lists of texts, numbers or bools: `[]string`, `[]int64`, `[]bool` | `text[]`, `bigint[]`, `boolean[]` | `json` | `text` |
| everything else: structs, maps, `any`, `json.RawMessage`, `[]byte`, and lists of these, of times or of lists | `jsonb` / `json` | `json` | `text` |

Times are written with microseconds in the `loc` zone (PostgreSQL also gets the UTC offset); set `loc=UTC`. A `Timestamp` is written to the second. SQLite always stores UTC.

An update with a `database.D` does not know the column. On PostgreSQL a list in it is an array, unless it has objects or lists in it, and a text is a text everywhere. For a column with JSON give it as JSON: `{Key: "extra", Value: json.RawMessage(data)}`.

`database.AddToSet` and `database.Pull` change a list in the `UPDATE` itself: with `array_append` and `array_remove` on PostgreSQL, with JSON functions on MySQL and SQLite. With `compact` they are refused, because these functions are not tested on MariaDB. `database.Inc` is `COALESCE(col, 0) + ?`.

## Conditions on lists

| | PostgreSQL | MySQL | SQLite |
|---|---|---|---|
| `Contains`, `ContainsAll` | `col @> ?` | `JSON_CONTAINS(col, ?)` | `json_each` |
| `ContainsAny` | `col && ?` | `JSON_OVERLAPS(col, ?)` (8.0.17+) | `json_each` |
| An index for them | GIN | a multi-valued index | none |

`EnsureIndexes` does not make such an index. Put it into a [migration](#migrations):

```sql
-- PostgreSQL, for text[] and for bigint[]
CREATE INDEX notes_labels ON notes USING gin (labels);

-- MySQL: with the type of the members. A longer text than CHAR(64) is refused by an insert.
CREATE INDEX notes_labels ON notes ((CAST(labels AS CHAR(64) ARRAY)));
CREATE INDEX notes_numbers ON notes ((CAST(numbers AS SIGNED ARRAY)));
```

## Inside a JSON column

MySQL and SQLite have conditions on what is inside a JSON column. On PostgreSQL they are `Unimplemented`: give the value a column of its own.

| Key | It is about |
|---|---|
| `profile.city` | the field `city` of the object |
| `groups[*].id` | the field `id` of one of the objects in the list, whichever it is |
| `groups[2].id` | the field `id` of the third one |

On MySQL, `groups[*].id` has the operator `Eq` only, and there is no `In` and `Nin` for any of the three; with `compact` there is `Eq` alone. What an engine does not have is `InvalidArgument`, and so is a time, which JSON has only as a text with a zone of its own. nil stands for no value (`Eq`) or for one (`Ne`), but not with `[*]`; the `null` of JSON is no value.

The update key `-groups[*].id` removes the objects with this `id` from the list: `database.D{{Key: "-groups[*].id", Value: "g1"}}`.

## Queries

Everything else is the shared interface ([docs/guides/database.md](../../docs/guides/database.md)): `Insert`/`InsertOne`, `InsertNew`/`Upsert`, `Find`/`FindOne`/`FindRows`, `Update`/`UpdateOne` with `database.D`, `Replace`, `Delete`, `Count`, `Exist`, counters, transactions and locks, and `query.PageQuery` / `query.StreamQuery` for paging.

- **`Insert` of a slice** is one `INSERT`, with `DEFAULT` for the columns that a record leaves out. It becomes several in one transaction when the values are more than a statement can have (32,766), and on SQLite, which has no `DEFAULT` there, when the records do not fill the same columns.
- **`InsertNew` and `Upsert`** are one statement, which PostgreSQL gets again when another caller has inserted the record meanwhile. They need a unique index on exactly these fields.
  - SQLite: `ON CONFLICT (keys) DO NOTHING` or `DO UPDATE SET`. Without the index it is an error.
  - PostgreSQL: `ON CONFLICT DO NOTHING`, together with the look at the record or its `UPDATE`, also for a table with partitions. With keys it would fail now and then in a table that has another unique index, when two callers have the same record at once. Without the index it is `FailedPrecondition`, and so it is for a table with a unique constraint that is `DEFERRABLE`.
  - MySQL: `ON DUPLICATE KEY UPDATE`, which knows no keys. Without the index it inserts a second record, and when another unique index refuses the record the result is `AlreadyExists`, also if the keys are there too.
- **`WithLock`** is `FOR UPDATE` or `FOR UPDATE SKIP LOCKED`. MySQL locks every record that it looks at, not only those that it returns. A queue therefore needs an index on the fields of its conditions followed by those of its order, `(state, create_time)` for example; without it the first worker locks the whole queue.
- **`FindAfter`**, and with it `Repo.List`, begins at the position of the page in an index on the fields of the conditions followed by those of the order. For an order in both directions PostgreSQL and SQLite begin at the first field, and read again on each page what has the same value there; so does SQLite when the key is an `integer PRIMARY KEY`.
- **`UpdateOne`, `DeleteOne` and `ReplaceOne`** change every record that the conditions find. Name one, by a unique key.

Errors are gRPC statuses:

| Code | From the server |
|---|---|
| `NotFound` | no rows |
| `AlreadyExists` | a duplicate key |
| `Aborted` | a deadlock, a serialization failure, a lock that did not come in time (`lock_timeout`, `innodb_lock_wait_timeout`) or at once (`NOWAIT`), a busy SQLite database |
| `Canceled`, `DeadlineExceeded` | the context has ended; `DeadlineExceeded` also when a statement took longer than the server allows (`statement_timeout`, `max_execution_time`) |
| `Unavailable` | the connection is gone, the server shuts down or takes no more connections |
| `InvalidArgument` | a NULL where the column wants a value |

Table names, condition and update keys, and sort and select fields are checked against a strict grammar (letters, digits, underscores, plus the JSON key forms) and are `InvalidArgument` otherwise; values are always bound parameters.

A handle from `WithTransaction` runs its reads and writes in the transaction. `Update`, `UpdateOne` and `Delete` refuse an empty condition (`InvalidArgument`). The adapter also implements `FindAfter` (keyset), `EnsureIndexes` and `HealthCheck`; see the guide.
