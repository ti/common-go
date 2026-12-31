package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/ti/common-go/log"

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

// handledPaths returns the calls of the client of address for each http_path, and
// how many series the two metrics have for them.
func handledPaths(t *testing.T, address string) (counts map[string]float64, series int) {
	t.Helper()
	families, err := prom.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts = map[string]float64{}
	for _, family := range families {
		if name := family.GetName(); name != "http_client_handled_total" && name != "http_client_handling_seconds" {
			continue
		}
		for _, m := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["http_service"] != strings.TrimPrefix(address, "http://") {
				continue
			}
			series++
			counts[labels["http_path"]] += m.GetCounter().GetValue() // 0 for the histogram
		}
	}
	return counts, series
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

	counts, series := handledPaths(t, server.URL)
	if len(counts) != maxMetricPaths+1 || series != 2*(maxMetricPaths+1) {
		t.Errorf("%d paths have %d values and %d series, want %d values", calls+1, len(counts), series, maxMetricPaths+1)
	}
	if counts["/users"] != 2 || counts["/users/0"] != 1 || counts[otherPaths] != calls-maxMetricPaths+1 {
		t.Errorf("/users %v, /users/0 %v, other %v", counts["/users"], counts["/users/0"], counts[otherPaths])
	}
}

// The path of a request can be a whole address, with a password in it. The
// metrics have neither that nor the fragment, and one series for the address.
func TestMetricPathHasNoCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	h := newTestClient(t, server.URL)
	host := strings.TrimPrefix(server.URL, "http://")
	for _, path := range []string{
		"http://me:s3cret-1@" + host + "/t?token=s3cret#access_token=s3cret-1",
		"http://me:s3cret-2@" + host + "/t#access_token=s3cret-2",
		server.URL + "/t?token=s3cret",
		"/t#access_token=s3cret",
		"/t?token=s3cret",
		"/users/a:b@c/%7Eme/ü", // an ordinary path stays as it is written
	} {
		if err := h.Request(t.Context(), http.MethodGet, path, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]float64{
		"http://me:xxxxx@" + host + "/t": 2,
		server.URL + "/t":                1,
		"/t":                             2,
		"/users/a:b@c/%7Eme/ü":           1,
	}
	if counts, series := handledPaths(t, server.URL); !maps.Equal(counts, want) || series != 2*len(want) {
		t.Errorf("the metrics have %d series for the paths %v, want %v", series, counts, want)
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

// TestErrorHasNoQuery: a token endpoint that takes the client's secret in the
// query, or a signed link, that cannot be reached.
func TestErrorHasNoQuery(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", map[string]string{
			"/":         closed.URL + "/next?access_token=s3cret-value",
			"/fragment": closed.URL + "/next#access_token=s3cret-value",
			// net/http quotes a Location that it cannot parse in the cause of its error.
			"/bad":          "http://h/%zz?access_token=s3cret-value",
			"/bad-relative": "/%zz?access_token=s3cret-value",
			"/bad-quote":    `http://h/%zz?a="&access_token=s3cret-value`,
			"/bad-fragment": "http://h/%zz#access_token=s3cret-value",
			"/bad-password": "http://user:s3cret-value@h/%zz",
		}[r.URL.Path])
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	h, err := New(t.Context(), closed.URL)
	if err != nil {
		t.Fatal(err)
	}
	const query = "?client_secret=s3cret-value"
	for name, address := range map[string]string{
		"whole address":     closed.URL + "/token" + query,
		"path":              "/token" + query,
		"fragment":          closed.URL + "/token#access_token=s3cret-value",
		"redirect":          redirect.URL + "/",
		"redirect fragment": redirect.URL + "/fragment",
		"bad Location":      redirect.URL + "/bad",
		"relative Location": redirect.URL + "/bad-relative",
		"quote in Location": redirect.URL + "/bad-quote",
		"bad, fragment":     redirect.URL + "/bad-fragment",
		"bad, password":     redirect.URL + "/bad-password",
		"not an address":    closed.URL + "/%zz" + query,
		"password and port": "http://user:s3cret-value@host:port/" + query,
	} {
		_, errDownload := h.Download(t.Context(), address, io.Discard)
		for call, err := range map[string]error{
			"Request": h.Request(t.Context(), http.MethodGet, address, nil, nil, nil), "Download": errDownload,
		} {
			if err == nil || strings.Contains(err.Error(), "s3cret-value") {
				t.Errorf("%s, %s: %v", name, call, err)
			}
			if _, ok := errors.AsType[*url.Error](err); !ok {
				t.Errorf("%s, %s: %T is no *url.Error any more", name, call, err)
			}
		}
	}
	// The cause is still there for whoever asks what has happened.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = h.Request(ctx, http.MethodGet, "/token"+query, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled request: %v", err)
	}
}

// TestLogHasNoCredentials: the line of a request with log=true, for the calls
// that have a credential in the address.
func TestLogHasNoCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	h, err := New(t.Context(), server.URL+"?log=true")
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(server.URL, "http://")
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	for address, want := range map[string]string{
		server.URL + "/sns/jscode2session?appid=a&secret=s3cret-value&js_code=s3cret-value": "appid=a&secret=xxxxx&js_code=xxxxx",
		"/getuserinfo?access_token=s3cret-value&code=s3cret-value&country_code=86":          "country_code=86",
		"/object?X-Amz-Date=20261231&X-Amz-Signature=s3cret-value":                          "X-Amz-Date=20261231",
		"http://user:s3cret-value@" + host + "/path?a=1":                                    "/path",
		"http://user:s3cret-value@" + host + "/path":                                        "/path",
	} {
		out.Reset()
		if err = h.Request(t.Context(), http.MethodGet, address, nil, nil, nil); err != nil {
			t.Errorf("%s: %v", address, err)
		}
		line := strings.ReplaceAll(out.String(), `\u0026`, "&")
		if strings.Contains(line, "s3cret-value") || !strings.Contains(line, want) {
			t.Errorf("%s: %s; want it with %s", address, line, want)
		}
	}
}
