package sql

import (
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	s.mustExec(t, "CREATE TABLE notes (id integer PRIMARY KEY, name text, `by` text, at text)")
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

// A field that no column can hold is an error that names it. It used to be left out,
// with a line in the log.
func TestFieldThatCannotBeWritten(t *testing.T) {
	type record struct {
		ID   int64          `json:"id"`
		Meta map[string]any `json:"meta"`
	}
	s := open(t, "sqlite::memory:")
	s.mustExec(t, "CREATE TABLE notes (id integer PRIMARY KEY, meta text)")
	bad := &record{ID: 2, Meta: map[string]any{"f": func() {}}}
	_, insert := s.Insert(t.Context(), "notes", []*record{{ID: 1}, bad})
	_, replace := s.Replace(t.Context(), "notes", []string{"id"}, bad)
	for name, err := range map[string]error{
		"InsertOne": s.InsertOne(t.Context(), "notes", bad), "Insert": insert, "Replace": replace,
	} {
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "meta") {
			t.Errorf("%s: %v, want InvalidArgument for the field meta", name, err)
		}
	}
	if n, err := s.Count(t.Context(), "notes", nil); err != nil || n != 0 {
		t.Errorf("%d records are there, %v; want none", n, err)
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
