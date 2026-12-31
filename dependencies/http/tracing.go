package http

import (
	"net/http"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	depuri "github.com/ti/common-go/dependencies/uri"
)

// traced returns next with a client span for every request that it sends, one
// for each step of a redirect.
func traced(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport // as otelhttp has it
	}
	return otelhttp.NewTransport(&redactedSpan{next: next})
}

// redactedSpan keeps the credentials of a request out of its span. otelhttp
// v0.73.0 has the whole address in url.full, where it masks the signature
// parameters of two clouds and nothing else, and the text of an error in the
// status. It is inside the transport of otelhttp: the span has its attributes
// there and is not ended yet.
type redactedSpan struct{ next http.RoundTripper }

// RoundTrip implements [http.RoundTripper].
func (t *redactedSpan) RoundTrip(req *http.Request) (*http.Response, error) {
	if span := trace.SpanFromContext(req.Context()); span.IsRecording() && req.URL != nil {
		address := *req.URL
		address.User = nil // as otelhttp has it
		span.SetAttributes(attribute.String("url.full", depuri.Redact(address.String())))
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		// otelhttp takes its text for the status. The caller gets the same text,
		// and finds the error of next in it.
		err = withoutAddress(err)
	}
	return resp, err
}

// plainPath is what a request is called in the name of the span around it and in
// the http_path label of the metrics: its path, or the address when it has one of
// its own. It has no query and no fragment, which can hold a token or an id,
// because these names are what a backend groups by.
func plainPath(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if strings.Contains(path, "://") {
		return depuri.Redact(path) // the password of the user part
	}
	return path
}
