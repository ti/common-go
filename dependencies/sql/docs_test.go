package sql

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/typepb"

	"github.com/ti/common-go/dependencies/database"
)

// Audit is embedded in the record of the test.
type Audit struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// The fields of an embedded struct are columns, wherever it is and whether it is a
// pointer or not, and the fields before it are not lost.
func TestEmbeddedAnywhere(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	type last struct {
		ID int64 `json:"id"`
		*Audit
		Name string `json:"name"`
	}
	type byValue struct {
		ID int64 `json:"id"`
		Audit
		Name string `json:"name"`
	}
	s := open(t, "sqlite::memory:?loc=UTC")
	if err := s.EnsureTable(t.Context(), &last{}, WithTableName("notes")); err != nil {
		t.Fatal(err)
	}
	pointer, _ := CreateTableSQL(schemeSQLite, &last{}, WithTableName("notes"))
	value, err := CreateTableSQL(schemeSQLite, byValue{}, WithTableName("notes"))
	if err != nil || !slices.Equal(pointer, value) || !strings.Contains(value[0], "`by`") {
		t.Errorf("the tables of the two are %s and %s, %v; want the same, with the embedded fields", pointer, value, err)
	}
	if _, err := s.Insert(t.Context(), "notes", []*last{{ID: 1, Audit: &Audit{By: "a", At: at}, Name: "one"}, {ID: 2, Name: "two"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertOne(t.Context(), "notes", byValue{ID: 3, By: "c", Name: "three"}); err != nil {
		t.Fatal(err)
	}
	var pointers []*last
	var values []*byValue
	for _, into := range []any{&pointers, &values} {
		if err := s.Find(t.Context(), "notes", nil, []string{"id"}, 0, into); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []byValue{{1, Audit{"a", at}, "one"}, {2, Audit{}, "two"}, {3, Audit{By: "c"}, "three"}} {
		if p := pointers[i]; p.ID != want.ID || *p.Audit != want.Audit || p.Name != want.Name || *values[i] != want {
			t.Errorf("record %d = %+v %+v and %+v, want %+v", i+1, p, p.Audit, values[i], want)
		}
	}
}

// What is not a text, a number or a bool is JSON in its column, whether the field is a
// pointer to a struct, a struct, an array or an interface.
func TestNestedValues(t *testing.T) {
	type place struct {
		City  string  `json:"city"`
		Rooms []int64 `json:"rooms"`
	}
	type record struct {
		ID    int64          `json:"id"`
		Home  place          `json:"home"`
		Work  *place         `json:"work"`
		Pair  [2]int64       `json:"pair"`
		Extra any            `json:"extra"`
		More  map[string]any `json:"more"`

		Raw   json.RawMessage `json:"raw"`
		Flags []bool          `json:"flags"`
		Times []time.Time     `json:"times"`
		Rows  [][]string      `json:"rows"`
		Mixed []any           `json:"mixed"`
		Words []string        `json:"words"`
	}
	check := func(t *testing.T, s *SQL) {
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_nested")
		if err := s.EnsureTable(t.Context(), &record{}, WithTableName("dbtest_nested")); err != nil {
			t.Fatal(err)
		}
		defer s.mustExec(t, "DROP TABLE dbtest_nested")
		want := []*record{
			{ID: 1},
			{
				ID: 2, Home: place{"Rome", []int64{1, 2}}, Work: &place{City: "Oslo"}, Pair: [2]int64{3, 4},
				Extra: map[string]any{"a": 1.5}, More: map[string]any{"b": "c"},
				Raw: json.RawMessage("{}"), Flags: []bool{true, false}, Times: []time.Time{time.Date(2026, 3, 4, 5, 6, 7, 5e8, time.UTC)},
				Rows: [][]string{{"a", "b"}, {"c"}}, Mixed: []any{"a\nb", 1.5, true}, Words: []string{"e"},
			},
			{ID: 3, Extra: []any{"a", "b"}, Raw: json.RawMessage("[1]")},
		}
		read := func(what string, err error) {
			var got []*record
			err = errors.Join(err, s.Find(t.Context(), "dbtest_nested", nil, []string{"id"}, 0, &got))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: read %s, %v; want %s", what, asJSON(t, got), err, asJSON(t, want))
			}
		}
		_, err := s.Insert(t.Context(), "dbtest_nested", want)
		read("Insert", err)
		_, err = s.Replace(t.Context(), "dbtest_nested", []string{"id"}, want[1])
		read("Replace", err)
		// An update does not know the column. Raw JSON and a list of lists can only be JSON,
		// another list is for a list of texts or numbers.
		want[0].Extra, want[0].Raw, want[0].Rows, want[0].Words = []any{"a"}, json.RawMessage("[2]"), [][]string{{"d"}}, []string{"a\nb", "c&d"}
		_, err = s.UpdateOne(t.Context(), "dbtest_nested", database.C{{Key: "id", Value: 1}}, database.D{
			{Key: "extra", Value: json.RawMessage(`["a"]`)}, {Key: "raw", Value: want[0].Raw},
			{Key: "rows", Value: want[0].Rows}, {Key: "words", Value: []any{"a\nb", "c&d"}},
		})
		read("UpdateOne", err)
	}
	t.Run("sqlite", func(t *testing.T) { check(t, open(t, "sqlite::memory:")) })
	eachServer(t, check)
}

func asJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A field that no column can hold is an error that names it. It used to be left out,
// with a line in the log.
func TestFieldThatCannotBeWritten(t *testing.T) {
	type record struct {
		ID   int64             `json:"id"`
		Meta map[string]any    `json:"meta"`
		Part *typepb.EnumValue `json:"part"`
	}
	s := open(t, "sqlite::memory:")
	s.mustExec(t, "CREATE TABLE notes (id integer PRIMARY KEY, meta text, part text)")
	for field, bad := range map[string]*record{
		"meta": {ID: 2, Meta: map[string]any{"f": func() {}}},
		"part": {ID: 2, Part: &typepb.EnumValue{Name: "a\xffb"}}, // not UTF-8
	} {
		_, insert := s.Insert(t.Context(), "notes", []*record{{ID: 1}, bad})
		_, replace := s.Replace(t.Context(), "notes", []string{"id"}, bad)
		_, update := s.UpdateOne(t.Context(), "notes", database.C{{Key: "id", Value: 2}}, bad)
		for name, err := range map[string]error{
			"InsertOne": s.InsertOne(t.Context(), "notes", bad), "Insert": insert, "Replace": replace, "UpdateOne": update,
		} {
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), field) {
				t.Errorf("%s: %v, want InvalidArgument for the field %s", name, err, field)
			}
		}
	}
	if n, err := s.Count(t.Context(), "notes", nil); err != nil || n != 0 {
		t.Errorf("%d records are there, %v; want none", n, err)
	}
}

// A message is read although a newer version has written a field that this one does
// not have.
func TestFieldOfANewerVersion(t *testing.T) {
	type record struct {
		ID   int64               `json:"id"`
		One  *typepb.EnumValue   `json:"one"`
		Many []*typepb.EnumValue `json:"many"`
	}
	s := open(t, "sqlite::memory:")
	s.mustExec(t, "CREATE TABLE notes (id integer PRIMARY KEY, one text, many text)",
		`INSERT INTO notes VALUES (1, '{"name":"a","color":{"red":1}}', '[{"name":"b","color":[2]}]')`)
	var got record
	err := s.FindOne(t.Context(), "notes", database.C{{Key: "id", Value: 1}}, &got)
	if err != nil || got.One.GetName() != "a" || len(got.Many) != 1 || got.Many[0].GetName() != "b" {
		t.Errorf("read %s, %v", asJSON(t, got), err)
	}
}

// The error for a column that cannot be read says where that is, and not what is there.
func TestColumnThatCannotBeRead(t *testing.T) {
	type record struct {
		One   *typepb.EnumValue   `json:"one"`
		Many  []*typepb.EnumValue `json:"many"`
		Plain struct {
			Count int64 `json:"count"`
		} `json:"plain"`
		Words []string         `json:"words"`
		Tally map[string]int64 `json:"tally"`
		Count int64            `json:"count"`
		Size  uint32           `json:"size"`
		Rate  float64          `json:"rate"`
		Done  bool             `json:"done"`
	}
	s := open(t, "sqlite::memory:")
	for _, tc := range []struct{ column, holds, want string }{
		{"one", `{"name":"a","number":"secret"}`, "column one: unreadable as *typepb.EnumValue (line 1:22)"},
		{"one", `secret`, "column one: unreadable as *typepb.EnumValue (line 1:1)"},
		{"many", `[{"number":"secret"}]`, "column many: unreadable as []*typepb.EnumValue (line 1:11)"},
		{"plain", `{"count":"secret"}`, "column plain: unreadable as struct"},
		{"words", `"secret"`, "column words: unreadable as []string (byte"},
		{"tally", `{"a":1,"secret":true}`, "column tally: unreadable as map[string]int64 (byte"}, // the key is data too
		{"tally", `{"a":1,"secret`, "column tally: unreadable as map[string]int64 (byte 14)"},    // cut off
		{"count", "secret", `name "count": converting driver.Value type string to a int64: invalid syntax`},
		{"size", "secret", `name "size": converting driver.Value type string to a uint32: invalid syntax`},
		{"rate", "secret", `name "rate": converting driver.Value type string to a float64: invalid syntax`},
		{"done", "secret", `name "done": converting driver.Value type string to a bool`},
	} {
		s.mustExec(t, "DROP TABLE IF EXISTS notes",
			"CREATE TABLE notes (one text, many text, plain text, words text, tally text, count text, size text, rate text, done text)",
			fmt.Sprintf("INSERT INTO notes (%s) VALUES ('%s')", tc.column, tc.holds))
		var rows []*record
		err := s.Find(t.Context(), "notes", nil, nil, 0, &rows)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v\nwant %s", tc.holds, err, tc.want)
		}
	}
}

// A zero time.Time is no value, for Insert and for Replace.
func TestZeroTimeIsNoValue(t *testing.T) {
	type record struct {
		ID int64     `json:"id"`
		At time.Time `json:"at"`
	}
	s := open(t, "sqlite::memory:?loc=UTC")
	s.mustExec(t, "CREATE TABLE notes (id integer PRIMARY KEY, at text)")
	if _, err := s.Insert(t.Context(), "notes", []*record{{ID: 1}, {ID: 2, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Replace(t.Context(), "notes", []string{"id"}, &record{ID: 2}); err != nil || n != 1 {
		t.Fatalf("Replace = %d, %v", n, err)
	}
	var there int
	if err := s.QueryRowContext(t.Context(), "SELECT count(*) FROM notes WHERE at IS NULL").Scan(&there); err != nil || there != 2 {
		t.Errorf("%d records have no time, %v; want both", there, err)
	}
}

// A *time.Time was written as JSON once. What is in a column of text is still read.
func TestTimePointerOfOld(t *testing.T) {
	type record struct {
		At *time.Time `json:"at"`
	}
	s := open(t, "sqlite::memory:?loc=UTC")
	s.mustExec(t, "CREATE TABLE notes (at text)", `INSERT INTO notes VALUES ('"2026-03-04T05:06:07.5Z"')`)
	var got record
	want := time.Date(2026, 3, 4, 5, 6, 7, 5e8, time.UTC)
	if err := s.FindOne(t.Context(), "notes", nil, &got); err != nil || got.At == nil || !got.At.Equal(want) {
		t.Errorf("read %v, %v; want %v", got.At, err, want)
	}
}

// On PostgreSQL a list of scalars is an array. Bytes are a slice in Go but a
// text in JSON, and so is a slice that writes itself as one: they stay JSON and
// are read back.
func TestPostgresListsAndBytes(t *testing.T) {
	type record struct {
		Data   []byte   `json:"data"`
		Addr   net.IP   `json:"addr"`
		Labels []string `json:"labels"`
		Ranks  []int64  `json:"ranks"`
	}
	for name, tc := range map[string]struct {
		record record
		want   []string // the columns, in the order of the fields
	}{
		"values": {
			record{Data: []byte("hi"), Addr: net.IPv4(192, 0, 2, 1), Labels: []string{"a", "b"}, Ranks: []int64{1, 2}},
			[]string{`"aGk="`, `"192.0.2.1"`, `{"a","b"}`, `{1,2}`},
		},
		"empty": {
			record{Data: []byte{}, Labels: []string{}, Ranks: []int64{}},
			[]string{`""`, `""`, `{}`, `{}`},
		},
		"nil": {record{}, []string{`null`, `""`, `{}`, `{}`}},
	} {
		t.Run(name, func(t *testing.T) {
			var got record
			exs, _, _ := TransformSQLDocument(&got, false, nil)
			fields := reflect.ValueOf(tc.record)
			for i, want := range tc.want {
				column, err := marshal(schemePostgres, fields.Field(i).Interface())
				if err != nil || string(column) != want {
					t.Errorf("%s: %s, %v; want %s", fields.Type().Field(i).Name, column, err, want)
				}
				*exs[i].Holder.(*string) = string(column)
			}
			if err := decodeExs(schemePostgres, exs, time.UTC); err != nil {
				t.Fatal(err)
			}
			if string(got.Data) != string(tc.record.Data) || !got.Addr.Equal(tc.record.Addr) ||
				len(got.Labels) != len(tc.record.Labels) || len(got.Ranks) != len(tc.record.Ranks) {
				t.Errorf("read back %+v, want %+v", got, tc.record)
			}
		})
	}
}
