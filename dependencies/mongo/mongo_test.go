package mongo

import (
	"context"
	"net/url"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ti/common-go/dependencies/database"
)

// TestMongo test database json mapping problem
func TestMongo(t *testing.T) {
	type TestModel struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		TestName string `json:"test_name"`
	}
	u, _ := url.Parse("mongodb://127.0.0.1:27017/test")
	mgo := &Mongo{}
	ctx, cc := context.WithTimeout(t.Context(), 3*time.Second)
	defer cc()
	err := mgo.Init(ctx, u)
	if err != nil {
		// The mongodb is not init, just ignore
		return
	}
	value := "test"
	col := mgo.Collection(value)
	_ = col.Drop(ctx)
	data := &TestModel{
		ID:       value,
		Name:     value,
		TestName: value,
	}
	_, err = col.InsertOne(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	ret := col.FindOne(ctx, bson.D{{Key: "id", Value: "test"}})
	if ret.Err() != nil {
		t.Fatal(ret.Err())
	}
	var dataOrg TestModel
	err = ret.Decode(&dataOrg)
	if err != nil {
		t.Fatal(ret.Err())
	}
	if dataOrg.Name != value || dataOrg.TestName != value {
		t.Fatal("test data does not match")
	}
	_ = col.Drop(ctx)
}

// A filter names a field once. A server that gets it twice may use either
// condition or both; which one is not defined.
func TestGetConditionNamesAFieldOnce(t *testing.T) {
	ce := func(key string, c database.Condition, value any) database.CE {
		return database.CE{Key: key, C: c, Value: value}
	}
	// A document that is the value of an equality is not a place for operators.
	document := bson.D{{Key: "$gt", Value: 0}}
	for _, tc := range []struct {
		name  string
		conds database.C
		want  string
	}{
		{"nothing", nil, `{"project":"p"}`},
		{"a field each", database.C{ce("a", database.Eq, 1), ce("b", database.Lt, 2), ce("c", database.Contains, "x")},
			`{"project":"p","a":1,"b":{"$lt":2},"c":"x"}`},
		{"a range", database.C{ce("a", database.Gt, 1), ce("b", database.Eq, 0), ce("a", database.Lte, 5), ce("a", database.Ne, 3)},
			`{"project":"p","a":{"$gt":1,"$lte":5,"$ne":3},"b":0}`},
		{"one operator twice", database.C{ce("a", database.Ne, 1), ce("a", database.Ne, 2)},
			`{"$and":[{"project":"p","a":{"$ne":1}},{"a":{"$ne":2}}]}`},
		{"an equality and a range", database.C{ce("a", database.Eq, 1), ce("a", database.Lt, 2)},
			`{"$and":[{"project":"p","a":1},{"a":{"$lt":2}}]}`},
		{"a document and a range", database.C{ce("a", database.Eq, document), ce("a", database.Lt, 2)},
			`{"$and":[{"project":"p","a":{"$gt":0}},{"a":{"$lt":2}}]}`},
		{"one path in two spellings", database.C{ce("a[*].b", database.Gt, 1), ce("a.b", database.Lt, 2)},
			`{"project":"p","a.b":{"$gt":1,"$lt":2}}`},
		{"alternatives", database.C{database.AnyOf(database.C{ce("a", database.Gt, 1), ce("a", database.Lt, 3)}, database.C{ce("b", database.Eq, 0)})},
			`{"project":"p","$or":[{"a":{"$gt":1,"$lt":3}},{"b":0}]}`},
		{"alternatives twice", database.C{database.AnyOf(database.C{ce("a", database.Eq, 1)}), database.AnyOf(database.C{ce("b", database.Eq, 2)})},
			`{"$and":[{"project":"p","$or":[{"a":1}]},{"$or":[{"b":2}]}]}`},
		{"no alternative", database.C{database.AnyOf()}, `{"project":"p","$or":[{"_id":{"$in":[]}}]}`},
	} {
		filter, err := getCondition("p", tc.conds)
		if err != nil {
			t.Fatal(err)
		}
		got, err := bson.MarshalExtJSON(filter, false, false)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s:\n got %s (%v)\nwant %s", tc.name, got, err, tc.want)
		}
	}
}
