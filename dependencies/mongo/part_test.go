package mongo

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/ti/common-go/dependencies/database"
)

type (
	short struct {
		Name string `json:"name"`
	}
	whole struct {
		Name string `json:"name"`
	}
	// tagged has each kind of field.
	tagged struct {
		ByBSON   string `bson:"by_bson" json:"other"`
		ByJSON   string `json:"by_json,omitempty"`
		Untagged string
		Skipped  string `json:"-"`
		Nested   *short `json:"nested"`
		Inlined  short  `bson:",inline"`
	}
	Size     struct{ Bytes int64 }
	Short    = short
	embedded struct {
		Size
		ID    int `bson:"_id"`
		Short     // not the first: a document of its own
	}
	everything struct {
		Name string         `json:"name"`
		Rest map[string]any `bson:",inline"`
	}
	named map[string]any
)

func (short) PartOfRecord()      {}
func (*tagged) PartOfRecord()    {}
func (embedded) PartOfRecord()   {}
func (everything) PartOfRecord() {}
func (named) PartOfRecord()      {}

func TestPartOf(t *testing.T) {
	for _, tt := range []struct {
		of   any
		want bson.D
	}{
		{short{}, bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 0}}},
		{&short{}, bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 0}}},
		{whole{}, nil}, // it does not say that it is a part
		{map[string]short{}, nil},
		{named{}, nil},
		{nil, nil},
		{tagged{}, bson.D{
			{Key: "by_bson", Value: 1}, {Key: "by_json", Value: 1}, {Key: "untagged", Value: 1}, {Key: "nested", Value: 1}, {Key: "name", Value: 1},
			{Key: "_id", Value: 0},
		}},
		{embedded{}, bson.D{{Key: "bytes", Value: 1}, {Key: "_id", Value: 1}, {Key: "short", Value: 1}}},
		{everything{}, nil}, // its map takes all that the record has
	} {
		if got := partOf(reflect.TypeOf(tt.of)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%T: %v, want %v", tt.of, got, tt.want)
		}
	}
}

// What a part has no field for stays on the server, whichever way it is read.
func TestPartOfRecordIsAllThatIsSent(t *testing.T) {
	const table, long = "dbtest_part", 1 << 20
	m := connect(t, table)
	var (
		mu   sync.Mutex
		sent int
	)
	counting, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("TEST_MONGODB_URI")).
		SetBSONOptions(&options.BSONOptions{UseJSONStructTags: true}).
		SetMonitor(&event.CommandMonitor{Succeeded: func(_ context.Context, e *event.CommandSucceededEvent) {
			if slices.Contains([]string{"find", "getMore"}, e.CommandName) {
				mu.Lock()
				sent += len(e.Reply)
				mu.Unlock()
			}
		}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = counting.Disconnect(context.Background()) })
	counted := *m
	counted.Client = counting

	if _, err := m.Collection(table).InsertOne(t.Context(), bson.D{
		{Key: "id", Value: "a"}, {Key: "name", Value: "first"}, {Key: "text", Value: strings.Repeat("x", long)},
	}); err != nil {
		t.Fatal(err)
	}
	id := database.C{{Key: "id", Value: "a"}}

	for _, tt := range []struct {
		name string
		read func() (name string, err error)
		all  bool
	}{
		{"FindOne", func() (string, error) {
			var one short
			err := counted.FindOne(t.Context(), table, id, &one)
			return one.Name, err
		}, false},
		{"Find", func() (string, error) {
			var all []*short
			err := counted.Find(t.Context(), table, id, nil, 1, &all)
			return all[0].Name, err
		}, false},
		{"FindAfter", func() (string, error) {
			var all []short
			err := counted.FindAfter(t.Context(), table, nil, []string{"id"}, []any{"0"}, 1, &all)
			return all[0].Name, err
		}, false},
		{"FindRows", func() (string, error) {
			rows, err := counted.FindRows(t.Context(), table, id, nil, 1, &short{})
			if err != nil {
				return "", err
			}
			defer func() { _ = rows.Close() }()
			rows.Next()
			one, err := rows.Decode()
			return one.(*short).Name, err
		}, false},
		{"Find without the method", func() (string, error) {
			var all []*whole
			err := counted.Find(t.Context(), table, id, nil, 1, &all)
			return all[0].Name, err
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			sent = 0
			mu.Unlock()
			name, err := tt.read()
			if err != nil || name != "first" {
				t.Fatalf("read %q, %v", name, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if all := sent > long; all != tt.all {
				t.Errorf("the server sent %d bytes of a record with %d", sent, long)
			}
		})
	}
}
