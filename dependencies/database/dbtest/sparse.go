package dbtest

import (
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/ti/common-go/dependencies/database"
)

// LabelTable is the table of the records that can be without the fields of a unique
// index. SQL backends must create it first with Migrations.
const LabelTable = "dbtest_labels"

// Label is a record of LabelTable. An empty Key or Alias is not stored.
type Label struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Key   string `json:"key,omitempty"`
	Alias string `json:"alias,omitempty"`
}

// testSparseIndexes: a sparse unique index compares only the records that have all of
// its fields.
func (s *suite) testSparseIndexes(t *testing.T) {
	ctx := t.Context()
	for range 2 { // as a second replica does
		if err := database.EnsureIndexes(ctx, s.db, LabelTable,
			database.Index{Fields: []string{"id"}, Unique: true},
			database.Index{Fields: []string{"alias"}, Unique: true, Sparse: true},
			database.Index{Fields: []string{"kind", "-key"}, Unique: true, Sparse: true},
		); err != nil {
			t.Fatalf("EnsureIndexes: %v", err)
		}
	}
	for _, step := range []struct {
		label Label
		want  codes.Code
	}{
		{Label{ID: "1", Kind: "a"}, codes.OK},
		{Label{ID: "2", Kind: "a"}, codes.OK},
		{Label{ID: "3", Kind: "a", Key: "k"}, codes.OK},
		{Label{ID: "4", Kind: "a", Key: "k"}, codes.AlreadyExists},
		{Label{ID: "5", Kind: "b", Key: "k", Alias: "one"}, codes.OK},
		{Label{ID: "6", Kind: "c", Alias: "one"}, codes.AlreadyExists},
		{Label{ID: "7", Kind: "c", Alias: "two"}, codes.OK},
		{Label{ID: "8", Kind: "c", Alias: "three"}, codes.OK},
	} {
		wantCode(t, s.db.InsertOne(ctx, LabelTable, &step.label), step.want, fmt.Sprintf("insert %+v", step.label))
	}
	for _, step := range []struct {
		id, key, value string
		want           codes.Code
	}{
		{"1", "key", "k", codes.AlreadyExists},
		{"1", "key", "other", codes.OK},
		{"2", "key", "other", codes.AlreadyExists},
		{"2", "alias", "two", codes.AlreadyExists},
		{"2", "alias", "four", codes.OK},
	} {
		_, err := s.db.UpdateOne(ctx, LabelTable, database.C{{Key: "id", Value: step.id}}, database.D{{Key: step.key, Value: step.value}})
		wantCode(t, err, step.want, fmt.Sprintf("the %s %q of %s", step.key, step.value, step.id))
	}
	var got []Label
	if err := s.db.Find(ctx, LabelTable, database.C{{Key: "id", Value: "", C: database.Ne}}, []string{"id"}, 0, &got); err != nil {
		t.Fatal(err)
	}
	want := []Label{
		{ID: "1", Kind: "a", Key: "other"},
		{ID: "2", Kind: "a", Alias: "four"},
		{ID: "3", Kind: "a", Key: "k"},
		{ID: "5", Kind: "b", Key: "k", Alias: "one"},
		{ID: "7", Kind: "c", Alias: "two"},
		{ID: "8", Kind: "c", Alias: "three"},
	}
	if g, w := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); g != w {
		t.Errorf("there are\n     %s\nwant %s", g, w)
	}
}
