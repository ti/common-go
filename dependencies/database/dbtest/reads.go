package dbtest

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

// testReads reads a field into another type than it was written with, as a
// service does after a change of its struct. A value that fits is read, one that
// does not is an error: a field that silently stays empty is written back empty.
// Only what is the same on every engine is here.
func (s *suite) testReads(t *testing.T) {
	second := s.base.Truncate(time.Second)
	for _, tt := range []struct {
		name   string
		item   func(i *Item)
		column string
		want   any // the value, or nil for an error
		into   any // the type that is read into, for an error
	}{
		{name: "int64 as int32", column: "rank", want: int32(1)},
		{name: "int64 as float64", column: "rank", want: float64(1)},
		{name: "int64 as *int64", column: "rank", want: new(int64(1))},
		{name: "1 as bool", column: "rank", want: true},
		{name: "*float64 as float64", item: func(i *Item) { i.Score = new(1.5) }, column: "score", want: 1.5},
		{name: "*float64 as *float32", item: func(i *Item) { i.Score = new(1.5) }, column: "score", want: new(float32(1.5))},
		{name: "2.0 as int64", item: func(i *Item) { i.Score = new(2.0) }, column: "score", want: int64(2)},
		{name: "no value as float64", column: "score", want: float64(0)},
		{name: "no value as text", column: "score", want: ""},
		{name: "no value as time", column: "due_time", want: time.Time{}},
		{name: "[]int64 as []int32", item: func(i *Item) { i.Numbers = []int64{1, 2} }, column: "numbers", want: []int32{1, 2}},
		{name: "[]int64 as []float64", item: func(i *Item) { i.Numbers = []int64{1, 2} }, column: "numbers", want: []float64{1, 2}},
		{name: "time as Timestamp", item: func(i *Item) { i.CreateTime = second }, column: "create_time", want: timestamppb.New(second)},
		{name: "Timestamp as time", item: func(i *Item) { i.DueTime = timestamppb.New(second) }, column: "due_time", want: second},

		{name: "text as int64", column: "title", into: int64(0)},
		{name: "text as float64", column: "title", into: float64(0)},
		{name: "text as bool", column: "title", into: false},
		{name: "text as []string", column: "title", into: []string{}},
		{name: "text as map", column: "title", into: map[string]string{}},
		{name: "300 as int8", item: func(i *Item) { i.Rank = 300 }, column: "rank", into: int8(0)},
		{name: "-1 as uint64", item: func(i *Item) { i.Rank = -1 }, column: "rank", into: uint64(0)},
		{name: "int64 as []int64", column: "rank", into: []int64{}},
		{name: "1.5 as int64", item: func(i *Item) { i.Score = new(1.5) }, column: "score", into: int64(0)},
		{name: "time as int64", column: "create_time", into: int64(0)},
		{name: "[]string as []int64", column: "labels", into: []int64{}},
		{name: "[]string as map", column: "labels", into: map[string]string{}},
		{name: "[]int64 as []int8, 300", item: func(i *Item) { i.Numbers = []int64{1, 300} }, column: "numbers", into: []int8{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s.reset(t)
			item := s.item(1, "a")
			if tt.item != nil {
				tt.item(item)
			}
			if err := s.db.InsertOne(t.Context(), Table, item); err != nil {
				t.Fatal(err)
			}
			if tt.into == nil {
				tt.into = tt.want
			}
			record := reflect.StructOf([]reflect.StructField{
				{Name: "ID", Type: reflect.TypeFor[string](), Tag: `json:"id"`},
				{Name: "Value", Type: reflect.TypeOf(tt.into), Tag: reflect.StructTag(`json:"` + tt.column + `"`)},
			})
			cond := database.C{{Key: "id", Value: item.ID}}

			one := reflect.New(record)
			s.checkRead(t, "FindOne", one.Elem, s.db.FindOne(t.Context(), Table, cond, one.Interface()), tt.want)

			list := reflect.New(reflect.SliceOf(record))
			s.checkRead(t, "Find", func() reflect.Value { return list.Elem().Index(0) },
				s.db.Find(t.Context(), Table, cond, nil, 0, list.Interface()), tt.want)

			rows, err := s.db.FindRows(t.Context(), Table, cond, nil, 0, reflect.New(record).Interface())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			if !rows.Next() {
				t.Fatal("FindRows: no record")
			}
			row, err := rows.Decode()
			s.checkRead(t, "FindRows", reflect.ValueOf(row).Elem, err, tt.want)
		})
	}
}

func (s *suite) checkRead(t *testing.T, how string, record func() reflect.Value, err error, want any) {
	t.Helper()
	if want == nil {
		if err == nil {
			t.Errorf("%s: read %#v, want an error", how, record().Field(1).Interface())
		} else if status.Code(err) == codes.NotFound {
			t.Errorf("%s: %v, want an error that is not NotFound", how, err)
		}
		return
	}
	if err != nil {
		t.Errorf("%s: %v", how, err)
		return
	}
	got := record().Field(1).Interface()
	equal := reflect.DeepEqual(got, want)
	switch want := want.(type) {
	case time.Time:
		equal = got.(time.Time).Equal(want)
	case *timestamppb.Timestamp:
		ts := got.(*timestamppb.Timestamp)
		equal = ts != nil && ts.AsTime().Equal(want.AsTime())
	}
	if !equal {
		t.Errorf("%s: read %#v, want %#v", how, got, want)
	}
}

// itemLine is what a list shows of an Item.
type itemLine struct {
	ID    string                 `json:"id"`
	Title string                 `json:"title"`
	Due   *timestamppb.Timestamp `json:"due_time"`
}

func (itemLine) PartOfRecord() {}

// testPartOfRecord reads some fields of the records, whichever way there is: they are
// found, sorted and paged by fields that are not among them, and have their values.
func (s *suite) testPartOfRecord(t *testing.T) {
	s.reset(t)
	ctx := t.Context()
	want := make([]*itemLine, 3)
	for i := range want {
		item := s.item(i, "a")
		item.DueTime = timestamppb.New(s.base.Truncate(time.Second))
		if err := s.db.InsertOne(ctx, Table, item); err != nil {
			t.Fatal(err)
		}
		want[i] = &itemLine{ID: item.ID, Title: item.Title, Due: item.DueTime}
	}
	same := func(what string, got []*itemLine, want ...*itemLine) {
		t.Helper()
		if !slices.EqualFunc(got, want, func(a, b *itemLine) bool {
			return a.ID == b.ID && a.Title == b.Title && a.Due.AsTime().Equal(b.Due.AsTime())
		}) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	owned := database.C{{Key: "owner", Value: "a"}}

	var one itemLine
	if err := s.db.FindOne(ctx, Table, database.C{{Key: "id", Value: want[1].ID}}, &one); err != nil {
		t.Fatalf("FindOne: %v", err)
	}
	same("FindOne", []*itemLine{&one}, want[1])

	var all []*itemLine
	if err := s.db.Find(ctx, Table, owned, []string{"-rank"}, 2, &all); err != nil {
		t.Fatalf("Find: %v", err)
	}
	same("Find", all, want[2], want[1])

	rows, err := s.db.FindRows(ctx, Table, owned, []string{"rank"}, 0, &itemLine{})
	if err != nil {
		t.Fatalf("FindRows: %v", err)
	}
	all = nil
	for rows.Next() {
		row, err := rows.Decode()
		if err != nil {
			t.Fatalf("FindRows: %v", err)
		}
		all = append(all, row.(*itemLine))
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("FindRows: %v", err)
	}
	same("FindRows", all, want...)

	all = nil
	if err := database.FindAfter(ctx, s.db, Table, owned, []string{"rank", "id"}, []any{int64(0), want[0].ID}, 0, &all); err != nil {
		t.Fatalf("FindAfter: %v", err)
	}
	same("FindAfter", all, want[1], want[2])
}
