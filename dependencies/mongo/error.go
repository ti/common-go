package mongo

import (
	"errors"
	"slices"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

// IsNotFoundError check if it is not found
func IsNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mongo.ErrNoDocuments) || errors.Is(err, mongo.ErrNilDocument) || errors.Is(err, mongo.ErrNilCursor) {
		return true
	}
	return false
}

// IsConflictError reports whether a unique index has refused a record.
func IsConflictError(err error) bool {
	return mongo.IsDuplicateKeyError(err)
}

// isDisconnected reports whether err is about the server and not about the call: it
// is not there, it shuts down, or it no longer is the primary.
func isDisconnected(err error) bool {
	if _, ok := errors.AsType[topology.ServerSelectionError](err); ok || mongo.IsNetworkError(err) {
		return true
	}
	se, ok := errors.AsType[mongo.ServerError](err)
	return ok && slices.ContainsFunc([]int{91, 189, 10107, 11600, 11602, 13435, 13436}, se.HasErrorCode)
}
