package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	prom "github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
)

// An answer that cannot be read is described and not quoted: the error goes to
// the log.
func TestUnreadableAnswerIsNotQuoted(t *testing.T) {
	const secret, secretNumber = "ya29-s3cret", "8675309"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/token":
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":"soon"}`, secret)
		case "/cut":
			_, _ = fmt.Fprintf(w, `{"access_token":%q`, secret)
		case "/proto":
			_, _ = fmt.Fprintf(w, `{"service":%s}`, secretNumber)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "<html>%s</html>", secret)
		}
	}))
	defer server.Close()
	h := newTestClient(t, server.URL)
	type token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	for path, want := range map[string]string{
		"/token": `an answer of 50 bytes (status 200, content type "application/json; charset=utf-8") to *http.token: ` +
			`json: cannot unmarshal string into Go struct field token.expires_in of type int`,
		"/cut":   "unexpected end of JSON input",
		"/page":  `an answer of 24 bytes (status 502, content type "text/html")`,
		"/proto": `*grpc_health_v1.HealthCheckRequest: invalid value (line 1:12)`,
	} {
		into := any(new(token))
		if path == "/proto" {
			into = new(pbhealth.HealthCheckRequest)
		}
		err := h.Request(t.Context(), http.MethodGet, path, nil, nil, into)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), secretNumber) {
			t.Errorf("%s: %v\nwant %s", path, err, want)
		}
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); path == "/token" && !ok {
			t.Errorf("%s: the error of the parser is lost: %v", path, err)
		}
	}
}

// Ids in paths do not make a series each, for ever.
func TestMetricPathsHaveAnEnd(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	h := newTestClient(t, server.URL)
	const calls = maxMetricPaths + 50
	get := func(path string) {
		t.Helper()
		if err := h.Request(t.Context(), http.MethodGet, path, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	get("/users?page=1")
	for i := range calls {
		get(fmt.Sprintf("/users/%d?verbose=1", i))
	}
	get("/users?page=2") // has a label, and keeps it

	counts := map[string]float64{}
	families, err := prom.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	series := 0
	for _, family := range families {
		if name := family.GetName(); name != "http_client_handled_total" && name != "http_client_handling_seconds" {
			continue
		}
		for _, m := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["http_service"] != strings.TrimPrefix(server.URL, "http://") {
				continue
			}
			series++
			if m.GetCounter() != nil {
				counts[labels["http_path"]] += m.GetCounter().GetValue()
			}
		}
	}
	if len(counts) != maxMetricPaths+1 || series != 2*(maxMetricPaths+1) {
		t.Errorf("%d paths have %d values and %d series, want %d values", calls+1, len(counts), series, maxMetricPaths+1)
	}
	if counts["/users"] != 2 || counts["/users/0"] != 1 || counts[otherPaths] != calls-maxMetricPaths+1 {
		t.Errorf("/users %v, /users/0 %v, other %v", counts["/users"], counts["/users/0"], counts[otherPaths])
	}
}

// The name of a client span has no query: it can hold a token, and a backend
// groups by the name.
func TestSpanNameHasNoQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	spans := tracetest.NewSpanRecorder()
	h := newTestClient(t, server.URL+"?tracing=true")
	h.otelTracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
	if err := h.Request(t.Context(), http.MethodGet, "/users?access_token=s3cret", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, span := range spans.Ended() {
		names = append(names, span.Name())
	}
	if !slices.Contains(names, "/users") || strings.Contains(strings.Join(names, " "), "?") {
		t.Errorf("the spans are %q, want /users among them and no query", names)
	}
}
