package sql_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/database/dbtest"
	"github.com/ti/common-go/dependencies/database/query"
	"github.com/ti/common-go/dependencies/sql"
	"github.com/ti/common-go/dependencies/sql/migrate"
)

type SchemaAudit struct {
	CreatedAt time.Time              `json:"created_at" sql:"index"`
	UpdatedAt *timestamppb.Timestamp `json:"updated_at"`
}

type SchemaAddress struct {
	City string `json:"city"`
}

// UserAccount exercises every kind of column.
type UserAccount struct {
	*SchemaAudit
	ID      string            `json:"id"`
	Email   string            `json:"email,omitempty" sql:"unique"`
	Name    string            `json:"name" sql:"size=100;notnull"`
	Bio     string            `json:"bio"`
	Age     *int32            `json:"age,omitempty"`
	Logins  uint32            `json:"logins"`
	Score   float64           `json:"score"`
	Balance float64           `json:"balance" sql:"type=decimal(12,2)"`
	Active  bool              `json:"active"`
	Tags    []string          `json:"tags"`
	Ranks   []int64           `json:"ranks"`
	Address *SchemaAddress    `json:"address"`
	Attrs   map[string]string `json:"attrs"`
	Secret  string            `json:"-"`
	NoTag   string
}

func TestCreateTableSQL(t *testing.T) {
	want := map[string][]string{
		migrate.Postgres: {`CREATE TABLE IF NOT EXISTS "user_account" (
    "created_at" timestamptz(6),
    "updated_at" timestamptz(6),
    "id" text COLLATE "C" NOT NULL,
    "email" text COLLATE "C",
    "name" varchar(100) NOT NULL,
    "bio" text,
    "age" bigint,
    "logins" bigint,
    "score" double precision,
    "balance" decimal(12,2),
    "active" boolean,
    "tags" text[],
    "ranks" bigint[],
    "address" jsonb,
    "attrs" jsonb,
    "notag" text,
    PRIMARY KEY ("id")
)`,
			`CREATE INDEX IF NOT EXISTS "idx_user_account_created_at" ON "user_account" ("created_at")`,
			`CREATE UNIQUE INDEX IF NOT EXISTS "idx_user_account_email_uniq" ON "user_account" ("email")`,
		},
		migrate.MySQL: {"CREATE TABLE IF NOT EXISTS `user_account` (\n" +
			"    `created_at` datetime(6),\n" +
			"    `updated_at` datetime(6),\n" +
			"    `id` varchar(255) COLLATE utf8mb4_bin NOT NULL,\n" +
			"    `email` varchar(255) COLLATE utf8mb4_bin,\n" +
			"    `name` varchar(100) NOT NULL,\n" +
			"    `bio` text,\n" +
			"    `age` bigint,\n" +
			"    `logins` bigint unsigned,\n" +
			"    `score` double,\n" +
			"    `balance` decimal(12,2),\n" +
			"    `active` boolean,\n" +
			"    `tags` json,\n" +
			"    `ranks` json,\n" +
			"    `address` json,\n" +
			"    `attrs` json,\n" +
			"    `notag` text,\n" +
			"    PRIMARY KEY (`id`),\n" +
			"    KEY `idx_user_account_created_at` (`created_at`),\n" +
			"    UNIQUE KEY `idx_user_account_email_uniq` (`email`)\n" +
			")"},
		migrate.SQLite: {"CREATE TABLE IF NOT EXISTS `user_account` (\n" +
			"    `created_at` text,\n" +
			"    `updated_at` text,\n" +
			"    `id` text NOT NULL,\n" +
			"    `email` text,\n" +
			"    `name` text NOT NULL,\n" +
			"    `bio` text,\n" +
			"    `age` integer,\n" +
			"    `logins` integer,\n" +
			"    `score` real,\n" +
			"    `balance` decimal(12,2),\n" +
			"    `active` integer,\n" +
			"    `tags` text,\n" +
			"    `ranks` text,\n" +
			"    `address` text,\n" +
			"    `attrs` text,\n" +
			"    `notag` text,\n" +
			"    PRIMARY KEY (`id`)\n" +
			")",
			"CREATE INDEX IF NOT EXISTS `idx_user_account_created_at` ON `user_account` (`created_at`)",
			"CREATE UNIQUE INDEX IF NOT EXISTS `idx_user_account_email_uniq` ON `user_account` (`email`)",
		},
	}
	for dialect, stmts := range want {
		// A struct, a pointer and a typed nil pointer are the same model.
		for _, model := range []any{UserAccount{}, &UserAccount{}, (*UserAccount)(nil)} {
			got, err := sql.CreateTableSQL(dialect, model)
			if err != nil {
				t.Fatalf("%s: %v", dialect, err)
			}
			if !slices.Equal(got, stmts) {
				t.Errorf("%s:\n got %s\nwant %s", dialect, strings.Join(got, ";\n"), strings.Join(stmts, ";\n"))
			}
		}
	}
}

// The options: a schema of a collection, the `_id` and `project` columns,
// composite keys and indexes, column types.
func TestCreateTableSQLOptions(t *testing.T) {
	got, err := sql.CreateTableSQL(migrate.MySQL, &dbtest.Item{}, sql.WithSchema(dbtest.Schema))
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE TABLE IF NOT EXISTS `dbtest_items` (\n" +
		"    `id` varchar(255) COLLATE utf8mb4_bin NOT NULL,\n" +
		"    `owner` varchar(255) COLLATE utf8mb4_bin NOT NULL,\n" +
		"    `title` text,\n" +
		"    `body` text,\n" +
		"    `labels` json,\n" +
		"    `rank` bigint,\n" +
		"    `etag` varchar(255) COLLATE utf8mb4_bin,\n" +
		"    `create_time` datetime(6),\n" +
		"    `due_time` datetime(6),\n" +
		"    `numbers` json,\n" +
		"    `score` double,\n" +
		"    PRIMARY KEY (`id`),\n" +
		"    KEY `dbtest_items_list_idx` (`owner`, `create_time` DESC, `id` DESC)\n" +
		")"
	if len(got) != 1 || got[0] != want {
		t.Errorf("WithSchema on MySQL:\n got %s\nwant %s", strings.Join(got, ";\n"), want)
	}

	type event struct {
		Tenant string `json:"tenant" sql:"pk"`
		Seq    int64  `json:"seq" sql:"pk"`
		Kind   string `json:"kind"`
		Data   []byte `json:"data"`
	}
	got, err = sql.CreateTableSQL(migrate.Postgres, event{},
		sql.WithTableName("events"), sql.WithAutoID(), sql.WithProjectColumn(),
		sql.WithIndexes(database.Index{Fields: []string{"kind", "-seq"}}),
		sql.WithColumnType("data", "bytea"))
	if err != nil {
		t.Fatal(err)
	}
	wantPG := []string{`CREATE TABLE IF NOT EXISTS "events" (
    "_id" bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    "project" varchar(64) COLLATE "C" NOT NULL DEFAULT '',
    "tenant" text COLLATE "C" NOT NULL,
    "seq" bigint NOT NULL,
    "kind" text,
    "data" bytea
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "idx_events_tenant_seq_uniq" ON "events" ("project", "tenant", "seq")`,
		`CREATE INDEX IF NOT EXISTS "idx_events_kind_seq" ON "events" ("project", "kind", "seq" DESC)`,
	}
	if !slices.Equal(got, wantPG) {
		t.Errorf("options on PostgreSQL:\n got %s\nwant %s", strings.Join(got, ";\n"), strings.Join(wantPG, ";\n"))
	}
	// Without `_id` the project leads the primary key.
	got, err = sql.CreateTableSQL(migrate.SQLite, event{}, sql.WithProjectColumn())
	if err != nil || !strings.Contains(got[0], "PRIMARY KEY (`project`, `tenant`, `seq`)") || !strings.HasPrefix(got[0], "CREATE TABLE IF NOT EXISTS `event` (") {
		t.Errorf("project column on SQLite: %v, %v", got, err)
	}
}

type schemaNamed struct {
	ID string `json:"id"`
}

func (*schemaNamed) TableName() string { return "custom_name" }

func TestTableName(t *testing.T) {
	type HTTPLog struct{}
	type APIKey struct{}
	type user struct{}
	for want, model := range map[string]any{
		"user_account": &UserAccount{},
		"http_log":     HTTPLog{},
		"api_key":      (*APIKey)(nil),
		"user":         user{},
		"custom_name":  &schemaNamed{},
		"":             "not a struct",
	} {
		if got := sql.TableName(model); got != want {
			t.Errorf("TableName(%T) = %q, want %q", model, got, want)
		}
	}
	if got, err := sql.CreateTableSQL(migrate.SQLite, &schemaNamed{}); err != nil || !strings.Contains(got[0], "`custom_name`") {
		t.Errorf("TableName method: %v, %v", got, err)
	}
}

func TestCreateTableSQLRejects(t *testing.T) {
	type ok struct {
		ID string `json:"id"`
	}
	for what, call := range map[string]func() ([]string, error){
		"dialect":      func() ([]string, error) { return sql.CreateTableSQL("oracle", ok{}) },
		"not a struct": func() ([]string, error) { return sql.CreateTableSQL(migrate.SQLite, 42) },
		"no fields":    func() ([]string, error) { return sql.CreateTableSQL(migrate.SQLite, struct{}{}) },
		"table name": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithTableName("t; DROP TABLE x"))
		},
		"unnamed struct": func() ([]string, error) { return sql.CreateTableSQL(migrate.SQLite, struct{ ID string }{}) },
		"column name": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				ID string `json:"id) --"`
			}{}, sql.WithTableName("t"))
		},
		"duplicate column": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				X string `json:"a"`
				A string
			}{}, sql.WithTableName("t"))
		},
		"embedded value": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				SchemaAudit
				ID string `json:"id"`
			}{}, sql.WithTableName("t"))
		},
		"embedded later": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				ID string `json:"id"`
				*SchemaAudit
			}{}, sql.WithTableName("t"))
		},
		"tag option": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				A string `json:"a" sql:"primary"`
			}{}, sql.WithTableName("t"))
		},
		"tag size": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				A string `json:"a" sql:"size=big"`
			}{}, sql.WithTableName("t"))
		},
		"tag type": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				A string `json:"a" sql:"type=text); DROP TABLE x; --"`
			}{}, sql.WithTableName("t"))
		},
		"option type": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithColumnType("id", "text, x int"))
		},
		"type of nobody": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithColumnType("nope", "text"))
		},
		"primary key": func() ([]string, error) { return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithPrimaryKey("nope")) },
		"index field": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithIndexes(database.Index{Fields: []string{"-nope"}}))
		},
		"empty index": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithIndexes(database.Index{}))
		},
		"index twice": func() ([]string, error) {
			idx := database.Index{Fields: []string{"id"}}
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithIndexes(idx, idx))
		},
		"scope of nobody": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, ok{}, sql.WithSchema(database.Schema{Table: "t", Scope: "owner"}))
		},
		"_id twice": func() ([]string, error) {
			return sql.CreateTableSQL(migrate.SQLite, struct {
				ID int64 `json:"_id"`
			}{}, sql.WithTableName("t"), sql.WithAutoID())
		},
	} {
		if got, err := call(); err == nil {
			t.Errorf("%s: want an error, got %v", what, got)
		}
	}
}

// The generated table is the one the adapter reads and writes: a record
// with every kind of field comes back as it was written.
func TestEnsureTable(t *testing.T) {
	eachEngine(t, func(t *testing.T, uri string) {
		ctx := t.Context()
		db, err := database.New(ctx, uri)
		if err != nil {
			t.Fatal(err)
		}
		raw := db.(*sql.SQL)
		const table = "dbtest_user_account"
		// Also runs as cleanup, when t.Context() is already cancelled.
		drop := func() { _, _ = raw.ExecQuery(context.Background(), "DROP TABLE IF EXISTS `"+table+"`") }
		drop()
		t.Cleanup(func() {
			drop()
			_ = db.Close(context.Background())
		})
		opts := []sql.TableOption{sql.WithTableName(table), sql.WithAutoID()}
		// Twice, as replicas starting one after the other do.
		for range 2 {
			if err := raw.EnsureTable(ctx, &UserAccount{}, opts...); err != nil {
				t.Fatalf("EnsureTable: %v", err)
			}
		}
		if raw.Dialect() == "" {
			t.Error("Dialect is empty")
		}
		age := int32(30)
		at := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC)
		in := &UserAccount{
			SchemaAudit: &SchemaAudit{CreatedAt: at, UpdatedAt: timestamppb.New(at)},
			ID:          "u1", Email: "a@example.com", Name: "Ann", Bio: strings.Repeat("long ", 200), Age: &age,
			Logins: 7, Score: 1.5, Balance: 12.25, Active: true, Tags: []string{"x", "y"}, Ranks: []int64{3, 1},
			Address: &SchemaAddress{City: "Oslo"}, Attrs: map[string]string{"k": "v"}, NoTag: "n",
		}
		if err := db.InsertOne(ctx, table, in); err != nil {
			t.Fatalf("InsertOne: %v", err)
		}
		var got UserAccount
		if err := db.FindOne(ctx, table, database.C{{Key: "id", Value: "u1"}}, &got); err != nil {
			t.Fatalf("FindOne: %v", err)
		}
		if got.ID != in.ID || got.Email != in.Email || got.Name != in.Name || got.Bio != in.Bio ||
			got.Age == nil || *got.Age != age || got.Logins != in.Logins || got.Score != in.Score ||
			got.Balance != in.Balance || !got.Active || !slices.Equal(got.Tags, in.Tags) ||
			!slices.Equal(got.Ranks, in.Ranks) || got.Address == nil || got.Address.City != "Oslo" ||
			got.Attrs["k"] != "v" || got.NoTag != "n" {
			t.Fatalf("read back %+v\nwant      %+v", got, in)
		}
		if !got.CreatedAt.Equal(at) || got.UpdatedAt.GetSeconds() != at.Unix() {
			t.Fatalf("times: %s, %v", got.CreatedAt, got.UpdatedAt)
		}
		// The declared key and the unique tag are enforced; with WithAutoID
		// the key is a unique index.
		if err := db.InsertOne(ctx, table, &UserAccount{ID: "u1", Name: "dup"}); !database.IsAlreadyExists(err) {
			t.Errorf("duplicate id: %v", err)
		}
		if err := db.InsertOne(ctx, table, &UserAccount{ID: "u2", Name: "dup", Email: "a@example.com"}); !database.IsAlreadyExists(err) {
			t.Errorf("duplicate email: %v", err)
		}
		if err := db.InsertOne(ctx, table, &UserAccount{ID: "u3"}); err == nil {
			t.Error("notnull name: want an error")
		}
		if err := db.InsertOne(ctx, table, &UserAccount{ID: "u4", Name: "Bob"}); err != nil {
			t.Fatalf("a record with only the required fields: %v", err)
		}
		var rows []*UserAccount
		if err := db.Find(ctx, table, database.C{{Key: "tags", Value: "y", C: database.Contains}}, nil, 0, &rows); err != nil || len(rows) != 1 {
			t.Errorf("Contains on the generated column: %d rows, %v", len(rows), err)
		}
		// `_id` serves cursor queries.
		out, err := query.StreamQuery[UserAccount](ctx, db, table, &database.StreamQueryRequest{Limit: 10, NoCount: true})
		if err != nil || len(out.Data) != 2 || out.Data[0].ID != "u4" {
			t.Errorf("StreamQuery on the generated table: %+v, %v", out, err)
		}
	})
}

// A table generated from the schema of a collection passes the conformance
// suite like the hand-written migration does.
func TestConformanceSQLiteGeneratedTable(t *testing.T) {
	db, err := database.New(t.Context(), sqliteURI(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(t.Context()) })
	if err := db.(*sql.SQL).EnsureTable(t.Context(), &dbtest.Item{}, sql.WithSchema(dbtest.Schema)); err != nil {
		t.Fatal(err)
	}
	if err := db.(*sql.SQL).EnsureTable(t.Context(), &dbtest.Member{}, sql.WithTableName(dbtest.MemberTable), sql.WithPrimaryKey("group_id", "user_id")); err != nil {
		t.Fatal(err)
	}
	if err := db.(*sql.SQL).EnsureCounterTable(t.Context(), dbtest.CounterTable); err != nil {
		t.Fatal(err)
	}
	dbtest.Run(t, db, dbtest.Options{OneWriter: true})
}
