package mongo

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/xoptions"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/mongo/codecs"
)

// answered is a client of a server that gives these answers, one per command, and
// the commands it was sent.
func answered(t *testing.T, answers ...bson.D) (*Mongo, *[]bson.Raw) {
	t.Helper()
	var sent []bson.Raw
	opts := options.Client().SetRegistry(codecs.DefaultRegistry).
		SetBSONOptions(&options.BSONOptions{UseJSONStructTags: true}).
		SetMonitor(&event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
			sent = append(sent, append(bson.Raw(nil), e.Command...))
		}})
	if err := xoptions.SetInternalClientOptions(opts, "deployment", drivertest.NewMockDeployment(answers...)); err != nil {
		t.Fatal(err)
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &Mongo{Client: client, defaultDatabase: "db"}, &sent
}

// batch is the answer to a find: all records at once.
func batch(records ...any) bson.D {
	return bson.D{{Key: "ok", Value: 1}, {Key: "cursor", Value: bson.D{
		{Key: "id", Value: int64(0)}, {Key: "ns", Value: "db.t"}, {Key: "firstBatch", Value: append(bson.A{}, records...)},
	}}}
}

// counted is the answer to a count, with which every query of a page begins.
var counted = bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 1}}

// Whether there is a record does not need the record.
func TestExistAsksForTheIDAlone(t *testing.T) {
	m, sent := answered(t, batch(bson.D{{Key: "_id", Value: 1}}), batch())
	for _, want := range []bool{true, false} {
		if got, err := m.Exist(t.Context(), "t", database.C{{Key: "name", Value: "a"}}); err != nil || got != want {
			t.Errorf("Exist = %v, %v; want %v", got, err, want)
		}
	}
	for _, command := range *sent {
		if got := command.Lookup("projection").String(); got != `{"_id": {"$numberInt":"1"}}` {
			t.Errorf("projection %s, want the _id alone", got)
		}
	}
}

type distinctRecord struct {
	ID   string     `json:"id"`
	N    int64      `json:"n"`
	F    float64    `json:"f"`
	Name string     `json:"name"`
	Open bool       `json:"open"`
	At   *time.Time `json:"at"`
	Any  any        `json:"any"`
}

// The values of a field have the types that were written, null among them.
func TestDistinctOfEveryType(t *testing.T) {
	at := time.Date(2026, 12, 31, 1, 2, 3, 0, time.UTC)
	id, _ := bson.ObjectIDFromHex("65f0c0ffee0123456789abcd")
	show := func(records []*distinctRecord, of func(*distinctRecord) any) string {
		var all []any
		for _, r := range records {
			all = append(all, of(r))
		}
		return strings.TrimSpace(fmt.Sprintln(all...))
	}
	for _, tc := range []struct {
		key    string
		values []any
		of     func(*distinctRecord) any
		want   string
	}{
		{"n", []any{int32(1), int64(1) << 60, 3.0, nil}, func(r *distinctRecord) any { return r.N }, "1 1152921504606846976 3 0"},
		{"f", []any{1.5, int32(2), 1e21}, func(r *distinctRecord) any { return r.F }, "1.5 2 1e+21"},
		{"name", []any{`say "hi"`, `back\slash`, "<b>\n", nil}, func(r *distinctRecord) any { return "[" + r.Name + "]" }, "[say \"hi\"] [back\\slash] [<b>\n] []"},
		{"_id", []any{"a", id}, func(r *distinctRecord) any { return r.ID }, "a 65f0c0ffee0123456789abcd"},
		{"open", []any{true, false}, func(r *distinctRecord) any { return r.Open }, "true false"},
		{"at", []any{bson.NewDateTimeFromTime(at)}, func(r *distinctRecord) any { return r.At.Equal(at) }, "true"},
		{"any", []any{"a", int32(1), nil, bson.D{{Key: "x", Value: int32(1)}}}, func(r *distinctRecord) any { return r.Any }, "a 1 <nil> map[x:1]"},
	} {
		m, _ := answered(t, counted, bson.D{{Key: "ok", Value: 1}, {Key: "values", Value: bson.A(tc.values)}})
		page, err := PageQuery[distinctRecord](t.Context(), m, "t", &database.PageQueryRequest{Select: []string{"$" + tc.key}, NoCount: true})
		if err != nil {
			t.Errorf("%s: %v", tc.key, err)
			continue
		}
		if got := show(page.Data, tc.of); got != tc.want || page.Total != int64(len(tc.values)) {
			t.Errorf("%s: %d values: %s, want %s", tc.key, page.Total, got, tc.want)
		}
	}
	// The name of the field comes from a request, and stays a name.
	key := `n":1,"admin`
	if got, err := distinctRecords[map[string]any]([]any{true}, key); err != nil || len(*got[0]) != 1 || (*got[0])[key] != true {
		t.Errorf("the field %q: %v, %v", key, got, err)
	}
}

// A value that does not fit is an error that says its type, and not what it is.
func TestDistinctDoesNotQuote(t *testing.T) {
	const secret = "alice@example.org"
	for _, tc := range []struct {
		values []any
		want   string
	}{
		{[]any{int32(1), secret}, "distinct n: a value of type string does not fit into *mongo.distinctRecord"},
		{[]any{int32(1), math.NaN()}, "distinct n: a value of type float64"},
		{[]any{1.25}, "distinct n: a value of type float64"},
	} {
		_, err := distinctRecords[distinctRecord](tc.values, "n")
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "1.25") {
			t.Errorf("%v: %v, want %s", tc.values, err, tc.want)
		}
	}
}

// The time grows with the number of values, and not with its square: 200,000 took
// more than a minute.
func TestDistinctOfManyValues(t *testing.T) {
	values := make([]any, 200_000)
	for i := range values {
		values[i] = fmt.Sprintf("customer-%08d", i)
	}
	start := time.Now()
	records, err := distinctRecords[distinctRecord](values, "name")
	if err != nil || len(records) != len(values) || records[199_999].Name != "customer-00199999" {
		t.Fatalf("%d records, %v", len(records), err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("%d values took %s", len(values), took)
	}
}

type streamed struct {
	ID     bson.ObjectID `json:"_id"`
	Offset int64         `json:"offset"`
	hidden int64
	*streamedPart
}

type streamedPart struct {
	Part int64 `json:"part"`
}

// The field that pages are sorted by comes from the request. One that the records
// do not have was a panic as soon as there was a full page.
func TestPageField(t *testing.T) {
	full := func() []any {
		return []any{bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "offset", Value: int64(7)}}}
	}
	for field, want := range map[string]codes.Code{
		"":          codes.OK,
		"Offset":    codes.OK,
		"offset":    codes.OK,
		"nope":      codes.InvalidArgument,
		"hidden":    codes.InvalidArgument,
		"Part":      codes.InvalidArgument, // its embedded pointer is nil
		"offset; x": codes.InvalidArgument,
	} {
		m, _ := answered(t, counted, batch(full()...), counted, batch(full()...))
		req := &database.StreamQueryRequest{PageField: field, Limit: 1, NoCount: true}
		first, err := StreamQuery[streamed](t.Context(), m, "t", req)
		if status.Code(err) != want {
			t.Errorf("%q: %v, want %s", field, err, want)
			continue
		}
		if want != codes.OK {
			// And for the first record of a page that follows another.
			req.PageToken = (&PageToken{PageLastValue: int64(9)}).String()
			if _, err := StreamQuery[streamed](t.Context(), m, "t", req); status.Code(err) != want {
				t.Errorf("%q, the next page: %v, want %s", field, err, want)
			}
			continue
		}
		var token PageToken
		if err := decodeConditionPageToken(first.PageToken, &token); err != nil || token.PageLastValue == nil {
			t.Errorf("%q: the token of the next page is %+v, %v", field, token, err)
		}
		if field != "" && token.PageLastValue != int64(7) {
			t.Errorf("%q: the next page begins after %v, want 7", field, token.PageLastValue)
		}
	}
	_ = streamed{}.hidden
	// A page that is not full needs no value, so it is there as before.
	m, _ := answered(t, counted, batch(full()...))
	if page, err := StreamQuery[streamed](t.Context(), m, "t", &database.StreamQueryRequest{PageField: "nope", Limit: 5, NoCount: true}); err != nil || len(page.Data) != 1 {
		t.Errorf("a page that is not full: %v", err)
	}
}
