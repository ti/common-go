package sql

import (
	"slices"
	"testing"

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
		"another value on MariaDB":              {schemeMysql, true, database.CE{Key: "profile.city", Value: "Paris", C: database.Ne}, codes.InvalidArgument},
		"all of a text":                         {schemeMysql, false, database.CE{Key: "labels", Value: "a", C: database.ContainsAll}, codes.InvalidArgument},
		"one of a nil":                          {schemePostgres, false, database.CE{Key: "labels", Value: []any{"a", nil}, C: database.ContainsAny}, codes.InvalidArgument},
	} {
		where, _, err := buildWhere(tc.scheme, "", database.C{tc.cond}, tc.compact)
		if status.Code(err) != tc.want {
			t.Errorf("%s: %q, %v; want %s", name, where, err, tc.want)
		}
	}
	for _, key := range []string{"-groups", "-groups.id", "-groups[*]"} {
		_, _, err := convertDocsToSet(schemeMysql, false, "t", database.D{{Key: "name", Value: "x"}, {Key: key, Value: "a"}})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("update key %q: %v, want InvalidArgument", key, err)
		}
	}
}

// A field that is not there, one that is null, and a column without an object have
// no value.
func TestNoValueInsideAColumn(t *testing.T) {
	type row struct {
		ID int64 `json:"id"`
	}
	check := func(t *testing.T, s *SQL, jsonType string) {
		t.Helper()
		s.mustExec(t, "DROP TABLE IF EXISTS dbtest_paths", "CREATE TABLE dbtest_paths (id bigint PRIMARY KEY, profile "+jsonType+")",
			`INSERT INTO dbtest_paths VALUES (1, '{"city":"Paris"}'), (2, '{"city":null}'), (3, '{}'), (4, NULL)`)
		defer s.mustExec(t, "DROP TABLE dbtest_paths")
		for _, tc := range []struct {
			cond database.CE
			want []int64
		}{
			{database.CE{Key: "profile.city"}, []int64{2, 3, 4}},
			{database.CE{Key: "profile.city", C: database.Ne}, []int64{1}},
			{database.CE{Key: "profile.city", Value: "Paris"}, []int64{1}},
		} {
			var rows []*row
			err := s.Find(t.Context(), "dbtest_paths", database.C{tc.cond}, []string{"id"}, 0, &rows)
			got := make([]int64, len(rows))
			for i, r := range rows {
				got[i] = r.ID
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("%+v: %v, %v; want %v", tc.cond, got, err, tc.want)
			}
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, open(t, "sqlite::memory:"), "text") })
	t.Run("TEST_MYSQL_URI", func(t *testing.T) { check(t, open(t, env(t, "TEST_MYSQL_URI")), "json") })
}
