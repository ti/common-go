package mock_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
	_ "github.com/ti/common-go/dependencies/database/mock"
)

type TestUser struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Age   int    `json:"age"`
}

func TestMockDatabase(t *testing.T) {
	ctx := t.Context()

	// Create mock database
	db, err := database.New(ctx, "mock://local/testdb")
	if err != nil {
		t.Fatal("Failed to create mock database:", err)
	}
	defer func() {
		_ = db.Close(ctx)
	}()

	t.Run("InsertOne", func(t *testing.T) {
		user := &TestUser{
			ID:    1,
			Name:  "Alice",
			Email: "alice@example.com",
			Age:   25,
		}

		err := db.InsertOne(ctx, "users", user)
		if err != nil {
			t.Fatal("Insert failed:", err)
		}
	})

	t.Run("FindOne", func(t *testing.T) {
		var user TestUser
		err := db.FindOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}},
			&user)
		if err != nil {
			t.Fatal("FindOne failed:", err)
		}

		if user.Name != "Alice" {
			t.Errorf("Expected name 'Alice', got '%s'", user.Name)
		}
		if user.Email != "alice@example.com" {
			t.Errorf("Expected email 'alice@example.com', got '%s'", user.Email)
		}
	})

	t.Run("Insert Multiple", func(t *testing.T) {
		users := []*TestUser{
			{ID: 2, Name: "Bob", Email: "bob@example.com", Age: 30},
			{ID: 3, Name: "Charlie", Email: "charlie@example.com", Age: 35},
		}

		count, err := db.Insert(ctx, "users", users)
		if err != nil {
			t.Fatal("Insert multiple failed:", err)
		}

		if count != 2 {
			t.Errorf("Expected count 2, got %d", count)
		}
	})

	t.Run("Find with Condition", func(t *testing.T) {
		var users []TestUser
		err := db.Find(ctx, "users",
			database.C{{Key: "age", Value: 25, C: database.Gt}},
			[]string{"-age"}, // Sort by age descending
			10,
			&users)
		if err != nil {
			t.Fatal("Find failed:", err)
		}

		if len(users) != 2 {
			t.Errorf("Expected 2 users, got %d", len(users))
		}

		// Check order (descending age)
		if len(users) > 0 && users[0].Age < users[len(users)-1].Age {
			t.Error("Results not sorted correctly")
		}
	})

	t.Run("Count", func(t *testing.T) {
		count, err := db.Count(ctx, "users",
			database.C{{Key: "age", Value: 25, C: database.Gte}})
		if err != nil {
			t.Fatal("Count failed:", err)
		}

		if count != 3 {
			t.Errorf("Expected count 3, got %d", count)
		}
	})

	t.Run("Update", func(t *testing.T) {
		count, err := db.UpdateOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}},
			database.D{
				{Key: "age", Value: 26},
			})
		if err != nil {
			t.Fatal("Update failed:", err)
		}

		if count != 1 {
			t.Errorf("Expected count 1, got %d", count)
		}

		// Verify update
		var user TestUser
		_ = db.FindOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}},
			&user)

		if user.Age != 26 {
			t.Errorf("Expected age 26, got %d", user.Age)
		}
	})

	t.Run("Exist", func(t *testing.T) {
		exists, err := db.Exist(ctx, "users",
			database.C{{Key: "email", Value: "alice@example.com"}})
		if err != nil {
			t.Fatal("Exist failed:", err)
		}

		if !exists {
			t.Error("Expected user to exist")
		}

		exists, err = db.Exist(ctx, "users",
			database.C{{Key: "email", Value: "nonexistent@example.com"}})
		if err != nil {
			t.Fatal("Exist failed:", err)
		}

		if exists {
			t.Error("Expected user not to exist")
		}
	})

	t.Run("Delete", func(t *testing.T) {
		count, err := db.DeleteOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}})
		if err != nil {
			t.Fatal("Delete failed:", err)
		}

		if count != 1 {
			t.Errorf("Expected count 1, got %d", count)
		}

		// Verify deletion
		var user TestUser
		err = db.FindOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}},
			&user)

		// Should return not found error
		if err == nil {
			t.Error("Expected not found error")
		}
	})

	t.Run("Counter", func(t *testing.T) {
		// A new counter: the first increment of 1 yields the start value,
		// so an increment of 5 from start 100 is 104.
		err := db.IncrCounter(ctx, "stats", "page_views", 100, 5)
		if err != nil {
			t.Fatal("IncrCounter failed:", err)
		}

		// Get counter
		value, err := db.GetCounter(ctx, "stats", "page_views")
		if err != nil {
			t.Fatal("GetCounter failed:", err)
		}

		if value != 104 {
			t.Errorf("Expected counter value 104, got %d", value)
		}

		// Decrement counter
		err = db.DecrCounter(ctx, "stats", "page_views", 5)
		if err != nil {
			t.Fatal("DecrCounter failed:", err)
		}

		value, err = db.GetCounter(ctx, "stats", "page_views")
		if err != nil {
			t.Fatal("GetCounter failed:", err)
		}

		if value != 99 {
			t.Errorf("Expected counter value 99, got %d", value)
		}
	})

	t.Run("Transaction", func(t *testing.T) {
		tx, err := db.StartTransaction(ctx)
		if err != nil {
			t.Fatal("StartTransaction failed:", err)
		}

		txDB := db.WithTransaction(ctx, tx)

		// Insert in transaction
		user := &TestUser{
			ID:    10,
			Name:  "Transaction Test",
			Email: "tx@example.com",
			Age:   40,
		}

		err = txDB.InsertOne(ctx, "users", user)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal("Insert in transaction failed:", err)
		}

		// Commit
		err = tx.Commit()
		if err != nil {
			t.Fatal("Commit failed:", err)
		}

		// Verify data was saved
		var result TestUser
		err = db.FindOne(ctx, "users",
			database.C{{Key: "id", Value: int64(10)}},
			&result)
		if err != nil {
			t.Fatal("FindOne after transaction failed:", err)
		}

		if result.Name != "Transaction Test" {
			t.Errorf("Expected name 'Transaction Test', got '%s'", result.Name)
		}
	})
}

func TestReplaceOne(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/replaceonetest")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = db.Close(ctx)
	}()

	t.Run("Replace existing document", func(t *testing.T) {
		_ = db.InsertOne(ctx, "users", &TestUser{ID: 1, Name: "Alice", Email: "alice@example.com", Age: 25})

		count, err := db.ReplaceOne(ctx, "users",
			database.C{{Key: "id", Value: int64(1)}},
			&TestUser{ID: 1, Name: "Alice Updated", Email: "alice2@example.com", Age: 26})
		if err != nil {
			t.Fatal("ReplaceOne failed:", err)
		}
		if count != 1 {
			t.Errorf("Expected count 1, got %d", count)
		}

		var result TestUser
		_ = db.FindOne(ctx, "users", database.C{{Key: "id", Value: int64(1)}}, &result)
		if result.Name != "Alice Updated" {
			t.Errorf("Expected 'Alice Updated', got '%s'", result.Name)
		}
		if result.Age != 26 {
			t.Errorf("Expected age 26, got %d", result.Age)
		}

		// Only one document should exist
		total, _ := db.Count(ctx, "users", database.C{})
		if total != 1 {
			t.Errorf("Expected 1 document after replace, got %d", total)
		}
	})

	t.Run("Upsert - insert when not found", func(t *testing.T) {
		count, err := db.ReplaceOne(ctx, "users",
			database.C{{Key: "id", Value: int64(99)}},
			&TestUser{ID: 99, Name: "New User", Email: "new@example.com", Age: 20})
		if err != nil {
			t.Fatal("ReplaceOne upsert failed:", err)
		}
		if count != 1 {
			t.Errorf("Expected count 1 for upsert, got %d", count)
		}

		var result TestUser
		err = db.FindOne(ctx, "users", database.C{{Key: "id", Value: int64(99)}}, &result)
		if err != nil {
			t.Fatal("FindOne after upsert failed:", err)
		}
		if result.Name != "New User" {
			t.Errorf("Expected 'New User', got '%s'", result.Name)
		}
	})
}

func TestReplace(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/replacetest")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = db.Close(ctx)
	}()

	// Seed two users
	_ = db.InsertOne(ctx, "users", &TestUser{ID: 1, Name: "Alice", Email: "alice@example.com", Age: 25})
	_ = db.InsertOne(ctx, "users", &TestUser{ID: 2, Name: "Bob", Email: "bob@example.com", Age: 30})

	t.Run("Replace single document by index key", func(t *testing.T) {
		count, err := db.Replace(ctx, "users", []string{"id"},
			&TestUser{ID: 1, Name: "Alice v2", Email: "aliceV2@example.com", Age: 27})
		if err != nil {
			t.Fatal("Replace failed:", err)
		}
		if count != 1 {
			t.Errorf("Expected count 1, got %d", count)
		}

		var result TestUser
		_ = db.FindOne(ctx, "users", database.C{{Key: "id", Value: int64(1)}}, &result)
		if result.Name != "Alice v2" {
			t.Errorf("Expected 'Alice v2', got '%s'", result.Name)
		}

		// Total should still be 2
		total, _ := db.Count(ctx, "users", database.C{})
		if total != 2 {
			t.Errorf("Expected 2 documents after replace, got %d", total)
		}
	})

	t.Run("Replace bulk with upsert for new doc", func(t *testing.T) {
		users := []*TestUser{
			{ID: 2, Name: "Bob v2", Email: "bob2@example.com", Age: 31},
			{ID: 3, Name: "Charlie", Email: "charlie@example.com", Age: 35}, // new
		}
		count, err := db.Replace(ctx, "users", []string{"id"}, users)
		if err != nil {
			t.Fatal("Replace bulk failed:", err)
		}
		if count != 2 {
			t.Errorf("Expected count 2, got %d", count)
		}

		// Bob should be updated
		var bob TestUser
		_ = db.FindOne(ctx, "users", database.C{{Key: "id", Value: int64(2)}}, &bob)
		if bob.Name != "Bob v2" {
			t.Errorf("Expected 'Bob v2', got '%s'", bob.Name)
		}

		// Charlie should be inserted
		var charlie TestUser
		err = db.FindOne(ctx, "users", database.C{{Key: "id", Value: int64(3)}}, &charlie)
		if err != nil {
			t.Fatal("Charlie not found after Replace upsert:", err)
		}

		// Total should now be 3
		total, _ := db.Count(ctx, "users", database.C{})
		if total != 3 {
			t.Errorf("Expected 3 documents after bulk replace, got %d", total)
		}
	})
}

func TestConditions(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/condtest")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = db.Close(ctx)
	}()

	// Insert test data
	users := []*TestUser{
		{ID: 1, Name: "Alice", Age: 20},
		{ID: 2, Name: "Bob", Age: 25},
		{ID: 3, Name: "Charlie", Age: 30},
		{ID: 4, Name: "David", Age: 35},
	}

	_, _ = db.Insert(ctx, "users", users)

	tests := []struct {
		name      string
		condition database.C
		expected  int
	}{
		{
			name: "Eq",
			condition: database.C{
				{Key: "age", Value: 25, C: database.Eq},
			},
			expected: 1,
		},
		{
			name: "Ne",
			condition: database.C{
				{Key: "age", Value: 25, C: database.Ne},
			},
			expected: 3,
		},
		{
			name: "Gt",
			condition: database.C{
				{Key: "age", Value: 25, C: database.Gt},
			},
			expected: 2,
		},
		{
			name: "Gte",
			condition: database.C{
				{Key: "age", Value: 25, C: database.Gte},
			},
			expected: 3,
		},
		{
			name: "Lt",
			condition: database.C{
				{Key: "age", Value: 30, C: database.Lt},
			},
			expected: 2,
		},
		{
			name: "Lte",
			condition: database.C{
				{Key: "age", Value: 30, C: database.Lte},
			},
			expected: 3,
		},
		{
			name: "In",
			condition: database.C{
				{Key: "age", Value: []int{20, 30}, C: database.In},
			},
			expected: 2,
		},
		{
			name: "Nin",
			condition: database.C{
				{Key: "age", Value: []int{20, 30}, C: database.Nin},
			},
			expected: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			count, err := db.Count(ctx, "users", tt.condition)
			if err != nil {
				t.Fatal(err)
			}

			if count != int64(tt.expected) {
				t.Errorf("Expected count %d, got %d", tt.expected, count)
			}
		})
	}
}

// FindRows rows decode into new values of the type passed as oneData, like
// the SQL and Mongo backends.
func TestFindRowsDecodesToOneDataType(t *testing.T) {
	type item struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/findrows")
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range []string{"a", "b"} {
		if err := db.InsertOne(ctx, "items", &item{ID: int64(i + 1), Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.FindRows(ctx, "items", database.C{}, []string{"id"}, 0, &item{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		v, err := rows.Decode()
		if err != nil {
			t.Fatal(err)
		}
		it, ok := v.(*item)
		if !ok {
			t.Fatalf("Decode returned %T, want *item", v)
		}
		names = append(names, it.Name)
	}
	if len(names) != 2 || names[0] != "a" || names[1] != "b" {
		t.Fatalf("names = %v", names)
	}
}

// TestConcurrentReadsOfUntouchedTables guards the read paths against creating
// tables: they hold the read lock only, so several of them touching tables that
// do not exist yet must not write to the table map. Run with -race.
func TestConcurrentReadsOfUntouchedTables(t *testing.T) {
	ctx := t.Context()
	m, err := database.New(ctx, "mock://local/untouchedreads")
	if err != nil {
		t.Fatalf("new mock: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("untouched_%d", i%4)
			var rows []map[string]any
			_ = m.Find(ctx, name, nil, nil, 0, &rows)
			_, _ = m.Count(ctx, name, nil)
			_, _ = m.Exist(ctx, name, nil)
		}(i)
	}
	wg.Wait()
}

// A NULL sorts before every value, as in MongoDB, MySQL and SQLite, and is
// equal to another NULL alone, whatever pointer it was stored as.
func TestNull(t *testing.T) {
	type task struct {
		ID   string                 `json:"id"`
		Due  *timestamppb.Timestamp `json:"due"`
		Rank *int64                 `json:"rank"`
	}
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/null")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for id, rank := range map[string]*int64{"a": new(int64(2)), "b": nil, "c": new(int64(1)), "d": nil} {
		if err := db.InsertOne(ctx, "tasks", &task{ID: id, Rank: rank}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.InsertOne(ctx, "tasks", &task{ID: "e", Due: timestamppb.New(due), Rank: new(int64(3))}); err != nil {
		t.Fatal(err)
	}

	ids := func(cond database.C, sortBy ...string) string {
		t.Helper()
		var rows []*task
		if err := db.Find(ctx, "tasks", cond, sortBy, 0, &rows); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, r := range rows {
			out.WriteString(r.ID)
		}
		return out.String()
	}
	for what, got := range map[string][2]string{
		"by rank":            {ids(nil, "rank", "id"), "bdcae"},
		"by rank, backwards": {ids(nil, "-rank", "id"), "eacbd"},
		"rank is NULL":       {ids(database.C{{Key: "rank", Value: nil}}, "id"), "bd"},
		"rank is not NULL":   {ids(database.C{{Key: "rank", Value: nil, C: database.Ne}}, "id"), "ace"},
		"rank up to 2":       {ids(database.C{{Key: "rank", Value: 2, C: database.Lte}}, "id"), "ac"},
		"due then":           {ids(database.C{{Key: "due", Value: due.In(time.FixedZone("", 3600))}}, "id"), "e"},
		"due from then on":   {ids(database.C{{Key: "due", Value: timestamppb.New(due), C: database.Gte}}, "id"), "e"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", what, got[0], got[1])
		}
	}
}

// An empty field with the option omitempty is not stored, as in a document of
// MongoDB: nothing but nil equals it, and an update with such a field leaves the
// record as it is. One without the option is stored empty. A field with the tag
// "-" is not stored either.
func TestEmptyFields(t *testing.T) {
	type task struct {
		ID     string     `json:"id"`
		State  string     `json:"state"`
		Team   string     `json:"team,omitempty"`
		Labels []string   `json:"labels,omitempty"`
		Due    *time.Time `json:"due,omitempty"`
		At     time.Time  `bson:"at,omitempty"`
		Secret string     `json:"-"`
	}
	ctx := t.Context()
	db, err := database.New(ctx, "mock://local/empty")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, in := range []*task{{ID: "a", Secret: "s"}, {ID: "b", State: "open", Team: "x", Labels: []string{"l"}, Due: &now, At: now}} {
		if err := db.InsertOne(ctx, "tasks", in); err != nil {
			t.Fatal(err)
		}
	}
	find := func(cond ...database.CE) string {
		t.Helper()
		var rows []*task
		if err := db.Find(ctx, "tasks", cond, []string{"id"}, 0, &rows); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, r := range rows {
			out.WriteString(r.ID)
			if r.Secret != "" {
				t.Errorf("%s has its secret %q", r.ID, r.Secret)
			}
		}
		return out.String()
	}
	for _, field := range []string{"team", "labels", "due", "at"} {
		if got := find(database.CE{Key: field, Value: nil}); got != "a" {
			t.Errorf("%s is NULL in %q, want a", field, got)
		}
	}
	for what, got := range map[string][2]string{
		"state is empty":          {find(database.CE{Key: "state", Value: ""}), "a"},
		"team is empty":           {find(database.CE{Key: "team", Value: ""}), ""},
		"team is empty or NULL":   {find(database.CE{Key: "team", Value: []any{nil, ""}, C: database.In}), "a"},
		"team is not x":           {find(database.CE{Key: "team", Value: "x", C: database.Ne}), "a"},
		"team is none of x":       {find(database.CE{Key: "team", Value: []string{"x"}, C: database.Nin}), "a"},
		"team is before y":        {find(database.CE{Key: "team", Value: "y", C: database.Lt}), "b"},
		"a field nobody has is 1": {find(database.CE{Key: "nothing", Value: 1}), ""},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", what, got[0], got[1])
		}
	}

	b := database.C{{Key: "id", Value: "b"}}
	if n, err := db.UpdateOne(ctx, "tasks", b, &task{ID: "b"}); err != nil || n != 1 {
		t.Fatalf("UpdateOne = %d, %v", n, err)
	}
	var got task
	if err := db.FindOne(ctx, "tasks", b, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != "" || got.Team != "x" || len(got.Labels) != 1 || got.Due == nil || got.At.IsZero() {
		t.Errorf("after the update: %+v; want state alone to be empty", got)
	}
	if _, err := db.ReplaceOne(ctx, "tasks", b, &task{ID: "b"}); err != nil {
		t.Fatal(err)
	}
	if got := find(database.CE{Key: "team", Value: nil}); got != "ab" {
		t.Errorf("after the replacement, team is NULL in %q, want ab", got)
	}
}
