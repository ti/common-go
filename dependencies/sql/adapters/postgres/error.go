package postgres

import (
	"errors"

	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ConvertError converts database errors to gRPC status errors
func ConvertError(err error) error {
	if pgError, ok := errors.AsType[*pq.Error](err); ok {
		// if the database is not found, return the error
		var code codes.Code
		switch pgError.Code {
		// unique_violation
		case "23505":
			code = codes.AlreadyExists
		// serialization_failure, deadlock_detected, lock_not_available: lost
		// against another transaction; the caller may retry
		case "40001", "40P01", "55P03":
			code = codes.Aborted
		// query_canceled: it took longer than statement_timeout
		case "57014":
			code = codes.DeadlineExceeded
		// too_many_connections, admin_shutdown, crash_shutdown, cannot_connect_now
		case "53300", "57P01", "57P02", "57P03":
			code = codes.Unavailable
		// not_null_violation
		case "23502":
			code = codes.InvalidArgument
		// object_not_in_prerequisite_state, invalid_column_reference: ON CONFLICT with
		// a constraint that is deferrable, or without a unique index
		case "55000", "42P10":
			code = codes.FailedPrecondition
		// undefined_table
		case "42P01":
			code = codes.NotFound
		default:
			code = codes.Unknown
		}
		err = status.Errorf(code, "error for code %s, message %s",
			pgError.Code, pgError.Message)
	}
	return err
}
