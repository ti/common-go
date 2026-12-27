// Package unreadable keeps the words of a request that cannot be read out of
// the log.
//
// A parser says what it cannot read by quoting it. The caller gets that with
// the answer. In the log it would be a part of the request, which is there only
// where somebody has asked for it (logBody).
package unreadable

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type contextKey struct{}

// NewContext returns a context of a request that takes a [Note].
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, contextKey{}, new(atomic.Pointer[string]))
}

// Note keeps what a parser has said of the request of ctx, and returns it.
// Whoever reads a request calls it: on its way to the log the error changes its
// type and its code, and other words come before it, but the parser's stay.
func Note(ctx context.Context, err error) error {
	if said, ok := ctx.Value(contextKey{}).(*atomic.Pointer[string]); ok {
		text := err.Error()
		said.Store(&text)
	}
	return err
}

var (
	place = regexp.MustCompile(`\(line \d+:\d+\)`)
	// protobuf is what its JSON parser says of a value: the place, then the value.
	protobuf = regexp.MustCompile(`(?s)proto:[ \x{a0}](?:syntax error )?\(line \d+:\d+\).*`)
)

// Message returns the message of st for the log. Instead of what a parser has
// said it has the place in the request, if that was named.
func Message(ctx context.Context, st *status.Status) string {
	message := st.Message()
	if said, ok := ctx.Value(contextKey{}).(*atomic.Pointer[string]); ok {
		if text := said.Load(); text != nil && *text != "" {
			message = strings.ReplaceAll(message, *text, unquoted(*text))
		}
	}
	if st.Code() == codes.InvalidArgument {
		// Generated gateway code reads the request itself, and so may a handler.
		message = protobuf.ReplaceAllStringFunc(message, unquoted)
	}
	return message
}

func unquoted(text string) string {
	return strings.TrimSpace("unreadable " + place.FindString(text))
}
