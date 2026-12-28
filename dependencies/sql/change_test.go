package sql

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// What a dialect cannot do is refused by name, not left to the server, and so is
// what no test shows: the JSON functions on MariaDB, which the option compact is for.
func TestChangeSQLRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		scheme  string
		compact bool
		column  string
		change  database.Change
	}{
		"a list in compact mode":        {schemeMysql, true, "labels", database.AddToSet("a")},
		"a member less in compact mode": {schemeMysql, true, "labels", database.Pull("a")},
		"inside a column on MySQL":      {schemeMysql, false, "stats.n", database.Inc(1)},
		"inside a column on PostgreSQL": {schemePostgres, false, "stats.n", database.Inc(1)},
		"inside a column on SQLite":     {schemeSQLite, false, "groups[*]", database.Pull("a")},
		"no column":                     {schemeSQLite, false, "n` = 1, `m", database.Inc(1)},
		"no change":                     {schemeSQLite, false, "n", database.Change{}},
		"another dialect":               {"oracle", false, "labels", database.AddToSet("a")},
	} {
		_, _, err := changeSQL(tc.scheme, tc.compact, "t", tc.column, tc.change)
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), tc.scheme) {
			t.Errorf("%s: %v, want InvalidArgument that names %s", name, err, tc.scheme)
		}
	}
	if expr, args, err := changeSQL(schemeMysql, true, "t", "n", database.Inc(1)); err != nil || len(args) != 1 {
		t.Errorf("Inc in compact mode: %q, %v, %v", expr, args, err)
	}
}

// A value that cannot be written is an error. The field was left out before, and
// the update of the others counted as done.
func TestUpdateOfWhatCannotBeWritten(t *testing.T) {
	for name, value := range map[string]any{
		"a change inside another value": map[string]any{"n": database.Inc(1)},
		"a function":                    []func(){nil, func() {}},
	} {
		_, _, err := convertDocsToSet(schemeSQLite, false, "t", database.D{{Key: "title", Value: "t"}, {Key: "stats", Value: value}})
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "stats") {
			t.Errorf("%s: %v, want InvalidArgument that names the field", name, err)
		}
	}
}
