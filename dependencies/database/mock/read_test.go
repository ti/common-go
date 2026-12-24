package mock_test

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ti/common-go/dependencies/database"
)

type address struct {
	City string `json:"city"`
	Zip  int    `json:"zip"`
}

type cityOnly struct {
	City string `json:"city"`
}

type color string

// updated is what a record with a field of this type reads after an update has
// written value into it.
func updated[T any](t *testing.T, value any) (T, error) {
	t.Helper()
	type record struct {
		ID    string `json:"id"`
		Value T      `json:"someValue"`
	}
	db, err := database.New(t.Context(), "mock://local/reads")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertOne(t.Context(), "records", &record{ID: "1"}); err != nil {
		t.Fatal(err)
	}
	id := database.C{{Key: "id", Value: "1"}}
	if _, err := db.UpdateOne(t.Context(), "records", id, database.D{{Key: "someValue", Value: value}}); err != nil {
		t.Fatal(err)
	}
	var got record
	err = db.FindOne(t.Context(), "records", id, &got)
	return got.Value, err
}

func reads[T any](t *testing.T, value any, want T) {
	t.Helper()
	if got, err := updated[T](t, value); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%T into %T: %#v, %v, want %#v", value, want, got, err, want)
	}
}

func refuses[T any](t *testing.T, value any, parts ...string) {
	t.Helper()
	got, err := updated[T](t, value)
	if status.Code(err) != codes.Internal {
		t.Errorf("%T into %T: %#v, %v, want an error", value, got, got, err)
		return
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("%T into %T: %q does not name %q", value, got, err, part)
		}
	}
}

// What a server reads is read, whatever type an update has written it with.
func TestReadsWhatServersRead(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	reads(t, int8(7), int64(7))
	reads(t, uint(7), int32(7))
	reads(t, int64(math.MinInt64), int64(math.MinInt64))
	reads(t, true, int64(1))
	reads(t, false, int64(0))
	reads(t, 0, false)
	reads(t, 1.0, true)
	reads(t, 1.0, uint8(1))
	reads(t, "red", color("red"))
	reads(t, new("red"), color("red"))
	reads(t, "red", []byte("red"))
	reads(t, (*string)(nil), "")
	reads(t, at, timestamppb.New(at))
	reads(t, timestamppb.New(at), at)
	reads(t, timestamppb.New(at), &at)
	reads(t, (*timestamppb.Timestamp)(nil), time.Time{})
	reads(t, "2026-03-04T05:06:07Z", at)
	reads(t, []any{"a", nil, "b"}, []string{"a", "", "b"})
	reads(t, []any{1, 2.0}, []int64{1, 2})
	reads(t, []time.Time{at}, []*timestamppb.Timestamp{timestamppb.New(at)})

	// Documents, which SQL stores as JSON.
	reads(t, address{City: "Oslo", Zip: 150}, cityOnly{City: "Oslo"})
	reads(t, cityOnly{City: "Oslo"}, &address{City: "Oslo"})
	reads(t, map[string]any{"city": "Oslo", "zip": 150.0}, address{City: "Oslo", Zip: 150})
	reads(t, database.D{{Key: "city", Value: "Oslo"}}, address{City: "Oslo"})
	reads(t, []map[string]any{{"city": "Oslo"}}, []address{{City: "Oslo"}})
	reads(t, cityOnly{City: "Oslo"}, map[string]string{"city": "Oslo"})
	reads(t, map[string]int{"camelCase": 1}, map[string]int64{"camelCase": 1})
}

// A NULL takes away what the struct had before, as on the servers.
func TestReadsNullOverAValue(t *testing.T) {
	type record struct {
		ID   string  `json:"id"`
		Note *string `json:"note"`
	}
	db, err := database.New(t.Context(), "mock://local/nulls")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertOne(t.Context(), "records", &record{ID: "1"}); err != nil {
		t.Fatal(err)
	}
	id := database.C{{Key: "id", Value: "1"}}
	if _, err := db.UpdateOne(t.Context(), "records", id, database.D{{Key: "note", Value: nil}}); err != nil {
		t.Fatal(err)
	}
	got := struct {
		Note string `json:"note"`
	}{Note: "before"}
	if err := db.FindOne(t.Context(), "records", id, &got); err != nil || got.Note != "" {
		t.Fatalf("Note = %q, %v, want an empty one", got.Note, err)
	}
}

// The rest is an error that names the field and both types.
func TestReadsRefuseTheRest(t *testing.T) {
	refuses[int64](t, "many", "some_value", "string", "int64")
	refuses[*int64](t, new("many"), "some_value", "string", "int64")
	refuses[int64](t, "12") // SQL reads it, MongoDB does not
	refuses[string](t, 7)   // the same; it was the character with this number
	refuses[int8](t, 300)
	refuses[int8](t, 128.0)
	refuses[uint64](t, -1)
	refuses[int64](t, uint64(math.MaxUint64))
	refuses[int64](t, 1.5)
	refuses[int64](t, float64(1<<63))
	refuses[int64](t, math.NaN())
	refuses[uint64](t, float64(1<<64))
	refuses[float32](t, math.MaxFloat64)
	refuses[bool](t, 2)
	refuses[bool](t, "true")
	refuses[time.Time](t, "soon", "string", "time.Time")
	refuses[time.Time](t, 7)
	refuses[*timestamppb.Timestamp](t, 7, "int", "*timestamppb.Timestamp")
	refuses[string](t, time.Now())
	refuses[[]rune](t, "text")
	refuses[string](t, []string{"a"})
	refuses[[]string](t, "a")
	refuses[[]string](t, []any{"a", 1}, "some_value[1]", "int", "string")
	refuses[address](t, "Oslo")
	refuses[address](t, map[string]any{"zip": "none"}, "some_value.zip", "string", "int")
	refuses[map[string]int](t, map[string]any{"a": "b"}, "some_value.a", "string", "int")
}
