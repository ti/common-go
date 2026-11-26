// Package sqlite holds the SQLite specifics of the SQL adapter that need no
// driver: it does not import one, so it is safe to link into programs that
// never open a SQLite database.
package sqlite

import (
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SQLite result codes (https://www.sqlite.org/rescode.html). The low byte of
// an extended code is its primary code.
const (
	codeBusy                 = 5
	codeLocked               = 6
	codeConstraintNotNull    = 1299
	codeConstraintPrimaryKey = 1555
	codeConstraintUnique     = 2067
	codeConstraintRowID      = 2579
)

// coder is implemented by the error type of modernc.org/sqlite; Code returns
// the extended SQLite result code.
type coder interface {
	error
	Code() int
}

// resultCode returns the extended SQLite result code carried by err.
func resultCode(err error) (int, bool) {
	if e, ok := errors.AsType[coder](err); ok {
		return e.Code(), true
	}
	return 0, false
}

// IsBusy reports whether err means that another connection holds the lock
// the statement needs (SQLITE_BUSY, SQLITE_LOCKED). The statement may be
// tried again.
func IsBusy(err error) bool {
	code, ok := resultCode(err)
	return ok && (code&0xff == codeBusy || code&0xff == codeLocked)
}

// ConvertError converts database errors to gRPC status errors
func ConvertError(err error) error {
	sqliteCode, ok := resultCode(err)
	if !ok {
		return err
	}
	var code codes.Code
	switch {
	// a unique or primary key is already taken
	case sqliteCode == codeConstraintUnique, sqliteCode == codeConstraintPrimaryKey, sqliteCode == codeConstraintRowID:
		code = codes.AlreadyExists
	// lost against another connection after the busy timeout; the caller
	// may retry
	case IsBusy(err):
		code = codes.Aborted
	case sqliteCode == codeConstraintNotNull:
		code = codes.InvalidArgument
	// SQLITE_ERROR has no extended code for a missing table
	case strings.Contains(err.Error(), "no such table"):
		code = codes.NotFound
	default:
		code = codes.Unknown
	}
	return status.Errorf(code, "error for code %d, message %s", sqliteCode, err.Error())
}
