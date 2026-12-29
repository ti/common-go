// Package logline knows which logger writes the line that the access log has of a
// call.
//
// It need not be the one in the context of the handler ([log.Extract]): an
// interceptor or a middleware of the service may have given that another.
package logline

import (
	"context"

	"github.com/ti/common-go/log"
)

type contextKey struct{}

// NewContext returns a context that goes on knowing the logger that ctx has now.
// Whoever writes the line of a call with that one calls it.
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, contextKey{}, log.Extract(ctx))
}

// Inject adds fields to the line of the call of ctx, and reports whether the call
// has one.
func Inject(ctx context.Context, fields map[string]any) bool {
	line, ok := ctx.Value(contextKey{}).(log.Logger)
	if ok {
		line.Inject(fields)
	}
	return ok
}
