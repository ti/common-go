package grpcmux

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// restProtocol is a server stream as newline-delimited JSON. Its path is the
// one of Watch of the thing service.
var restProtocol = streamProtocol{name: "rest", open: func(t *testing.T, s *Server, ctx context.Context, _ string, _ bool, first *pbhealth.HealthCheckRequest) testStream {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.opts.httpAddr+"/rt/v1/things/"+first.GetService()+":watch", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rest: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return restTestStream{bufio.NewReader(resp.Body)}
}}

type restTestStream struct{ body *bufio.Reader }

func (r restTestStream) Recv() (*pbhealth.HealthCheckResponse, error) {
	text, err := r.body.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var line struct{ Result, Error json.RawMessage }
	if err := json.Unmarshal(text, &line); err != nil {
		return nil, err
	}
	if line.Error != nil {
		end := &spb.Status{}
		if err := protojson.Unmarshal(line.Error, end); err != nil {
			return nil, err
		}
		return nil, status.ErrorProto(end)
	}
	msg := &pbhealth.HealthCheckResponse{}
	return msg, protojson.Unmarshal(line.Result, msg)
}

func (restTestStream) Header(string) string  { return "" }
func (restTestStream) Trailer(string) string { return "" }

// streamReason is the reason of the google.rpc.ErrorInfo a stream ended with.
func streamReason(err error) string {
	for _, d := range status.Convert(connectToStatus(err)).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetDomain() == StreamLimitDomain {
			return info.GetReason()
		}
	}
	return ""
}

// A streamKind is one of the ways to have a stream: a server stream or a
// bidirectional one, over a protocol that has it.
type streamKind struct {
	streamProtocol
	path string
	bidi bool
}

func streamKinds() []streamKind {
	var kinds []streamKind
	for _, p := range append(slices.Clone(streamProtocols), restProtocol) {
		p.name += "-watch"
		kinds = append(kinds, streamKind{p, thingWatchPath, false})
	}
	for _, p := range bidiProtocols() {
		p.name += "-chat"
		kinds = append(kinds, streamKind{p, streamChatPath, true})
	}
	return kinds
}

// start opens a stream whose handler does mode, and returns its name.
func (k streamKind) start(t *testing.T, s *Server, mode string) (string, testStream) {
	t.Helper()
	name := mode + "." + k.name
	return name, k.open(t, s, t.Context(), k.path, k.bidi, &pbhealth.HealthCheckRequest{Service: name})
}

// limitedStreams is the handler of the streams of every kind. The mode, up to
// the dot in the "service" of the first request, says what it does after a
// first message:
//
//	wait    → waits until its context ends, and takes its time then
//	receive → waits for the next request
//	send    → sends every few milliseconds, and never looks at its context
//	flood   → sends as fast as its client reads, and never looks at its context
//	brief   → sends for 40 to 60ms and succeeds
//	large   → sends 24 MiB and succeeds
type limitedStreams struct {
	running atomic.Int32

	mu    sync.Mutex
	ended map[string]handlerEnd // by the name of the stream
}

// cleanup is what the handler of a "wait" stream needs after its end.
const cleanup = time.Second

// handlerEnd is how the handler of a stream saw it end.
type handlerEnd struct {
	cause, err error
	waited     time.Duration // its last call
}

// largeMessage is not compressible, and is one of no known field to a client
// that expects a HealthCheckResponse.
var largeMessage = func() *wrapperspb.StringValue {
	b := make([]byte, 96<<10)
	for i := range b {
		b[i] = byte(rand.Uint32())
	}
	return wrapperspb.String(base64.StdEncoding.EncodeToString(b))
}()

func (l *limitedStreams) serve(ss grpc.ServerStream) error {
	in := &pbhealth.HealthCheckRequest{}
	if err := ss.RecvMsg(in); err != nil {
		return err
	}
	l.running.Add(1)
	defer l.running.Add(-1)
	if err := ss.SendMsg(serving); err != nil {
		return err
	}
	mode, _, _ := strings.Cut(in.GetService(), ".")
	var call func() error
	switch mode {
	case "wait":
		call = func() error {
			<-ss.Context().Done()
			time.Sleep(cleanup)
			return ss.Context().Err()
		}
	case "receive":
		call = func() error { return ss.RecvMsg(in) }
	case "send":
		call = func() error {
			time.Sleep(5 * time.Millisecond)
			return ss.SendMsg(serving)
		}
	case "flood":
		call = func() error { return ss.SendMsg(largeMessage) }
	case "brief":
		enough := time.Now().Add(40*time.Millisecond + rand.N(20*time.Millisecond))
		call = func() error {
			if time.Now().After(enough) {
				return io.EOF
			}
			return ss.SendMsg(serving)
		}
	case "large":
		left := 24 << 20 / len(largeMessage.GetValue())
		call = func() error {
			if left--; left < 0 {
				return io.EOF
			}
			return ss.SendMsg(largeMessage)
		}
	}
	for {
		start := time.Now()
		err := call()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.ended == nil {
				l.ended = map[string]handlerEnd{}
			}
			l.ended[in.GetService()] = handlerEnd{context.Cause(ss.Context()), err, time.Since(start)}
			return err
		}
	}
}

func (l *limitedStreams) end(name string) (end handlerEnd, ended bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	end, ended = l.ended[name]
	return end, ended
}

// streamsOf has streams of every kind.
func streamsOf(t *testing.T, opts ...Option) (*Server, *limitedStreams) {
	t.Helper()
	s := newTestServer(t, append([]Option{WithREST(), WithConnectWebSocket(WebSocketConfig{}), WithMetricsAddr(freeAddr(t))}, opts...)...)
	svc := &limitedStreams{}
	handler := func(_ any, ss grpc.ServerStream) error { return svc.serve(ss) }
	for _, desc := range []*grpc.ServiceDesc{
		{ServiceName: restTestService, Streams: []grpc.StreamDesc{{StreamName: "Watch", ServerStreams: true, Handler: handler}}},
		{ServiceName: streamServiceName, Streams: []grpc.StreamDesc{{StreamName: "Chat", ServerStreams: true, ClientStreams: true, Handler: handler}}},
	} {
		s.RegisterService(desc, nil)
		RegisterConnectStreams(s, desc, nil)
	}
	runTestServer(t, s)
	return s, svc
}

// handledStreams counts the ended streams of a streamsOf, by code.
func handledStreams(t *testing.T) map[string]float64 {
	t.Helper()
	n := handled(t, restTestService, "Watch")
	for code, more := range handled(t, streamServiceName, "Chat") {
		n[code] += more
	}
	return n
}

// countedAs checks how the streams have been counted since before that did not
// end with OK.
func countedAs(t *testing.T, before map[string]float64, code string, n int) {
	t.Helper()
	var got map[string]float64
	if !eventually(func() bool {
		got = handledStreams(t)
		for code := range before {
			got[code] -= before[code]
		}
		maps.DeleteFunc(got, func(code string, n float64) bool { return n == 0 || code == "OK" })
		return maps.Equal(got, map[string]float64{code: float64(n)})
	}) {
		t.Errorf("counted as %v, want %d as %s", got, n, code)
	}
}

// A stream that is as old as it may get ends, on every protocol and whatever
// its handler waits for, with a proper end of stream that says why; also when
// the handler takes longer to return than a message may wait. The health watch
// goes on.
func TestStreamMaxAge(t *testing.T) {
	const maxAge = 400 * time.Millisecond
	s, svc := streamsOf(t, WithStreamLimits(StreamLimitConfig{MaxAge: maxAge.String(), SendTimeout: (cleanup / 2).String()}))
	health, err := pbhealth.NewHealthClient(dial(t, s.opts.grpcAddr)).Watch(t.Context(), &pbhealth.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	mustRecv(t, "health", healthTestStream{health})
	healthEnd := readToEnd(healthTestStream{health})

	type open struct {
		start time.Time
		end   <-chan streamEnd
	}
	before, streams := handledStreams(t), map[string]open{}
	for _, k := range streamKinds() {
		for _, mode := range []string{"wait", "receive", "send"} {
			if mode == "receive" && !k.bidi {
				continue
			}
			start := time.Now()
			name, st := k.start(t, s, mode)
			mustRecv(t, name, st)
			streams[name] = open{start, readToEnd(st)}
		}
	}
	for name, st := range streams {
		end := waitEnd(t, name, st.end)
		if streamCode(end.err) != "Aborted" || streamReason(end.err) != ReasonStreamExpired {
			t.Errorf("%s: ended with %v, want ABORTED %s", name, end.err, ReasonStreamExpired)
		}
		if age := end.at.Sub(st.start); age < maxAge-20*time.Millisecond || age > maxAge+cleanup+2*time.Second {
			t.Errorf("%s: ended after %s, want %s", name, age, maxAge)
		}
		if end, _ := svc.end(name); !errors.Is(end.cause, ErrStreamExpired) {
			t.Errorf("%s: the cause in the handler is %v, want ErrStreamExpired", name, end.cause)
		}
	}
	if n := svc.running.Load(); n != 0 {
		t.Errorf("%d handlers still running", n)
	}
	countedAs(t, before, "Aborted", len(streams))
	select {
	case end := <-healthEnd:
		t.Errorf("the health watch ended with %v", end.err)
	default:
	}
}

type healthTestStream struct {
	grpc.ServerStreamingClient[pbhealth.HealthCheckResponse]
}

func (healthTestStream) Header(string) string  { return "" }
func (healthTestStream) Trailer(string) string { return "" }

// A client that keeps its stream and does not read it holds the handler no
// longer than one message may wait. One that reads slowly has all the time it
// needs, also on the connection of the other.
func TestStreamSendTimeout(t *testing.T) {
	const sendTimeout = 600 * time.Millisecond
	s, svc := streamsOf(t, WithStreamLimits(StreamLimitConfig{SendTimeout: sendTimeout.String()}))
	before, stalled := handledStreams(t), map[string]testStream{}
	slow := map[string]<-chan streamEnd{}
	for _, k := range streamKinds() {
		name, st := k.start(t, s, "flood")
		stalled[name] = st
	}
	for _, k := range streamKinds() {
		if k.name == restProtocol.name+"-watch" || strings.HasPrefix(k.name, "connect-json") {
			continue // the large message is no JSON of what the client expects
		}
		name, st := k.start(t, s, "large")
		slow[name] = readToEnd(slowTestStream{st})
	}
	for name := range stalled {
		var end handlerEnd
		if !eventually(func() (ended bool) { end, ended = svc.end(name); return ended }) {
			t.Fatalf("%s: the handler still waits for its client", name)
		}
		if !errors.Is(end.cause, ErrStreamStalled) || streamReason(end.err) != ReasonStreamStalled {
			t.Errorf("%s: the handler ended with %v (%v), want ErrStreamStalled", name, end.err, end.cause)
		}
		if end.waited < sendTimeout-20*time.Millisecond || end.waited > sendTimeout+2*time.Second {
			t.Errorf("%s: a message waited %s, want %s", name, end.waited, sendTimeout)
		}
	}
	countedAs(t, before, "Aborted", len(stalled))
	for name, ch := range slow {
		start := time.Now()
		if end := waitEnd(t, name, ch); !errors.Is(end.err, io.EOF) {
			t.Errorf("%s: ended with %v after %s, want OK", name, end.err, end.at.Sub(start))
		}
	}
	// Who reads on finds that the stream is not complete.
	for name, st := range stalled {
		end := waitEnd(t, name, readToEnd(st))
		if streamCode(end.err) == "OK" {
			t.Errorf("%s: ended with OK", name)
		}
		if strings.HasPrefix(name, "flood.grpc-watch") && streamReason(end.err) != ReasonStreamStalled {
			t.Errorf("%s: ended with %v, want ABORTED %s", name, end.err, ReasonStreamStalled)
		}
	}
}

// slowTestStream is read slowly.
type slowTestStream struct{ testStream }

func (s slowTestStream) Recv() (*pbhealth.HealthCheckResponse, error) {
	time.Sleep(10 * time.Millisecond)
	return s.testStream.Recv()
}

// Without a send timeout, a client that does not read holds the handler until
// the stream expires, and a moment more on the HTTP port.
func TestStalledStreamExpires(t *testing.T) {
	const maxAge = 300 * time.Millisecond
	s, svc := streamsOf(t, WithStreamLimits(StreamLimitConfig{MaxAge: maxAge.String()}))
	var names []string
	for _, k := range streamKinds() {
		name, _ := k.start(t, s, "flood")
		names = append(names, name)
	}
	time.Sleep(maxAge + lastWords + time.Second)
	for _, name := range names {
		if end, ended := svc.end(name); !ended || !errors.Is(end.cause, ErrStreamExpired) {
			t.Errorf("%s: the handler ended (%t) with %v, want ErrStreamExpired", name, ended, end.cause)
		}
	}
}

// A stream may end by itself at the moment it comes to its limit, and its
// connection serves the next ones.
func TestStreamsEndAtTheirMaxAge(t *testing.T) {
	const sendTimeout = time.Second
	s, svc := streamsOf(t, WithDrainStreams(0), WithStreamLimits(StreamLimitConfig{MaxAge: "50ms", SendTimeout: sendTimeout.String()}))
	for range 2 {
		ends := map[string]<-chan streamEnd{}
		for _, k := range streamKinds() {
			for i := range 10 {
				name, st := k.start(t, s, "brief")
				ends[name+strings.Repeat("+", i)] = readToEnd(st)
			}
		}
		for name, ch := range ends {
			end := waitEnd(t, name, ch)
			if code := streamCode(end.err); code != "OK" && (code != "Aborted" || streamReason(end.err) != ReasonStreamExpired) {
				t.Errorf("%s: ended with %v, want OK or ABORTED", name, end.err)
			}
		}
		time.Sleep(sendTimeout)
	}
	if n := svc.running.Load(); n != 0 {
		t.Errorf("%d handlers still running", n)
	}
}

// A client that does not read does not hold the shutdown of the HTTP port. On
// the gRPC port it does: the end of the stream waits behind what is not read.
func TestStalledStreamsAtShutdown(t *testing.T) {
	t.Setenv("PRE_STOP", "")
	const sendTimeout = 500 * time.Millisecond
	s, svc := streamsOf(t, WithDrainStreams(0), WithConfig(&Config{StreamLimits: &StreamLimitConfig{SendTimeout: sendTimeout.String()}}))
	var names []string
	for _, k := range streamKinds() {
		if k.name != "grpc-watch" && k.name != "grpc-chat" {
			name, _ := k.start(t, s, "flood")
			names = append(names, name)
		}
	}
	time.Sleep(sendTimeout / 2) // the clients have no room for more
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := s.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
	if took := time.Since(start); took > sendTimeout+2*time.Second {
		t.Errorf("Close took %s", took)
	}
	for _, name := range names {
		if end, _ := svc.end(name); streamReason(end.err) != ReasonStreamStalled {
			t.Errorf("%s: the handler ended with %v, want %s", name, end.err, ReasonStreamStalled)
		}
	}
}

func TestStreamLimitRules(t *testing.T) {
	limits, err := newStreamLimits(&StreamLimitConfig{MaxAge: "30m", SendTimeout: "30s", Rules: []StreamLimitRule{
		{Match: "/a.v1.A/*", MaxAge: "2h"},
		{Match: "/a.v1.A/Follow", MaxAge: "none", SendTimeout: "0"},
		{Match: "/b.v1.B/Export", SendTimeout: "5m"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for method, want := range map[string]streamLimit{
		"/a.v1.A/Watch":  {2 * time.Hour, 30 * time.Second},
		"/a.v1.A/Follow": {},
		"/b.v1.B/Export": {30 * time.Minute, 5 * time.Minute},
		"/b.v1.B/Watch":  {30 * time.Minute, 30 * time.Second},
		// A client takes a server for unhealthy when this one ends.
		pbhealth.Health_Watch_FullMethodName: {0, 30 * time.Second},
	} {
		if got := limits.forMethod(method); got != want {
			t.Errorf("%s: %v, want %v", method, got, want)
		}
	}

	for want, cfg := range map[string]StreamLimitConfig{
		"streamLimits.maxAge: ":                {MaxAge: "soon"},
		"streamLimits.sendTimeout: ":           {SendTimeout: "-1s"},
		"streamLimits.rules[0]: maxAge: ":      {Rules: []StreamLimitRule{{Match: "/a.v1.A/*", MaxAge: "1"}}},
		"streamLimits.rules[1]: sendTimeout: ": {Rules: []StreamLimitRule{{Match: "/a.v1.A/*"}, {Match: "/b.v1.B/*", SendTimeout: "x"}}},
		"streamLimits.rules[0]: no match":      {Rules: []StreamLimitRule{{MaxAge: "1h"}}},
	} {
		if _, err := newStreamLimits(&cfg); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%+v: %v, want %s", cfg, err, want)
		}
	}
}
