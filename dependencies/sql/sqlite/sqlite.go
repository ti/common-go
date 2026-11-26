// Package sqlite registers the sqlite scheme of the SQL adapter and links
// its driver, the pure Go modernc.org/sqlite (no cgo):
//
//	import _ "github.com/ti/common-go/dependencies/sql/sqlite"
//
//	db, err := database.New(ctx, "sqlite:///var/lib/app/app.db")
//	db, err := database.New(ctx, "sqlite:data/app.db")
//	db, err := database.New(ctx, "sqlite::memory:")
//
// The dialect itself lives in the parent package. The driver is a separate
// import because it is large; programs that only use MySQL or PostgreSQL do
// not link it.
package sqlite

import (
	"context"
	"net/url"

	_ "modernc.org/sqlite" // registers the database/sql driver "sqlite"

	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/sql"
)

func init() {
	database.RegisterImplements("sqlite", func(ctx context.Context, u *url.URL) (database.Database, error) {
		s := &sql.SQL{}
		return s, s.Init(ctx, u)
	})
}
