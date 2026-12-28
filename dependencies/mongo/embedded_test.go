package mongo

import (
	"slices"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ti/common-go/dependencies/database"
)

type (
	// Name is embedded, and embeds another one.
	Name struct {
		Key
		First string `json:"first"`
	}
	Key   struct{ ID string }
	Place struct{ City string }

	person struct {
		*Name
		Place        // not the first: a document with the name of its type
		Age   int    `json:"age"`
		Note  string `json:"-"`
	}
	inlined struct {
		Name `bson:",inline"`
		Age  int `json:"age"`
	}
)

// The first field is taken apart, however deep that goes, and no other one: a record that
// was written with the document of another one is still read.
func TestEmbeddedIsTakenApart(t *testing.T) {
	const table = "dbtest_embedded"
	m := connect(t, table)
	ctx := t.Context()

	one := &person{Name: &Name{ID: "a", First: "Ada"}, City: "London", Age: 36}
	if _, err := m.Insert(ctx, table, []*person{one, {Age: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := m.InsertOne(ctx, table, inlined{First: "Bob", Age: 2}); err != nil {
		t.Fatal(err)
	}

	var stored bson.D
	if err := m.Collection(table).FindOne(ctx, bson.D{{Key: "id", Value: "a"}}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range stored {
		names = append(names, e.Key)
	}
	if want := []string{"_id", "id", "first", "place", "age"}; !slices.Equal(names, want) {
		t.Errorf("its fields are %v, want %v", names, want)
	}

	same := func(how string, got *person) {
		t.Helper()
		if got.Name == nil || *got.Name != *one.Name || got.Place != one.Place || got.Age != one.Age {
			t.Errorf("%s: %+v %+v, want %+v %+v", how, got, got.Name, one, one.Name)
		}
	}
	page, err := PageQuery[person](ctx, m, table, &database.PageQueryRequest{Sort: []string{"-age"}, Limit: 1})
	if err != nil || len(page.Data) != 1 {
		t.Fatalf("PageQuery: %v, %v", page, err)
	}
	same("PageQuery", page.Data[0])

	stream, err := StreamQuery[person](ctx, m, table, &database.StreamQueryRequest{PageField: "Age", Limit: 1})
	if err != nil || len(stream.Data) != 1 || stream.PageToken == "" {
		t.Fatalf("StreamQuery: %v, %v", stream, err)
	}
	same("StreamQuery", stream.Data[0])

	// One that points to none has it with nothing in it, as on SQL.
	var none person
	if err := m.FindOne(ctx, table, database.C{{Key: "age", Value: 1}, {Key: "first", Value: ""}}, &none); err != nil || none.Name == nil || *none.Name != (Name{}) {
		t.Errorf("one with a pointer to none is read as %+v %+v, %v", none, none.Name, err)
	}

	var bob inlined
	if err := m.FindOne(ctx, table, database.C{{Key: "first", Value: "Bob"}}, &bob); err != nil || bob.Age != 2 {
		t.Errorf("one with the tag is read as %+v, %v", bob, err)
	}
}
