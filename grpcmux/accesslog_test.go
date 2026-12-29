package grpcmux

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ti/common-go/log"
)

// The log of both ports says how long a call took, in milliseconds, whatever
// became of it. A stream took as long as it lived.
func TestLogSaysHowLongACallTook(t *testing.T) {
	const long = 30 * time.Millisecond
	check := func(t *testing.T, s *Server, a away) {
		t.Helper()
		lines := captureLogs(t)
		a.call(t, t.Context(), s)
		line := findLog(t, lines, a.action)
		if took, ok := line["duration"].(float64); !ok || took < 30 || took > 10_000 {
			t.Errorf("logged with the duration %v, want 30 or a little more", line["duration"])
		}
	}

	o := &outlasted{end: func(context.Context) error {
		time.Sleep(long)
		return nil
	}}
	s := outlastedServer(t, o, WithConnectWebSocket(WebSocketConfig{}))
	for _, a := range slices.Concat(awayOnGRPC, awayOnRPC, awayOnRoutes, []away{connectStream, webSocketStream}) {
		t.Run(a.name, func(t *testing.T) { check(t, s, a) })
	}

	s = newTestServer(t, WithNoAuthPrefixes("/plain/"), WithAuthFunc(func(ctx context.Context) (context.Context, error) {
		time.Sleep(long)
		return denyAll(ctx)
	}))
	s.Handle("/plain/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		time.Sleep(long)
		panic("boom")
	}))
	runTestServer(t, s)
	for name, path := range map[string]string{"a panic": "/plain/panic", "a refused call": testCheckPath} {
		t.Run(name, func(t *testing.T) { check(t, s, away{action: path, call: httpCall(http.MethodPost, path)}) })
	}
}

// What a call has started may log on with the logger of the call, while the call
// ends and after that. Its lines say whose they are, and nothing of how the call
// ended: that is on the line of the call.
func TestLogOfWhatACallHasStarted(t *testing.T) {
	const path = "/plain/start"
	lines := captureLogs(t)
	ended := make(chan struct{})
	s := newTestServer(t, WithNoAuthPrefixes("/plain/"))
	s.Handle(path, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		logger := log.Extract(r.Context())
		go func() {
			for {
				select {
				case <-ended:
					logger.Action("After").Info("done")
					return
				default:
					logger.Action("Beside").Info("at it")
				}
			}
		}()
	}))
	runTestServer(t, s)
	httpCall(http.MethodPost, path)(t, t.Context(), s)
	call := findLog(t, lines, path)
	findLog(t, lines, "Beside") // the call may be over before what it has started begins
	close(ended)

	if call["request_id"] == nil || call["duration"] == nil {
		t.Errorf("the line of the call has the request_id %v and the duration %v", call["request_id"], call["duration"])
	}
	for _, action := range []string{"Beside", "After"} {
		line := findLog(t, lines, action)
		if line["request_id"] != call["request_id"] {
			t.Errorf("%s: request_id %v, want %v", action, line["request_id"], call["request_id"])
		}
		if line["duration"] != nil || line["status"] != nil {
			t.Errorf("%s: duration %v, status %v, want neither", action, line["duration"], line["status"])
		}
	}
}

// writes is a codec for JSON that writes this in the place of every message.
type writes string

func (writes) Name() string { return connect.CodecNameJSON }

func (w writes) MarshalWrite(_ context.Context, dst io.Writer, _ any) error {
	_, err := io.WriteString(dst, string(w))
	return err
}

func (writes) UnmarshalRead(_ context.Context, src io.Reader, _ any) error {
	_, err := io.Copy(io.Discard, src)
	return err
}

// A parser quotes what it cannot read. The caller sees that. The log has where
// in the request it is, and none of what somebody wrote there.
func TestLogDoesNotQuoteTheRequest(t *testing.T) {
	const (
		theirs = "1234567890123" // a number, in a field for text; too large for an int32
		body   = `{"service":` + theirs + `}`
	)
	s := outlastedServer(t, &outlasted{end: func(context.Context) error { return nil }}, WithConnectWebSocket(WebSocketConfig{}))
	generated := newTestServer(t) // with a handler of connect-go
	generated.ConnectServer().Register(connect.Method{
		Spec: connect.Spec{Procedure: testCheckPath, StreamType: connect.StreamTypeUnary, Schema: methodDescriptor(testServiceName, "Check")},
		Handler: func(_ context.Context, _ connect.Spec, stream connect.ServerStream) error {
			if err := stream.Receive(&pbhealth.HealthCheckRequest{}); err != nil {
				return err
			}
			return stream.Send(serving)
		},
	})
	runTestServer(t, generated)

	sends := func(s *Server, method, path, body string) func(*testing.T) string {
		return func(t *testing.T) string {
			t.Helper()
			_, answer := restDo(t, s, method, path, body)
			return answer
		}
	}
	streams := func(path string, bidi bool, client *http.Client, opts ...connecthttp.Option) func(*testing.T) string {
		protocol := connectProtocolOver("a stream", client, append(opts, connecthttp.WithCodecs(writes(body)))...)
		return func(t *testing.T) string {
			t.Helper()
			_, err := protocol.open(t, s, t.Context(), path, bidi, &pbhealth.HealthCheckRequest{}).Recv()
			return fmt.Sprint(err)
		}
	}
	thing := func(method string) string { return "/" + restTestService + "/" + method }
	for _, tt := range []struct {
		name, action string
		call         func(*testing.T) string
		want         string
	}{
		{"Connect", testCheckPath, sends(s, http.MethodPost, testCheckPath, body), "unreadable (line 1:12)"},
		{
			"Connect GET", testCheckPath,
			sends(s, http.MethodGet, testCheckPath+"?encoding=json&message="+url.QueryEscape(body), ""), "unreadable (line 1:12)",
		},
		{"connect-go", testCheckPath, sends(generated, http.MethodPost, testCheckPath, body), "unmarshal message: unreadable (line 1:12)"},
		{"auto HTTP", thingActPath, sends(s, http.MethodPost, thingActPath, body), "unreadable (line 1:12)"},
		{"generated", "/generated/act", sends(s, http.MethodPost, "/generated/act", body), "unreadable (line 1:12)"},
		{"REST", thingActPath, sends(s, http.MethodPost, "/rt/v1/things/a:act", body), "unreadable (line 1:12)"},
		{"REST, a body for one field", thing("Rename"), sends(s, http.MethodPost, "/rt/v1/things", theirs), "unreadable (line 1:12)"},
		{
			"REST, in the path", thing("Count"), sends(s, http.MethodGet, "/rt/v1/counts/"+theirs, ""),
			"type mismatch, parameter: code, error: unreadable",
		},
		{"REST, in the query", thing("Count"), sends(s, http.MethodGet, "/rt/v1/counts?code="+theirs, ""), "unreadable"},
		{"Connect stream", thingWatchPath, streams(thingWatchPath, false, h2cClient), "unmarshal message: unreadable (line 1:12)"},
		{
			"gRPC-Web stream", thingWatchPath, streams(thingWatchPath, false, h2cClient, connecthttp.WithGRPCWeb()),
			"unmarshal message: unreadable (line 1:12)",
		},
		{
			"gRPC stream", thingWatchPath, streams(thingWatchPath, false, h2cClient, connecthttp.WithGRPC()),
			"unmarshal message: unreadable (line 1:12)",
		},
		{
			"WebSocket", streamChatPath, streams(streamChatPath, true, http.DefaultClient, connecthttp.WithWebSocket()),
			"protocol error: unmarshal message: unreadable (line 1:12)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := captureLogs(t)
			if answer := tt.call(t); !strings.Contains(answer, theirs) {
				t.Errorf("the caller is told %q, without what cannot be read", answer)
			}
			if got := findLog(t, lines, tt.action)["error"]; got != tt.want {
				t.Errorf("logged with the error %q, want %q", got, tt.want)
			}
			if all := fmt.Sprint(lines()); strings.Contains(all, theirs) {
				t.Errorf("the log has what the caller wrote: %s", all)
			}
		})
	}

	// What the service says of a request that it can read is its own.
	lines := captureLogs(t)
	sends(s, http.MethodPost, testCheckPath, `{"service":"invalid"}`)(t)
	if said, _ := findLog(t, lines, testCheckPath)["error"].(string); !strings.Contains(said, `service must not be "invalid"`) {
		t.Errorf("a request that is not valid is logged with the error %q", said)
	}
}

// With logBody the log of a gRPC server and of a client has the messages of a
// call, and what a field called password holds is not in it.
func TestLoggedBodiesHaveNoPassword(t *testing.T) {
	const path = "/" + namedServiceName + "/Named"
	s := newTestServer(t, WithConfig(&Config{LogBody: true}))
	s.RegisterService(&namedServiceDesc, &namedService{})
	runTestServer(t, s)
	lines := captureLogs(t)
	in := namedRequest("alice")
	in.Set(namedRequestDesc.Fields().ByName("password"), protoreflect.ValueOfString("secret"))
	cc := dialTest(t, s, "?log=true&logBody=true&metrics=false")
	if err := cc.Invoke(t.Context(), path, in, &pbhealth.HealthCheckResponse{}); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"server", "client"} {
		t.Run(side, func(t *testing.T) {
			line := findLog(t, func() []map[string]any {
				return slices.DeleteFunc(lines(), func(l map[string]any) bool { return l["protocol"] != "grpc/"+side+"/unary" })
			}, path)
			var got map[string]string
			text, _ := line["request"].(string)
			if err := json.Unmarshal([]byte(text), &got); err != nil || !maps.Equal(got, map[string]string{"name": "alice", "password": "*"}) {
				t.Errorf("the log has the request %q", text)
			}
		})
	}
}

// Of a stream the log has the last message of each direction, on both sides.
func TestLoggedBodiesOfAStream(t *testing.T) {
	s, _ := streamServer(t, WithConfig(&Config{LogBody: true}))
	lines := captureLogs(t)
	cc := dialTest(t, s, "?log=true&logBody=true&metrics=false")
	st, err := cc.NewStream(t.Context(), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, streamChatPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{"one", "two", "three"} {
		if err := st.SendMsg(&pbhealth.HealthCheckRequest{Service: service}); err != nil {
			t.Fatal(err)
		}
		if err := st.RecvMsg(&pbhealth.HealthCheckResponse{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if err := st.RecvMsg(&pbhealth.HealthCheckResponse{}); !errors.Is(err, io.EOF) {
		t.Fatalf("the stream ends with %v", err)
	}
	for _, side := range []string{"server", "client"} {
		t.Run(side, func(t *testing.T) {
			line := findLog(t, func() []map[string]any {
				return slices.DeleteFunc(lines(), func(l map[string]any) bool { return l["protocol"] != "grpc/"+side+"/bidi_stream" })
			}, streamChatPath)
			// protojson puts a space into some of its texts, on purpose.
			got := strings.ReplaceAll(fmt.Sprint(line["request"], line["response"]), " ", "")
			if want := `{"service":"three"}{"status":"SERVING"}`; got != want {
				t.Errorf("the log has %s, want %s", got, want)
			}
		})
	}
}

// Over REST, too, the line has one message of a stream, and none of a stream
// without one.
func TestLoggedBodiesOfARESTStream(t *testing.T) {
	s, _ := restServer(t, WithConfig(&Config{LogBody: true}))
	for service, want := range map[string]string{"two": `{"status":"SERVING"}`, "nothing": ""} {
		t.Run(service, func(t *testing.T) {
			text := captureLogText(t)
			restDo(t, s, http.MethodGet, "/rt/v1/things/"+service+":watch", "")
			for deadline := time.Now().Add(3 * time.Second); !strings.Contains(text(), restTestService) && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			var line struct {
				Response string `json:"response"`
			}
			if err := jsonv2.Unmarshal([]byte(text()), &line); err != nil { // refuses a name that comes twice
				t.Fatalf("%v: %s", err, text())
			}
			if got := strings.ReplaceAll(line.Response, " ", ""); got != want {
				t.Errorf("the log has the response %q, want %q", got, want)
			}
		})
	}
}

// Whoever sends a stream may wait for an answer before it goes on. The code of
// protoc-gen-grpc-gateway has each message when it arrives, with logBody too, and
// the line has what it has read.
func TestLoggedBodyIsReadAsItArrives(t *testing.T) {
	const path = "/generated/talk"
	s := newTestServer(t, WithConfig(&Config{LogBody: true}))
	gw := s.ServeMux()
	if err := gw.HandlePath(http.MethodPost, path, func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
		if _, err := runtime.AnnotateIncomingContext(r.Context(), gw, r, "/talk.v1.Talk/Talk"); err != nil {
			t.Error(err)
		}
		inbound, _ := runtime.MarshalerForRequest(gw, r)
		for dec := inbound.NewDecoder(r.Body); ; {
			var in pbhealth.HealthCheckRequest
			if err := dec.Decode(&in); err != nil {
				return
			}
			_, _ = fmt.Fprintln(w, in.GetService())
			_ = http.NewResponseController(w).Flush()
		}
	}); err != nil {
		t.Fatal(err)
	}
	runTestServer(t, s)
	lines := captureLogs(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body, says := io.Pipe()
	context.AfterFunc(ctx, func() { _ = says.CloseWithError(ctx.Err()) })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.opts.httpAddr+path, body)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.WriteString(says, `{"service":"one"}`) }()
	resp, err := h2cClient.Do(req)
	if err != nil {
		t.Fatalf("the first message has no answer: %v", err)
	}
	defer resp.Body.Close()
	answers := bufio.NewReader(resp.Body)
	for _, next := range []string{"one", "two", "three"} {
		if next != "one" {
			_, _ = io.WriteString(says, `{"service":"`+next+`"}`)
		}
		if got, err := answers.ReadString('\n'); got != next+"\n" {
			t.Fatalf("the answer to %s is %q, %v", next, got, err)
		}
	}
	_ = says.Close()
	if _, err := io.ReadAll(answers); err != nil {
		t.Fatal(err)
	}
	if got, want := findLog(t, lines, path)["request"], `{"service":"one"}{"service":"two"}{"service":"three"}`; got != want {
		t.Errorf("the log has the request %q, want %q", got, want)
	}
}
