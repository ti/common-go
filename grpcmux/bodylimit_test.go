package grpcmux

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/grpc-ecosystem/grpc-gateway/v2/utilities"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func gzipped(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// bodyServer serves the test services in every way the HTTP port knows: the
// Connect bridge, REST, connect-go streams, and a plain route that reads its
// body and says how it went.
func bodyServer(t *testing.T, opts ...Option) *Server {
	t.Helper()
	s := newTestServer(t, append([]Option{WithREST()}, opts...)...)
	RegisterConnectService(s, &testServiceDesc, &testService{})
	s.RegisterService(&thingServiceDesc, &thingService{})
	RegisterConnectStreams(s, &streamServiceDesc, &streamService{})
	s.Handle("/plain/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = fmt.Fprint(w, len(b), err)
	}))
	runTestServer(t, s)
	return s
}

// sent is a request of the tests, and answer what came back.
type sent struct {
	path, contentType string
	method            string // POST unless it is set
	header            map[string]string
	body              io.Reader
}

type answer struct {
	status int
	header http.Header
	body   string
	err    error
}

func send(t testing.TB, client *http.Client, s *Server, in sent) answer {
	t.Helper()
	got := trySend(t.Context(), client, s, in)
	if got.err != nil {
		t.Fatalf("%s: %v", in.path, got.err)
	}
	return got
}

// trySend is send for a goroutine that is not the test's.
func trySend(ctx context.Context, client *http.Client, s *Server, in sent) (got answer) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, cmp.Or(in.method, http.MethodPost), "http://"+s.opts.httpAddr+in.path, in.body)
	if err != nil {
		return answer{err: err}
	}
	req.Header.Set("Content-Type", in.contentType)
	for k, v := range in.header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return answer{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return answer{status: resp.StatusCode, header: resp.Header, body: string(b), err: err}
}

// reason is the reason of the google.rpc.ErrorInfo in an error body, of the
// Connect protocol (details are serialized messages) or of REST (JSON).
func (a answer) reason() string {
	var body struct {
		Details []struct {
			Type   string `json:"type"`
			Value  string `json:"value"`
			Reason string `json:"reason"`
		} `json:"details"`
	}
	_ = json.Unmarshal([]byte(a.body), &body)
	for _, d := range body.Details {
		info := &errdetails.ErrorInfo{}
		if b, err := base64.RawStdEncoding.DecodeString(d.Value); d.Type == "google.rpc.ErrorInfo" && err == nil && proto.Unmarshal(b, info) == nil {
			return info.GetReason()
		}
		if d.Reason != "" {
			return d.Reason
		}
	}
	return ""
}

// chunked hides the length of a body, so the request does not say it.
func chunked(b []byte) io.Reader { return struct{ io.Reader }{bytes.NewReader(b)} }

func jsonOf(size int) []byte {
	const head, tail = `{"service":"`, `"}`
	return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
}

const restActPath = "/rt/v1/things/a:act"

// headersOnly sends the head of a request whose body never comes, and returns
// the status line the server answers with, or "" when it waits for the body.
func headersOnly(t *testing.T, s *Server, path string) string {
	t.Helper()
	return unfinished(t, s, http.MethodPost, path, nil)
}

// unfinished is headersOnly for a body of which the start comes. The head
// announces more than net/http reads and drops on its own before an answer.
func unfinished(t *testing.T, s *Server, method, path string, start []byte) string {
	t.Helper()
	const length = 1 << 20
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.opts.httpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	head := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", method, path, length)
	if _, err := conn.Write(append([]byte(head), start...)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(line)
}

// A call that is not signed in is answered before its body is read, whatever
// serves it.
func TestAuthenticationComesBeforeTheBody(t *testing.T) {
	s := bodyServer(t, WithNoAuthMethods(testMutatePath), WithAuthFunc(func(ctx context.Context) (context.Context, error) {
		return ctx, status.Error(codes.Unauthenticated, "who are you")
	}))
	for _, path := range []string{testCheckPath, restActPath, streamWatchPath, "/plain/x"} {
		if got := headersOnly(t, s, path); got != "HTTP/1.1 401 Unauthorized" {
			t.Errorf("%s: %q, want 401 without a body", path, got)
		}
	}
	if got := headersOnly(t, s, testMutatePath); got != "" {
		t.Errorf("exempt method: %q, want it to wait for the body", got)
	}
}

// Without configuration the limit is gRPC's own, 4 MiB, on every protocol,
// and one key brings a larger one back.
func TestDefaultBodyLimit(t *testing.T) {
	const limit = 4 << 20
	auto := newTestServer(t, WithAutoHTTP())
	auto.RegisterService(&testServiceDesc, &testService{})
	runTestServer(t, auto)
	s := bodyServer(t)
	raised := bodyServer(t, WithConfig(&Config{MaxRequestBodyBytes: 32 << 20}))

	message, err := proto.Marshal(&pbhealth.HealthCheckRequest{Service: strings.Repeat("a", limit)})
	if err != nil {
		t.Fatal(err)
	}
	const tooLarge = "request body larger than 4194304 bytes"
	for _, tt := range []struct {
		name     string
		s        *Server
		in       sent
		want     int
		wantBody string
	}{
		{"connect, at the limit", s, sent{path: testCheckPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit))}, 200, "SERVING"},
		{"connect", s, sent{path: testCheckPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit + 1))}, 429, tooLarge},
		{"connect, length not said", s, sent{path: testCheckPath, contentType: "application/json", body: chunked(jsonOf(limit + 1))}, 429, tooLarge},
		{"connect, protobuf", s, sent{path: testCheckPath, contentType: "application/proto", body: bytes.NewReader(message)}, 429, tooLarge},
		{"rest, at the limit", s, sent{path: restActPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit))}, 200, "SERVING"},
		{"rest", s, sent{path: restActPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit + 1))}, 429, tooLarge},
		{"auto-HTTP, at the limit", auto, sent{path: testCheckPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit))}, 200, "SERVING"},
		{"auto-HTTP", auto, sent{path: testCheckPath, contentType: "application/json", body: chunked(jsonOf(limit + 1))}, 429, tooLarge},
		{"raised", raised, sent{path: testCheckPath, contentType: "application/json", body: bytes.NewReader(jsonOf(limit + 1))}, 200, "SERVING"},
		{"no RPC, no rule", s, sent{path: "/plain/x", contentType: "text/plain", body: bytes.NewReader(jsonOf(limit + 1))}, 200, fmt.Sprint(limit + 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := send(t, http.DefaultClient, tt.s, tt.in)
			if got.status != tt.want || !strings.Contains(got.body, tt.wantBody) {
				t.Fatalf("%d %.300s, want %d with %q", got.status, got.body, tt.want, tt.wantBody)
			}
			if got.status == 429 && got.reason() != ReasonBodyTooLarge {
				t.Fatalf("%s: reason %q, want %q", got.body, got.reason(), ReasonBodyTooLarge)
			}
		})
	}
}

// A body that says it is too large is refused before it is sent.
func TestDeclaredBodyTooLarge(t *testing.T) {
	s := bodyServer(t, WithMaxRequestBodyBytes(1000))
	for _, path := range []string{testCheckPath, restActPath} {
		if got := headersOnly(t, s, path); got != "HTTP/1.1 429 Too Many Requests" {
			t.Errorf("%s: %q, want 429 without a body", path, got)
		}
	}
}

// A gzip body has the limit packed and unpacked.
func TestGzipBodyLimit(t *testing.T) {
	const limit = 100_000
	s := bodyServer(t, WithMaxRequestBodyBytes(limit))
	packed := map[string]string{"Content-Encoding": "gzip"}
	// Many gzip members that unpack to nothing: long, and empty.
	empty := bytes.Repeat(gzipped(t, nil), limit/len(gzipped(t, nil))+1)
	broken := gzipped(t, jsonOf(1000))
	broken[len(broken)-8]++ // the checksum
	for _, tt := range []struct {
		name string
		body []byte
		want int
		code string
	}{
		{"unpacks to the limit", gzipped(t, jsonOf(limit)), 200, "SERVING"},
		{"unpacks beyond the limit", gzipped(t, jsonOf(limit+1)), 429, "request body larger than 100000 bytes"},
		{"packed beyond the limit", empty, 429, "request body larger than 100000 bytes"},
		{"empty", nil, 200, "SERVING"},
		{"not gzip", []byte(`{"service":"x"}`), 400, "invalid gzip body"},
		{"cut off", gzipped(t, jsonOf(1000))[:30], 400, "invalid gzip body"},
		{"wrong checksum", broken, 400, "invalid gzip body"},
	} {
		for _, body := range []struct {
			name string
			r    io.Reader
		}{{"", bytes.NewReader(tt.body)}, {", length not said", chunked(tt.body)}} {
			t.Run(tt.name+body.name, func(t *testing.T) {
				got := send(t, http.DefaultClient, s, sent{path: testCheckPath, contentType: "application/json", header: packed, body: body.r})
				if got.status != tt.want || !strings.Contains(got.body, tt.code) {
					t.Fatalf("%d %.300s, want %d with %q", got.status, got.body, tt.want, tt.code)
				}
			})
		}
	}
	// The message of a GET is in the URL, and has the same limit unpacked.
	for size, want := range map[int]int{limit: 200, limit + 1: 429} {
		q := url.Values{
			"encoding": {"json"}, "compression": {"gzip"}, "base64": {"1"},
			"message": {base64.RawURLEncoding.EncodeToString(gzipped(t, jsonOf(size)))},
		}
		if got := httpGetStatus(t, "http://"+s.opts.httpAddr+testCheckPath+"?"+q.Encode()); got != want {
			t.Errorf("GET unpacking to %d bytes: %d, want %d", size, got, want)
		}
	}
}

// Rules and the limit for exempt methods, by whatever way a method is called.
func TestBodyLimitPerMethod(t *testing.T) {
	const base = 3000
	s := bodyServer(t,
		WithMaxRequestBodyBytes(base),
		WithAuthFunc(func(ctx context.Context) (context.Context, error) { return ctx, nil }),
		WithNoAuthMethods(testMutatePath, "/"+testServiceName+"/CheckAdmin"),
		WithNoAuthPrefixes("/rt/v1/shelves/"),
		WithConfig(&Config{BodyLimits: &BodyLimitConfig{
			NoAuthBytes: 1000,
			Rules: []BodyLimitRule{
				{Match: "/" + restTestService + "/*", Bytes: 2000},
				{Match: "/" + restTestService + "/Act", Bytes: 5000},
				{Match: "/" + testServiceName + "/CheckAdmin", Bytes: 4000}, // exempt, but named
				{Match: streamChatPath, Bytes: 1500},
				{Match: "/plain/limited", Bytes: 500},
			},
		}}))
	const plain = "application/json"
	for _, tt := range []struct {
		name, path, contentType string
		limit                   int
		tooLarge                int
	}{
		{"no rule", testCheckPath, plain, base, 429},
		{"exempt from authentication", testMutatePath, plain, 1000, 429},
		{"a rule wins over the exemption", "/" + testServiceName + "/CheckAdmin", plain, 4000, 429},
		{"rest, its own rule", restActPath, plain, 5000, 429},
		{"a route that is no RPC", "/plain/limited", plain, 500, 413},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for size, want := range map[int]int{tt.limit: 200, tt.limit + 1: tt.tooLarge} {
				got := send(t, http.DefaultClient, s, sent{path: tt.path, contentType: tt.contentType, body: bytes.NewReader(jsonOf(size))})
				if got.status != want {
					t.Errorf("%d bytes: %d %.200s, want %d", size, got.status, got.body, want)
				}
			}
		})
	}
	// The whole service has a rule; the body of this route is one field.
	for size, want := range map[int]int{2000: 200, 2001: 429} {
		body := `"` + strings.Repeat("a", size-2) + `"`
		if got := send(t, http.DefaultClient, s, sent{path: "/rt/v1/things", contentType: plain, body: strings.NewReader(body)}); got.status != want {
			t.Errorf("rest, rule of the service, %d bytes: %d %.200s, want %d", size, got.status, got.body, want)
		}
	}
	// connect-go: the limit is for each message, not for the stream.
	chat := func(sizes ...int) error {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var body bytes.Buffer
		for _, size := range sizes {
			writeEnvelope(&body, 0, jsonOf(size))
		}
		_, err := streamCall(ctx, s, streamChatPath, "application/connect+json", &body)
		return err
	}
	if err := chat(1500, 1500, 1500); err != nil {
		t.Errorf("three messages at the limit: %v", err)
	}
	if err := chat(1500, 1501); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("a message beyond the limit: %v, want RESOURCE_EXHAUSTED", err)
	}
}

// One rule can be for everything, and the others are exceptions of it.
func TestBodyLimitForEverything(t *testing.T) {
	s := bodyServer(t,
		WithMaxRequestBodyBytes(1000),
		WithNoAuthMethods(testMutatePath),
		WithBodyLimits(BodyLimitConfig{
			NoAuthBytes: 200,
			Rules:       []BodyLimitRule{{Match: "/*"}, {Match: "/plain/small", Bytes: 100}, {Match: testCheckPath, Bytes: 2000}},
		}))
	for _, tt := range []struct {
		path            string
		limit, tooLarge int
	}{
		{restActPath, 1000, 429},
		{testMutatePath, 1000, 429}, // a rule wins over noAuthBytes, this one too
		{testCheckPath, 2000, 429},
		{"/plain/x", 1000, 413},
		{"/plain/small", 100, 413},
	} {
		for size, want := range map[int]int{tt.limit: 200, tt.limit + 1: tt.tooLarge} {
			got := send(t, http.DefaultClient, s, sent{path: tt.path, contentType: "application/json", body: bytes.NewReader(jsonOf(size))})
			wantAnswer(t, fmt.Sprintf("%s, %d bytes", tt.path, size), got, want)
		}
	}
}

// generatedRoute puts a handler on the gateway mux that does with a request what
// the code of protoc-gen-grpc-gateway does: it annotates the context, then it
// decodes the body, message for message when the method takes a stream. A PATCH
// with a field mask reads the whole body before that. The answer is the number
// of messages.
func generatedRoute(t *testing.T, s *Server, httpMethod, path, fullMethod string) {
	t.Helper()
	gw := s.ServeMux()
	err := gw.HandlePath(httpMethod, path, func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
		inbound, outbound := runtime.MarshalerForRequest(gw, r)
		ctx, err := runtime.AnnotateIncomingContext(r.Context(), gw, r, fullMethod, runtime.WithHTTPPathPattern(path))
		if err != nil {
			runtime.HTTPError(r.Context(), gw, outbound, w, r, err)
			return
		}
		var body io.Reader = r.Body
		if httpMethod == http.MethodPatch {
			newReader, err := utilities.IOReaderFactory(r.Body)
			if err != nil {
				runtime.HTTPError(ctx, gw, outbound, w, r, status.Errorf(codes.InvalidArgument, "%v", err))
				return
			}
			body = newReader()
		}
		messages := 0
		for dec := inbound.NewDecoder(body); ; messages++ {
			err := dec.Decode(&pbhealth.HealthCheckRequest{})
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				runtime.HTTPError(ctx, gw, outbound, w, r, status.Errorf(codes.InvalidArgument, "%v", err))
				return
			}
		}
		_, _ = fmt.Fprintf(w, "%d messages", messages)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A handler of generated gateway code has the limit of its method, whichever
// way it reads the body. One that is written by hand has none, as before.
func TestGeneratedRouteLimit(t *testing.T) {
	const limit, open, ruled = 2000, 1000, 5000
	const act, plain, upload = "/" + restTestService + "/Act", "/" + restTestService + "/Plain", "/" + restTestService + "/Upload"
	serve := func(opts ...Option) *Server {
		s := newTestServer(t, append([]Option{
			WithNoAuthPrefixes("/gen/open"), WithAuthFunc(func(ctx context.Context) (context.Context, error) { return ctx, nil }),
		}, opts...)...)
		generatedRoute(t, s, http.MethodPost, "/gen/things", plain)
		generatedRoute(t, s, http.MethodPatch, "/gen/things", plain)
		generatedRoute(t, s, http.MethodPost, "/gen/things:act", act)
		generatedRoute(t, s, http.MethodPost, "/gen/files/{name}", plain)
		generatedRoute(t, s, http.MethodPost, "/gen/open", plain)
		generatedRoute(t, s, http.MethodPost, "/gen/upload", upload)
		whole := func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
			b, err := io.ReadAll(r.Body)
			_, _ = fmt.Fprintf(w, "%d bytes, %v", len(b), err)
		}
		s.HandleFunc(http.MethodPost, "/hand", whole)
		if err := s.ServeMux().HandlePath(http.MethodPost, "/hand/gateway", whole); err != nil {
			t.Fatal(err)
		}
		runTestServer(t, s)
		return s
	}
	rules := BodyLimitConfig{NoAuthBytes: open, Rules: []BodyLimitRule{{Match: act, Bytes: ruled}, {Match: "/gen/files/*", Bytes: ruled}}}
	room := BodyRoom{Bytes: ruled, PerCaller: ruled}
	counted := rules
	counted.InFlight = &InFlightBodies{FreeBytes: open, Receiving: room, Handling: &room}
	call := func(s *Server, method, path string, body io.Reader) answer {
		t.Helper()
		return send(t, http.DefaultClient, s, sent{method: method, path: path, contentType: "application/json", body: body})
	}

	usual := serve()
	raised := serve(WithConfig(&Config{MaxRequestBodyBytes: 8 << 20}))
	for name, tt := range map[string]struct {
		s    *Server
		size int
		want int
	}{
		"at the default limit": {usual, 4 << 20, 200},
		"beyond it":            {usual, 4<<20 + 1, 400},
		"raised for all":       {raised, 4<<20 + 1, 200},
		"beyond what is":       {raised, 8<<20 + 1, 400},
	} {
		wantAnswer(t, name, call(tt.s, http.MethodPost, "/gen/things", bytes.NewReader(jsonOf(tt.size))), tt.want)
	}

	for name, cfg := range map[string]BodyLimitConfig{"not counted": rules, "counted": counted} {
		t.Run(name, func(t *testing.T) {
			s := serve(WithMaxRequestBodyBytes(limit), WithBodyLimits(cfg))
			for _, tt := range []struct {
				name, method, path string
				limit              int
			}{
				{"the limit of all", http.MethodPost, "/gen/things", limit},
				{"read whole for a field mask", http.MethodPatch, "/gen/things", limit},
				{"a rule for the method", http.MethodPost, "/gen/things:act", ruled},
				{"a rule for the path", http.MethodPost, "/gen/files/a", ruled},
				{"exempt from authentication", http.MethodPost, "/gen/open", open},
			} {
				for size, want := range map[int]int{tt.limit: 200, tt.limit + 1: 400} {
					wantAnswer(t, fmt.Sprintf("%s, %d bytes", tt.name, size), call(s, tt.method, tt.path, bytes.NewReader(jsonOf(size))), want)
				}
				// The answer comes when the limit is passed, not when the whole
				// body is there.
				start := jsonOf(2 * tt.limit)[:tt.limit+1]
				if got := unfinished(t, s, tt.method, tt.path, start); got != "HTTP/1.1 400 Bad Request" {
					t.Errorf("%s, %d bytes of a longer body: %q, want 400", tt.name, len(start), got)
				}
			}

			five := bytes.Repeat(append(jsonOf(limit), '\n'), 5)
			if got := call(s, http.MethodPost, "/gen/upload", bytes.NewReader(five)); got.status != 200 || got.body != "5 messages" {
				t.Errorf("a client stream: %d %s, want its 5 messages", got.status, got.body)
			}
			for _, path := range []string{"/hand", "/hand/gateway"} {
				if got := call(s, http.MethodPost, path, bytes.NewReader(jsonOf(5*ruled))); got.body != "25000 bytes, <nil>" {
					t.Errorf("%s: %d %s, want the whole body", path, got.status, got.body)
				}
			}
		})
	}
}

// The gateway mux reads a form itself to find the parameters of a route for
// GET, or the method the request overrides. That has the limit of the path; a
// handler that takes forms gets the body as it came.
func TestFormLimit(t *testing.T) {
	const limit, open = 2000, 1000
	room := BodyRoom{Bytes: limit, PerCaller: limit}
	for name, flight := range map[string]*InFlightBodies{
		"not counted": nil,
		"counted":     {FreeBytes: 100, Receiving: room, Handling: &room},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, WithMaxRequestBodyBytes(limit),
				WithBodyLimits(BodyLimitConfig{NoAuthBytes: open, InFlight: flight}))
			s.HandleFunc(http.MethodGet, "/search", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
				_, _ = fmt.Fprintf(w, "%d bytes of q", len(r.FormValue("q")))
			})
			whole := func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				_, _ = fmt.Fprintf(w, "%d bytes, %v", len(b), err)
			}
			s.HandleFunc(http.MethodPost, "/hook", func(w http.ResponseWriter, r *http.Request, _ map[string]string) { whole(w, r) })
			s.Handle("/own", http.HandlerFunc(whole))
			runTestServer(t, s)

			for _, tt := range []struct {
				name, path string
				size       int
				override   string
				want       int
				wantBody   string
			}{
				{"route for GET, at the limit", "/search", limit, "", 200, "1998 bytes of q"},
				{"route for GET", "/search", limit + 1, "", 400, "request body"},
				{"open to everybody, at the limit", "/healthz", open, "", 200, "SERVING"},
				{"open to everybody", "/healthz", open + 1, "", 400, "request body"},
				{"no route, and another method", "/nowhere", limit + 1, "PURGE", 400, "request body"},
				{"route for POST", "/hook", 5 * limit, "", 200, "10000 bytes, <nil>"},
				{"a handler of its own", "/own", 5 * limit, "", 200, "10000 bytes, <nil>"},
			} {
				form := "q=" + strings.Repeat("a", tt.size-2)
				for length, body := range map[string]io.Reader{"": strings.NewReader(form), ", length not said": chunked([]byte(form))} {
					in := sent{path: tt.path, contentType: "application/x-www-form-urlencoded; charset=utf-8", body: body}
					if tt.override != "" {
						in.header = map[string]string{"X-HTTP-Method-Override": tt.override}
					}
					got := send(t, http.DefaultClient, s, in)
					if got.status != tt.want || !strings.Contains(got.body, tt.wantBody) {
						t.Errorf("%s%s: %d %s, want %d with %q", tt.name, length, got.status, got.body, tt.want, tt.wantBody)
					}
				}
			}
		})
	}
}

// Where bodies are counted, a method open to everybody takes no place, unless
// it is said that it may.
func TestOpenMethodsTakeNoPlace(t *testing.T) {
	room := func(free int64) *InFlightBodies {
		return &InFlightBodies{FreeBytes: free, Receiving: BodyRoom{Bytes: 4000}}
	}
	for name, tt := range map[string]struct {
		cfg  BodyLimitConfig
		want int64
	}{
		"not counted":             {BodyLimitConfig{}, 1000},
		"not counted, but said":   {BodyLimitConfig{NoAuthBytes: 800}, 800},
		"counted":                 {BodyLimitConfig{InFlight: room(500)}, 500},
		"counted, and said":       {BodyLimitConfig{NoAuthBytes: 800, InFlight: room(500)}, 800},
		"nothing is large enough": {BodyLimitConfig{InFlight: room(5000)}, 1000},
	} {
		l, err := newBodyLimits(evaluateOptions([]Option{
			WithMaxRequestBodyBytes(1000), WithNoAuthMethods("/a.B/Open"), WithBodyLimits(tt.cfg),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := l.of("/a.B/Open", "/v1/open").Bytes; got != tt.want {
			t.Errorf("%s: a method open to everybody takes %d bytes, want %d", name, got, tt.want)
		}
		if got := l.of("/a.B/Get", "/v1/get").Bytes; got != 1000 {
			t.Errorf("%s: the others take %d bytes", name, got)
		}
	}
}

func TestBodyLimitConfigErrors(t *testing.T) {
	for want, cfg := range map[string]BodyLimitConfig{
		"noAuthBytes: -1 is negative":                        {NoAuthBytes: -1},
		"rules[0]: -5 bytes is negative":                     {Rules: []BodyLimitRule{{Match: "/a.B/C", Bytes: -5}}},
		"rules[1]: no match":                                 {Rules: []BodyLimitRule{{Match: "/a.B/C", Bytes: 5}, {Bytes: 5}}},
		`rules[0]: match "/a.B*": "*" must follow a "/"`:     {Rules: []BodyLimitRule{{Match: "/a.B*", Bytes: 5}}},
		"inFlight.receiving: 0 bytes and 0 for one":          {InFlight: &InFlightBodies{}},
		"inFlight.handling: 5 bytes and 6 for one":           {InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5}, Handling: &BodyRoom{Bytes: 5, PerCaller: 6}}},
		"inFlight.uploads: -5 bytes":                         {InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5}, Uploads: &BodyRoom{Bytes: -5}}},
		"inFlight.freeBytes: -1 is negative":                 {InFlight: &InFlightBodies{FreeBytes: -1, Receiving: BodyRoom{Bytes: 5}}},
		`inFlight.wait: timeout "soon" is not a duration`:    {InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5}, Wait: "soon"}},
		`inFlight.receiveTimeout: timeout "-1s" is not a du`: {InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5}, ReceiveTimeout: "-1s"}},
		"a body of 1000000 bytes never fits: inFlight.receiving has 999999 bytes for one caller": {
			InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5_000_000, PerCaller: 999_999}},
		},
		"a body of 1000000 bytes never fits: inFlight.handling has 500000 bytes for one caller": {
			InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5_000_000}, Handling: &BodyRoom{Bytes: 2_000_000}},
		},
		"a body of 2000000 bytes never fits: inFlight.uploads has 1000000 bytes for one caller": {
			Rules:    []BodyLimitRule{{Match: "/a.B/C", Bytes: 2_000_000, Upload: true}},
			InFlight: &InFlightBodies{Receiving: BodyRoom{Bytes: 5_000_000}, Uploads: &BodyRoom{Bytes: 4_000_000}},
		},
	} {
		o := evaluateOptions([]Option{WithMaxRequestBodyBytes(1_000_000), WithBodyLimits(cfg)})
		if _, err := newBodyLimits(o); err == nil || !strings.HasPrefix(err.Error(), "bodyLimits") || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want an error with %q", cfg, err, want)
		}
	}
	// What is not counted needs no place, and an upload none among the calls.
	for _, cfg := range []BodyLimitConfig{
		{InFlight: &InFlightBodies{FreeBytes: 1_000_000, Receiving: BodyRoom{Bytes: 4}}},
		{
			Rules: []BodyLimitRule{{Match: "/a.B/C", Bytes: 2_000_000, Upload: true}},
			InFlight: &InFlightBodies{
				Receiving: BodyRoom{Bytes: 4_000_000}, Handling: &BodyRoom{Bytes: 4_000_000}, Uploads: &BodyRoom{Bytes: 8_000_000},
			},
		},
	} {
		o := evaluateOptions([]Option{WithMaxRequestBodyBytes(1_000_000), WithBodyLimits(cfg)})
		if _, err := newBodyLimits(o); err != nil {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
}

// An error of a middleware's body says itself what it means, and one of the
// connection is the caller's.
func TestBodyStatus(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code codes.Code
		msg  string
	}{
		{fmt.Errorf("read: %w", &http.MaxBytesError{Limit: 7}), codes.ResourceExhausted, "request body larger than 7 bytes"},
		{status.Error(codes.Unavailable, "later"), codes.Unavailable, "later"},
		{connect.NewError(connect.CodeUnavailable, "later"), codes.Unavailable, "later"},
		{io.ErrUnexpectedEOF, codes.InvalidArgument, "failed to read request body: unexpected EOF"},
	} {
		if st := bodyStatus(tt.err); st.Code() != tt.code || st.Message() != tt.msg {
			t.Errorf("%v: %v %q, want %v %q", tt.err, st.Code(), st.Message(), tt.code, tt.msg)
		}
	}
}
