package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recordSpans installs a provider and the propagation of the trace context for
// the clients that the test makes after it.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	provider, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(provider)
		otel.SetTextMapPropagator(propagator)
	})
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return spans
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func spanAttribute(span sdktrace.ReadOnlySpan, key attribute.Key) string {
	for _, kv := range span.Attributes() {
		if kv.Key == key {
			return kv.Value.AsString()
		}
	}
	return ""
}

// The spans of a client go to the trace backend. They say where a request went,
// and have no credential: not in the name, the attributes, the events or the
// status.
func TestSpansHaveNoCredentials(t *testing.T) {
	const secret = "S3CRET"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			w.Header().Set("Location", "/callback?code="+secret+"&state=1#access_token="+secret)
			w.WriteHeader(http.StatusFound)
		}
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	get := func(path string) func(context.Context, *HTTP) error {
		return func(ctx context.Context, h *HTTP) error {
			return h.Request(ctx, http.MethodGet, path, nil, nil, nil)
		}
	}
	failing := func(cause error) func(context.Context, *HTTP) error {
		return func(ctx context.Context, h *HTTP) error {
			h.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, cause }))
			err := h.Request(ctx, http.MethodGet, "/t?token="+secret, nil, nil, nil)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("the error is %v and no longer the one of the transport", err)
			}
			return err
		}
	}
	quoting := &url.Error{Op: "Get", URL: "http://sts/t?token=" + secret, Err: io.ErrUnexpectedEOF}
	for name, test := range map[string]struct {
		send      func(context.Context, *HTTP) error
		addresses []string // url.full of the client spans
		span      string   // the name of the span around them
		status    string   // what the status of the last one begins with; it failed then
		errorType string
	}{
		"Request": {
			send:      get("/t?client_secret=" + secret + "&page=2"),
			addresses: []string{server.URL + "/t?client_secret=xxxxx&page=2"},
			span:      "/t",
		},
		"Request of a whole address": {
			send:      get("http://me:" + secret + "@" + host + "/t?token=" + secret + "#id_token=" + secret),
			addresses: []string{server.URL + "/t?token=xxxxx#xxxxx"},
			span:      "http://me:xxxxx@" + host + "/t",
		},
		"Request with a fragment": {
			send:      get("/t#access_token=" + secret),
			addresses: []string{server.URL + "/t#xxxxx"},
			span:      "/t",
		},
		"signed link": { // what otelhttp masks by itself stays masked
			send: get("/o?X-Amz-Credential=" + secret + "&X-Amz-Signature=" + secret + "&X-Amz-Date=1&sig=" + secret),
			addresses: []string{
				server.URL + "/o?X-Amz-Credential=xxxxx&X-Amz-Signature=xxxxx&X-Amz-Date=1&sig=xxxxx",
			},
			span: "/o",
		},
		"Download": {
			send: func(ctx context.Context, h *HTTP) error {
				_, err := h.Download(ctx, server.URL+"/file?access_token="+secret, io.Discard)
				return err
			},
			addresses: []string{server.URL + "/file?access_token=xxxxx"},
		},
		"proxy of one request": {
			send: func(ctx context.Context, h *HTTP) error {
				return get("http://upstream.invalid/t?key="+secret)(WithProxy(ctx, server.URL), h)
			},
			addresses: []string{"http://upstream.invalid/t?key=xxxxx"},
			span:      "http://upstream.invalid/t",
		},
		"redirect": {
			send:      get("/moved?ticket=" + secret),
			addresses: []string{server.URL + "/moved?ticket=xxxxx", server.URL + "/callback?code=xxxxx&state=1#xxxxx"},
			span:      "/moved",
		},
		"SetTransport": {
			send: func(ctx context.Context, h *HTTP) error {
				h.SetTransport(http.DefaultTransport)
				return get("/t?password="+secret)(ctx, h)
			},
			addresses: []string{server.URL + "/t?password=xxxxx"},
			span:      "/t",
		},
		"no answer": {
			send:      get(gone.URL + "/t?token=" + secret),
			addresses: []string{gone.URL + "/t?token=xxxxx"},
			span:      gone.URL + "/t",
			status:    "dial tcp ",
			errorType: "*net.OpError",
		},
		"error with an address": {
			send:      failing(quoting),
			addresses: []string{server.URL + "/t?token=xxxxx"},
			span:      "/t",
			status:    `Get "http://sts/t?…": unexpected EOF`,
			errorType: "*url.Error",
		},
		"error around one with an address": {
			send:      failing(fmt.Errorf("sign the request: %w", quoting)),
			addresses: []string{server.URL + "/t?token=xxxxx"},
			span:      "/t",
			status:    "sign the request: Get …",
			errorType: "*url.Error",
		},
	} {
		t.Run(name, func(t *testing.T) {
			spans := recordSpans(t)
			h := newTestClient(t, server.URL+"?tracing=true")
			if err := test.send(t.Context(), h); (err != nil) != (test.status != "") {
				t.Fatal(err)
			}
			var addresses []string
			var last sdktrace.ReadOnlySpan
			around := ""
			for _, span := range spans.Ended() {
				all := fmt.Sprint(span.Name(), span.Attributes(), span.Events(), span.Status())
				if strings.Contains(all, secret) {
					t.Errorf("a credential is in the span %s", all)
				}
				if span.SpanKind() != trace.SpanKindClient {
					around = span.Name()
					continue
				}
				addresses = append(addresses, spanAttribute(span, "url.full"))
				last = span
			}
			if !slices.Equal(addresses, test.addresses) {
				t.Errorf("url.full is %q, want %q", addresses, test.addresses)
			}
			if around != test.span {
				t.Errorf("the span of the request is %q, want %q", around, test.span)
			}
			if last == nil || test.status == "" {
				return
			}
			if got := last.Status().Description; !strings.HasPrefix(got, test.status) {
				t.Errorf("the status is %q, want %q", got, test.status)
			}
			if got := spanAttribute(last, "error.type"); got != test.errorType {
				t.Errorf("error.type is %q, want %q", got, test.errorType)
			}
		})
	}
}

// Every request has the client span in its traceparent, and they share a
// connection, of the client and of a proxy.
func TestTracingPropagatesOnOneConnection(t *testing.T) {
	var parents []string
	server, conns := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		parents = append(parents, r.Header.Get("Traceparent"))
		if r.URL.Query().Get("token") != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = w.Write([]byte("ok"))
	})
	for name, ctx := range map[string]context.Context{
		"client": t.Context(),
		"proxy":  WithProxy(t.Context(), server.URL),
	} {
		t.Run(name, func(t *testing.T) {
			spans := recordSpans(t)
			parents = nil
			conns.Store(0)
			h := newTestClient(t, server.URL+"?tracing=true")
			for range 5 {
				// The server gets the token as it is.
				if err := h.Request(ctx, http.MethodGet, "/t?token=s3cret", nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			var want []string
			for _, span := range spans.Ended() {
				if c := span.SpanContext(); span.SpanKind() == trace.SpanKindClient {
					want = append(want, fmt.Sprintf("00-%s-%s-01", c.TraceID(), c.SpanID()))
				}
			}
			if len(want) != 5 || !slices.Equal(parents, want) {
				t.Errorf("traceparent is %q, want %q", parents, want)
			}
			if n := conns.Load(); n != 1 {
				t.Errorf("%d connections for 5 requests", n)
			}
		})
	}
}
