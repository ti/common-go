package grpcmux

import (
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// redactedQueryValue replaces every query parameter value on a server span.
const redactedQueryValue = "REDACTED"

// redactSpanQuery overwrites the url.query attribute that otelhttp (v0.73.0
// and later) sets on the server span of r. otelhttp only redacts a few cloud
// signature parameters, so authorization codes, tokens and other secrets that
// arrive in a query string would be exported to the trace backend. The span
// keeps the parameter names; the values are replaced.
func redactSpanQuery(r *http.Request) {
	if r.URL == nil || r.URL.RawQuery == "" {
		return
	}
	trace.SpanFromContext(r.Context()).SetAttributes(
		attribute.String("url.query", redactQueryValues(r.URL.RawQuery)),
	)
}

// redactQueryValues returns rawQuery with every value replaced by
// redactedQueryValue: "code=abc&state=xyz&flag" becomes
// "code=REDACTED&state=REDACTED&flag".
func redactQueryValues(rawQuery string) string {
	var b strings.Builder
	for pair := range strings.SplitSeq(rawQuery, "&") {
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		name, _, hasValue := strings.Cut(pair, "=")
		b.WriteString(name)
		if hasValue {
			b.WriteByte('=')
			b.WriteString(redactedQueryValue)
		}
	}
	return b.String()
}
