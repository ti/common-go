package mysql

import (
	"errors"

	"github.com/go-sql-driver/mysql"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ConvertError converts database errors to gRPC status errors
// nolint: gomnd
func ConvertError(err error) error {
	if mySQLError, ok := errors.AsType[*mysql.MySQLError](err); ok {
		// if the database is not found, return the error
		var code codes.Code
		switch mySQLError.Number {
		// ER_BAD_DB_ERROR, ER_NO_SUCH_TABLE
		case 1049, 1146:
			code = codes.NotFound
		// ER_DUP_ENTRY: a unique key is already taken
		case 1062, 1602:
			code = codes.AlreadyExists
		// ER_LOCK_DEADLOCK, ER_LOCK_WAIT_TIMEOUT, ER_LOCK_NOWAIT: lost against
		// another transaction; the caller may retry
		case 1213, 1205, 3572:
			code = codes.Aborted
		// ER_QUERY_TIMEOUT, and ER_STATEMENT_TIMEOUT of MariaDB: it took longer
		// than max_execution_time
		case 3024, 1969:
			code = codes.DeadlineExceeded
		// ER_CON_COUNT_ERROR, ER_TOO_MANY_USER_CONNECTIONS,
		// ER_USER_LIMIT_REACHED, ER_SERVER_SHUTDOWN
		case 1040, 1203, 1226, 1053:
			code = codes.Unavailable
		// ER_BAD_NULL_ERROR, ER_NO_DEFAULT_FOR_FIELD
		case 1048, 1364:
			code = codes.InvalidArgument
		case 1690:
			code = codes.OutOfRange
		case 2000:
			code = codes.NotFound
		default:
			code = codes.Unknown
		}
		err = status.Errorf(code, "error for code %d, message %s",
			mySQLError.Number, mySQLError.Message)
	}
	return err
}
