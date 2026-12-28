package sql

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// What a dialect cannot say is an error, not a condition that finds nothing or
// something else.
func TestConditionsThatADialectHasNot(t *testing.T) {
	for name, tc := range map[string]struct {
		scheme  string
		compact bool
		cond    database.CE
		want    codes.Code
	}{
		"a value inside a column on PostgreSQL": {schemePostgres, false, database.CE{Key: "profile.city", Value: "Paris"}, codes.Unimplemented},
		"no value inside a list":                {schemeSQLite, false, database.CE{Key: "groups[*].id"}, codes.InvalidArgument},
		"another value inside a list on MySQL":  {schemeMysql, false, database.CE{Key: "groups[*].id", Value: "a", C: database.Ne}, codes.InvalidArgument},
		"one of several values on MySQL":        {schemeMysql, false, database.CE{Key: "profile.city", Value: []string{"a"}, C: database.In}, codes.InvalidArgument},
		"another value on MariaDB":              {schemeMysql, true, database.CE{Key: "profile.city", Value: "Paris", C: database.Ne}, codes.InvalidArgument},
		"a time inside a column":                {schemeMysql, false, database.CE{Key: "profile.at", Value: new(time.Now())}, codes.InvalidArgument},
		"one of several times inside a column":  {schemeSQLite, false, database.CE{Key: "profile.at", Value: []time.Time{time.Now()}, C: database.In}, codes.InvalidArgument},
		"all of a text":                         {schemeMysql, false, database.CE{Key: "labels", Value: "a", C: database.ContainsAll}, codes.InvalidArgument},
		"one of a nil":                          {schemePostgres, false, database.CE{Key: "labels", Value: []any{"a", nil}, C: database.ContainsAny}, codes.InvalidArgument},
	} {
		where, _, err := buildWhere(tc.scheme, "", database.C{tc.cond}, tc.compact)
		if status.Code(err) != tc.want {
			t.Errorf("%s: %q, %v; want %s", name, where, err, tc.want)
		}
	}
	for key, scheme := range map[string]string{
		"-groups": schemeMysql, "-groups.id": schemeMysql, "-groups[*]": schemeMysql, "-groups[*].": schemeMysql, "-groups[2].id": schemeSQLite,
		"-groups[*].id": schemePostgres,
	} {
		want := codes.InvalidArgument
		if scheme == schemePostgres {
			want = codes.Unimplemented
		}
		_, _, err := convertDocsToSet(scheme, false, "t", database.D{{Key: "name", Value: "x"}, {Key: key, Value: "a"}})
		if status.Code(err) != want {
			t.Errorf("update key %q on %s: %v, want %s", key, scheme, err, want)
		}
	}
}

// eachJSON runs fn on the engines that store objects and lists of them as JSON.
func eachJSON(t *testing.T, fn func(t *testing.T, s *SQL, jsonType string)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { fn(t, open(t, "sqlite::memory:"), "text") })
	t.Run("TEST_MYSQL_URI", func(t *testing.T) { fn(t, open(t, env(t, "TEST_MYSQL_URI")), "json") })
	t.Run("TEST_MYSQL_URI compact", func(t *testing.T) { fn(t, open(t, env(t, "TEST_MYSQL_URI")+"&compact=true"), "json") })
}

// Conditions on a value inside a column. A field that is not there, one that is null,
// and a column without an object have no value.
func TestValueInsideAColumn(t *testing.T) {
	type row struct {
		ID int64 `json:"id"`
	}
	const ne, lt, gt, in = database.Ne, database.Lt, database.Gt, database.In
	eachJSON(t, func(t *testing.T, s *SQL, jsonType string) {
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_paths", "CREATE TABLE dbtest_paths (id bigint PRIMARY KEY, profile "+jsonType+", `groups` "+jsonType+")",
			`INSERT INTO dbtest_paths VALUES (1, '{"city":"Paris","age":30,"on":true}', '[{"id":"a_b","n":1},{"id":"x"}]'),
			(2, '{"city":"P_ris","age":31,"on":false}', '[{"id":"x"},{"id":"a_b"}]'), (3, '{"city":null}', '[{"id":"aXb"},{"n":2}]'),
			(4, '{}', '[]'), (5, NULL, NULL)`)
		defer s.mustExec(t, "DROP TABLE dbtest_paths")
		for _, tc := range []struct {
			cond    database.CE
			want    []int64
			refused bool
		}{
			{cond: database.CE{Key: "profile.city"}, want: []int64{3, 4, 5}},
			{cond: database.CE{Key: "profile.city", C: ne}, want: []int64{1, 2}},
			{cond: database.CE{Key: "profile.city", Value: "Paris"}, want: []int64{1}},
			{cond: database.CE{Key: "profile.city", Value: "P_ris"}, want: []int64{2}},
			{cond: database.CE{Key: "profile.city", Value: "paris"}},
			{cond: database.CE{Key: "profile.city", Value: "Paris", C: ne}, want: []int64{2}, refused: s.compactMode},
			{cond: database.CE{Key: "profile.city", Value: "a", C: lt}, want: []int64{1, 2}, refused: s.compactMode},
			{cond: database.CE{Key: "profile.age", Value: 30}, want: []int64{1}},
			{cond: database.CE{Key: "profile.age", Value: 30, C: gt}, want: []int64{2}, refused: s.compactMode},
			{cond: database.CE{Key: "profile.on", Value: true}, want: []int64{1}},
			{cond: database.CE{Key: "profile.on", Value: true, C: ne}, want: []int64{2}, refused: s.compactMode},
			{cond: database.CE{Key: "profile.age", Value: []int{30, 32}, C: in}, want: []int64{1}, refused: s.scheme == schemeMysql},
			{cond: database.CE{Key: "groups[*].id", Value: "a_b"}, want: []int64{1, 2}},
			{cond: database.CE{Key: "groups[*].n", Value: 2}, want: []int64{3}},
			{cond: database.CE{Key: "groups[0].id", Value: "a_b"}, want: []int64{1}},
			{cond: database.CE{Key: "groups[1].id", Value: "a_b"}, want: []int64{2}},
			{cond: database.CE{Key: "groups[5].id", Value: "a_b"}},
			{cond: database.CE{Key: "groups[1].id"}, want: []int64{3, 4, 5}},
		} {
			var rows []*row
			err := s.Find(t.Context(), "dbtest_paths", database.C{tc.cond}, []string{"id"}, 0, &rows)
			if tc.refused {
				if status.Code(err) != codes.InvalidArgument {
					t.Errorf("%+v: %v, want InvalidArgument", tc.cond, err)
				}
				continue
			}
			var got []int64
			for _, r := range rows {
				got = append(got, r.ID)
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("%+v: %v, %v; want %v", tc.cond, got, err, tc.want)
			}
		}
	})
}

// The update key "-list[*].field" removes each object with this value, and nothing
// else. On MySQL it emptied a list in which there was none.
func TestRemoveFromAListOfObjects(t *testing.T) {
	type row struct {
		ID     int64            `json:"id"`
		Name   string           `json:"name"`
		Groups []map[string]any `json:"groups"`
	}
	eachJSON(t, func(t *testing.T, s *SQL, jsonType string) {
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_groups", "CREATE TABLE dbtest_groups (id bigint PRIMARY KEY, name varchar(20), `groups` "+jsonType+")")
		defer s.mustExec(t, "DROP TABLE dbtest_groups")
		for name, tc := range map[string]struct {
			groups any
			value  any
			want   string
		}{
			"nobody":                      {`[{"id":"a"},{"id":"b"}]`, "c", `[{"id":"a"},{"id":"b"}]`},
			"behind one that has no id":   {`[{"n":1},{"id":"a"},{"id":"b"}]`, "a", `[{"n":1},{"id":"b"}]`},
			"each of two":                 {`[{"id":"a"},{"id":"b"},{"id":"a","n":2}]`, "a", `[{"id":"b"}]`},
			"the last one":                {`[{"id":"a"}]`, "a", `[]`},
			"signs that stand for others": {`[{"id":"userX1"},{"id":"USER_1"},{"id":"user_1"}]`, "user_1", `[{"id":"userX1"},{"id":"USER_1"}]`},
			"a number":                    {`[{"id":5},{"id":6}]`, 5, `[{"id":6}]`},
			"what else is in it":          {`[{"id":"a"},{"id":"b","s":"x\"\\y","l":[1,{"on":true,"no":null}]}]`, "a", `[{"id":"b","l":[1,{"no":null,"on":true}],"s":"x\"\\y"}]`},
			"an empty list":               {`[]`, "a", `[]`},
			"no list":                     {nil, "a", `[]`},
		} {
			one := database.C{{Key: "id", Value: 1}}
			if _, err := s.ExecQuery(t.Context(), "INSERT INTO dbtest_groups VALUES (1, 'old', ?)", tc.groups); err != nil {
				t.Fatal(err)
			}
			set := database.D{{Key: "-groups[*].id", Value: tc.value}, {Key: "name", Value: "new"}}
			if n, err := s.UpdateOne(t.Context(), "dbtest_groups", one, set); err != nil || n != 1 {
				t.Errorf("%s: %d, %v", name, n, err)
			}
			got := row{Groups: []map[string]any{}}
			if err := s.FindOne(t.Context(), "dbtest_groups", one, &got); err != nil {
				t.Fatal(err)
			}
			if groups, _ := json.Marshal(got.Groups); string(groups) != tc.want || got.Name != "new" {
				t.Errorf("%s: %s of %q, want %s", name, groups, got.Name, tc.want)
			}
			if _, err := s.Delete(t.Context(), "dbtest_groups", one); err != nil {
				t.Fatal(err)
			}
		}
	})
}
