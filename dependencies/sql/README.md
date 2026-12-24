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

`sql.New(ctx, uri)` does the same without the registry. `Init` opens a `database/sql` pool and pings it with the given context.

## Connection strings

- MySQL: write `host:port`; the adapter converts it to the driver's `tcp(host:port)` form. The driver-style `user:pass@tcp(host:3306)/db` is not a valid URL and fails to parse. All other query parameters go to [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql#dsn-data-source-name) (`charset`, `parseTime`, `timeout`, `readTimeout`, ...).
- PostgreSQL: a standard [lib/pq](https://pkg.go.dev/github.com/lib/pq) URL (`sslmode`, `connect_timeout`, `application_name`, ...).
- SQLite: see [SQLite](#sqlite).
- Options the adapter reads itself:
  - `loc=UTC`: time zone used for time values (default: the process's local zone; also passed to the MySQL driver; on SQLite only the zone of the values read back);
  - `compact`: MariaDB-compatible query forms;
  - `bustedIndex`: avoid JSON indexes (MySQL 5.7 and older);
  - `updateTime=<field>`: field updated automatically on writes.

The database name in the path is required for queries; `EnsureDatabase` creates it.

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

- **One writer at a time.** Writes wait for each other up to the busy timeout and are then `Aborted` (`database.IsConflict`). All replicas must be on the same host: do not put the file on a network file system.
- **Times** are text in UTC with microseconds (`2026-03-04 05:06:07.123456`), whatever `loc` says, so that they compare and sort correctly and work with SQLite's date functions. Declare the column `text` (or `datetime`).
- **Slices, maps and structs** are JSON text; declare the column `text`. `database.Contains` and conditions inside JSON (`profile.city`, `groups[*].id`) use `json_each` / `json_extract`.
- **Migrations**: files named `NNNN_name.sqlite.sql` are SQLite only. A run is one transaction, see [Migrations](#migrations).
- **In memory**: the connections of the handle share one database (SQLite's `memdb` VFS); two handles opened with `sqlite::memory:` do not.
- `AutoExpirieData` is `Unimplemented` (it needs the MySQL event scheduler), `EnsureDatabase` does nothing, and `GenerateScheme` and the JSON forms of `EnsureIndex` produce MySQL DDL. Cursor queries (`StreamQuery`) need an `_id integer PRIMARY KEY AUTOINCREMENT` column, like on the other engines.

## Mapping

Rows map to structs by `json` tags. Nested structs, slices and maps are stored as JSON columns; `google.protobuf.Timestamp` and wrapper types are supported. Use pointer fields to distinguish NULL from zero values.

```go
type User struct {
	UserID    string    `json:"user_id"`
	Name      string    `json:"name"`
	Tags      []string  `json:"tags,omitempty"`  // JSON column
	CreatedAt time.Time `json:"created_at"`
	Age       *int32    `json:"age,omitempty"`   // NULL when nil
}
```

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
- An embedded struct is flattened into the table when it is embedded as a pointer and is the first field, which is how the adapter reads and writes it; any other embedding is an error.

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

## Column types

| Go field | PostgreSQL | MySQL | SQLite |
|---|---|---|---|
| `string`, numbers, `bool` | `text`/`varchar`, `bigint`, `boolean` | `varchar`, `bigint`, `tinyint(1)` | `text`, `integer`, `real` |
| `time.Time`, `*timestamppb.Timestamp` | `timestamptz(6)` | `datetime(6)` | `text` |
| `[]string`, `[]int64` (scalars) | `text[]`, `bigint[]` | `json` | `text` |
| structs, maps, slices of structs | `jsonb` / `json` | `json` | `text` |

Times are written with microseconds in the `loc` zone (PostgreSQL also gets the UTC offset); set `loc=UTC`. SQLite always stores UTC. `database.Contains` is `? = ANY(col)` on PostgreSQL, `? MEMBER OF(col)` on MySQL 8.0.17+ and `EXISTS (SELECT 1 FROM json_each(col) WHERE value = ?)` on SQLite.

`database.AddToSet` and `database.Pull` change a list in the `UPDATE` itself: with `array_append` and `array_remove` on PostgreSQL, with JSON functions on MySQL and SQLite. With `compact` they are refused, because these functions are not tested on MariaDB. `database.Inc` is `COALESCE(col, 0) + ?`.

## Queries

Everything else is the shared interface ([docs/guides/database.md](../../docs/guides/database.md)): `Insert`/`InsertOne` (a slice becomes one multi-row INSERT), `Find`/`FindOne`/`FindRows`, `Update`/`UpdateOne` with `database.D`, `Replace`, `Delete`, `Count`, `Exist`, counters, transactions, and `query.PageQuery` / `query.StreamQuery` for paging.

Errors are gRPC statuses: no rows is `NotFound`, a duplicate key `AlreadyExists`, a deadlock, lock timeout, serialization failure or busy SQLite database `Aborted`, a canceled context `Canceled`, an expired one `DeadlineExceeded`.

Table names, condition and update keys, and sort and select fields are checked against a strict grammar (letters, digits, underscores, plus the JSON key forms) and are `InvalidArgument` otherwise; values are always bound parameters.

A handle from `WithTransaction` runs its reads and writes in the transaction. `Update`, `UpdateOne` and `Delete` refuse an empty condition (`InvalidArgument`). The adapter also implements `FindAfter` (keyset), `EnsureIndexes` and `HealthCheck`; see the guide.
