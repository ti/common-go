package grpcmux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/grpc"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// gate holds the calls whose request starts with "hold" inside their handler.
type gate struct {
	entered chan struct{}
	open    chan struct{}
}

func (g *gate) pass(ctx context.Context, service string) error {
	if !strings.HasPrefix(service, "hold") {
		return nil
	}
	g.entered <- struct{}{}
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type gatedStream struct {
	grpc.ServerStream
	gate *gate
}

func (s gatedStream) RecvMsg(m any) error {
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err
	}
	return s.gate.pass(s.Context(), m.(interface{ GetService() string }).GetService())
}

// Sizes of the tests: a body of large bytes is the largest there is, one of
// small is not counted.
const (
	large = 250
	small = 20
)

// flightServer serves everything bodyServer does, with bodies counted. The
// caller of a request is its X-User header.
func flightServer(t *testing.T, cfg InFlightBodies, opts ...Option) (*Server, *gate) {
	t.Helper()
	g := &gate{entered: make(chan struct{}, 100), open: make(chan struct{})}
	cfg.FreeBytes = small
	if cfg.Wait == "" {
		cfg.Wait = "150ms"
	}
	s := bodyServer(t, append([]Option{
		WithMaxRequestBodyBytes(large),
		WithBodyLimits(BodyLimitConfig{
			Rules:    []BodyLimitRule{{Match: testMutatePath, Upload: true}, {Match: "/plain/*", Bytes: large}},
			InFlight: &cfg,
		}),
		WithRateLimitSubject(func(ctx context.Context) string {
			md, _ := metadata.FromIncomingContext(ctx)
			return first(md.Get("x-user"))
		}),
		WithGRPCUnaryServerInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if err := g.pass(ctx, req.(interface{ GetService() string }).GetService()); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}),
		WithGRPCStreamServerInterceptors(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			return handler(srv, gatedStream{ServerStream: ss, gate: g})
		}),
	}, opts...)...)
	// Whatever a test did: everything is given back at its end.
	t.Cleanup(func() {
		for _, room := range []*bodyRoom{s.bodies.flight.receiving, s.bodies.flight.handling, s.bodies.flight.uploads} {
			if room != nil && !eventually(func() bool { return room.isEmpty() }) {
				t.Errorf("%s: places were not given back", room.name)
			}
		}
	})
	return s, g
}

func eventually(ok func() bool) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func (r *bodyRoom) isEmpty() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.callers) == 0
}

// holding is a JSON body of a size whose call stays in the gate.
func holding(size int) []byte {
	return bytes.Replace(jsonOf(size), []byte("aaaa"), []byte("hold"), 1)
}

func call(path, user string, body []byte) sent {
	return sent{path: path, contentType: "application/json", header: map[string]string{"X-User": user}, body: bytes.NewReader(body)}
}

// start sends a request and returns when its call is inside the gate.
func (g *gate) start(t *testing.T, s *Server, in sent) <-chan answer {
	t.Helper()
	done := make(chan answer, 1)
	go func() { done <- trySend(t.Context(), http.DefaultClient, s, in) }()
	select {
	case <-g.entered:
	case got := <-done:
		t.Fatalf("%s: answered before it reached its handler: %+v", in.path, got)
	}
	return done
}

func wantAnswer(t *testing.T, name string, got answer, status int) {
	t.Helper()
	if got.err != nil || got.status != status {
		t.Errorf("%s: %d %s %v, want %d", name, got.status, got.body, got.err, status)
	}
}

func wantNoRoom(t *testing.T, name string, got answer) {
	t.Helper()
	wantAnswer(t, name, got, http.StatusServiceUnavailable)
	if got.reason() != ReasonBodyNoRoom || got.header.Get("Retry-After") != "1" {
		t.Errorf("%s: reason %q, Retry-After %q: %s", name, got.reason(), got.header.Get("Retry-After"), got.body)
	}
}

// All large bodies together have the room there is: who finds none waits, and
// is told to try again; small ones do not notice.
func TestBodiesShareTheRoom(t *testing.T) {
	s, g := flightServer(t, InFlightBodies{
		Receiving: BodyRoom{Bytes: 4 * large, PerCaller: 4 * large},
		Handling:  &BodyRoom{Bytes: 2 * large, PerCaller: large},
		Wait:      "1s",
	})
	lines := captureLogs(t)
	first := g.start(t, s, call(testCheckPath, "a", holding(large)))
	second := g.start(t, s, call("/rt/v1/things/hold:act", "b", jsonOf(large)))

	for name, path := range map[string]string{"connect": testCheckPath, "rest": restActPath} {
		wantNoRoom(t, name, send(t, http.DefaultClient, s, call(path, "c", jsonOf(large))))
	}
	if l := findLog(t, lines, testCheckPath); l["body_limit_room"] != "handling" {
		t.Errorf("access log: %v, want the room that was full", l)
	}
	wantAnswer(t, "small", send(t, http.DefaultClient, s, call(testCheckPath, "c", jsonOf(small))), 200)

	// One that waits gets the place of one that ends.
	third := make(chan answer, 1)
	go func() { third <- trySend(t.Context(), http.DefaultClient, s, call(testCheckPath, "c", jsonOf(large))) }()
	time.Sleep(50 * time.Millisecond)
	g.open <- struct{}{}
	wantAnswer(t, "after waiting", <-third, 200)
	close(g.open)
	wantAnswer(t, "first", <-first, 200)
	wantAnswer(t, "second", <-second, 200)
}

// One caller does not keep the others out.
func TestBodiesOfOneCaller(t *testing.T) {
	s, g := flightServer(t, InFlightBodies{
		Receiving: BodyRoom{Bytes: 4 * large, PerCaller: large},
		Handling:  &BodyRoom{Bytes: 4 * large, PerCaller: large},
	})
	done := g.start(t, s, call(testCheckPath, "a", holding(large)))
	wantNoRoom(t, "same caller", send(t, http.DefaultClient, s, call(testCheckPath, "a", jsonOf(large))))
	wantAnswer(t, "another caller", send(t, http.DefaultClient, s, call(testCheckPath, "b", jsonOf(large))), 200)
	close(g.open)
	wantAnswer(t, "first", <-done, 200)

	// Without a subject the caller is the address, whoever it says it is.
	none := send(t, http.DefaultClient, s, call(testCheckPath, "", jsonOf(large)))
	wantAnswer(t, "anonymous", none, 200)
	if got := s.bodySubject(t.Context()); got != "ip:" {
		t.Errorf("subject outside a request: %q", got)
	}
}

// A body that has arrived leaves the room of those on their way, unless there
// is no other.
func TestBodiesMoveOn(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &BodyRoom{Bytes: 3 * large, PerCaller: 3 * large}})
	var calls []<-chan answer
	for range 3 {
		calls = append(calls, g.start(t, s, call(testCheckPath, "a", holding(large))))
	}
	close(g.open)
	for _, c := range calls {
		wantAnswer(t, "held", <-c, 200)
	}

	s, g = flightServer(t, InFlightBodies{Receiving: one})
	held := g.start(t, s, call(testCheckPath, "a", holding(large)))
	wantNoRoom(t, "one room for all", send(t, http.DefaultClient, s, call(testCheckPath, "b", jsonOf(large))))
	close(g.open)
	wantAnswer(t, "held", <-held, 200)
}

// Uploads and calls do not take each other's room.
func TestUploadsHaveTheirOwnRoom(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one, Uploads: &one})
	upload := g.start(t, s, call(testMutatePath, "a", holding(large)))
	wantNoRoom(t, "second upload", send(t, http.DefaultClient, s, call(testMutatePath, "b", jsonOf(large))))
	other := g.start(t, s, call(testCheckPath, "a", holding(large)))
	wantNoRoom(t, "second call", send(t, http.DefaultClient, s, call(testCheckPath, "b", jsonOf(large))))
	close(g.open)
	wantAnswer(t, "upload", <-upload, 200)
	wantAnswer(t, "call", <-other, 200)
}

// The time to arrive is for the body: who sends no more loses the place, and
// a call that takes longer than that is not cut.
func TestBodyReceiveTimeout(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	const timeout = 200 * time.Millisecond
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one, ReceiveTimeout: timeout.String(), Wait: "2s"})

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.opts.httpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		testCheckPath, large, jsonOf(large)[:large/2])
	if !eventually(func() bool { return !s.bodies.flight.receiving.isEmpty() }) {
		t.Fatal("the slow sender has no place")
	}
	// The next one gets the place when the time of the first is over.
	wantAnswer(t, "after a slow sender", send(t, http.DefaultClient, s, call(testCheckPath, "b", jsonOf(large))), 200)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusGatewayTimeout || !strings.Contains(string(b), "the request body took longer than 200ms to arrive") {
		t.Errorf("slow sender: %d %s", resp.StatusCode, b)
	}

	for name, client := range map[string]*http.Client{"HTTP/1.1": http.DefaultClient, "HTTP/2": h2cClient} {
		done := make(chan answer, 1)
		go func() { done <- trySend(t.Context(), client, s, call(testCheckPath, "a", holding(large))) }()
		<-g.entered
		time.Sleep(3 * timeout)
		g.open <- struct{}{}
		wantAnswer(t, name+", a call that takes longer", <-done, 200)
		wantAnswer(t, name+", the next on the connection", send(t, client, s, call(testCheckPath, "a", jsonOf(large))), 200)
	}
}

// A small body has the same time as a large one, although it takes no place,
// and so has each message of a stream from its first byte.
func TestReceiveTimeoutOfSmallBodies(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	const timeout = 200 * time.Millisecond
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one, ReceiveTimeout: timeout.String()})

	var begun bytes.Buffer
	writeEnvelope(&begun, 0, jsonOf(small))
	for name, one := range map[string]struct{ head, body string }{
		"with its length": {
			fmt.Sprintf("POST %s HTTP/1.1\r\nContent-Type: application/json\r\nContent-Length: %d\r\n", testCheckPath, small), "{",
		},
		"in chunks": {
			fmt.Sprintf("POST %s HTTP/1.1\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n", testCheckPath), "1\r\n{\r\n",
		},
		"a message of a stream": {
			fmt.Sprintf("POST %s HTTP/1.1\r\nContent-Type: application/connect+json\r\nContent-Length: %d\r\n", streamWatchPath, begun.Len()),
			begun.String()[:envelopeSize+1],
		},
		"nothing of the only message": {
			fmt.Sprintf("POST %s HTTP/1.1\r\nContent-Type: application/connect+json\r\nContent-Length: %d\r\n", streamWatchPath, begun.Len()), "",
		},
		"the length of a message": {
			fmt.Sprintf("POST %s HTTP/1.1\r\nContent-Type: application/connect+json\r\nContent-Length: %d\r\n", streamWatchPath, begun.Len()),
			begun.String()[:2],
		},
	} {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.opts.httpAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(conn, "%sHost: x\r\n\r\n%s", one.head, one.body)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Errorf("%s: it is still open: %v", name, err)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(b), "the request body took longer than 200ms to arrive") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}

	// It ends with the body: a call that takes longer is not cut, nor is the next one on its connection.
	for name, client := range map[string]*http.Client{"HTTP/1.1": http.DefaultClient, "HTTP/2": h2cClient} {
		done := make(chan answer, 1)
		go func() { done <- trySend(t.Context(), client, s, call(testCheckPath, "a", holding(small))) }()
		<-g.entered
		time.Sleep(3 * timeout)
		g.open <- struct{}{}
		wantAnswer(t, name+", a call that takes longer", <-done, 200)
		wantAnswer(t, name+", the next on the connection", send(t, client, s, call(testCheckPath, "a", jsonOf(small))), 200)
	}
}

// The time to arrive is for a message, not for the stream: one that says
// nothing for longer, in either direction, goes on after it.
func TestReceiveTimeoutOfStreams(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	const timeout = 200 * time.Millisecond
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one, ReceiveTimeout: timeout.String()})

	for name, client := range map[string]*http.Client{"HTTP/1.1": http.DefaultClient, "HTTP/2": h2cClient} {
		ctx, stop := context.WithCancel(t.Context())
		var body bytes.Buffer
		writeEnvelope(&body, 0, holding(large))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.opts.httpAddr+streamWatchPath, &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/connect+json")
		first := make(chan error, 1)
		go func() {
			resp, err := client.Do(req)
			if err != nil {
				first <- err
				return
			}
			defer func() { _ = resp.Body.Close() }()
			var head [envelopeSize]byte
			_, err = io.ReadFull(resp.Body, head[:])
			if err == nil && head[0]&2 != 0 {
				message, _ := io.ReadAll(resp.Body)
				err = fmt.Errorf("the stream ended: %s", message)
			}
			first <- err
		}()
		<-g.entered
		time.Sleep(3 * timeout)
		select {
		case g.open <- struct{}{}:
			if err := <-first; err != nil {
				t.Errorf("%s: a server stream that answers late: %v", name, err)
			}
		case err := <-first:
			t.Errorf("%s: a server stream that answers late was cut: %v", name, err)
		}
		stop()
	}

	pr, pw := io.Pipe()
	type result struct {
		messages int
		err      error
	}
	done := make(chan result, 1)
	go func() {
		n, err := streamCall(t.Context(), s, streamChatPath, "application/connect+json", pr)
		done <- result{n, err}
	}()
	var body bytes.Buffer
	writeEnvelope(&body, 0, jsonOf(large))
	for range 3 {
		if _, err := pw.Write(body.Bytes()); err != nil {
			t.Fatalf("a client stream that pauses was cut: %v", err)
		}
		time.Sleep(2 * timeout)
	}
	_ = pw.Close()
	if got := <-done; got.messages != 3 || got.err != nil {
		t.Errorf("a client stream that pauses: %+v, want 3 messages", got)
	}
}

// A packed body counts what it unpacks to.
func TestPackedBodiesCountUnpacked(t *testing.T) {
	one := BodyRoom{Bytes: large, PerCaller: large}
	check := func(t *testing.T, s *Server, g *gate) {
		t.Helper()
		pack := func(body []byte) sent {
			in := call(testCheckPath, "a", gzipped(t, body))
			in.header["Content-Encoding"] = "gzip"
			return in
		}
		wantAnswer(t, "alone", send(t, http.DefaultClient, s, pack(jsonOf(large))), 200)
		wantAnswer(t, "too large", send(t, http.DefaultClient, s, pack(jsonOf(large+1))), 429)
		held := g.start(t, s, pack(holding(large)))
		wantAnswer(t, "unpacks to a few bytes", send(t, http.DefaultClient, s, pack(jsonOf(small))), 200)
		wantNoRoom(t, "no room", send(t, http.DefaultClient, s, pack(jsonOf(large))))
		got := send(t, http.DefaultClient, s, sent{
			path: testCheckPath, contentType: "application/json", header: map[string]string{"Content-Encoding": "gzip"},
			body: strings.NewReader("not gzip, whatever the header says"),
		})
		if got.status != http.StatusBadRequest || !strings.Contains(got.body, "invalid gzip body") {
			t.Errorf("not gzip: %+v", got)
		}
		g.open <- struct{}{}
		wantAnswer(t, "held", <-held, 200)
	}
	t.Run("bridge", func(t *testing.T) {
		s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one})
		check(t, s, g)

		// The message of a GET is there already; unpacked it counts too.
		get := func(size int) int {
			return httpGetStatus(t, "http://"+s.opts.httpAddr+testCheckPath+"?"+url.Values{
				"encoding": {"json"}, "compression": {"gzip"}, "base64": {"1"},
				"message": {base64.RawURLEncoding.EncodeToString(gzipped(t, jsonOf(size)))},
			}.Encode())
		}
		if got := get(large); got != 200 {
			t.Errorf("GET: %d", got)
		}
		held := g.start(t, s, call(testCheckPath, "a", holding(large)))
		if got := get(large); got != http.StatusServiceUnavailable {
			t.Errorf("GET without room: %d", got)
		}
		g.open <- struct{}{}
		wantAnswer(t, "held", <-held, 200)
	})
	t.Run("connect-go", func(t *testing.T) {
		g := &gate{entered: make(chan struct{}, 100), open: make(chan struct{})}
		s := newTestServer(t, WithMaxRequestBodyBytes(large), WithBodyLimits(BodyLimitConfig{
			InFlight: &InFlightBodies{FreeBytes: small, Receiving: one, Handling: &one, Wait: "150ms"},
		}))
		md, err := protoregistry.GlobalFiles.FindDescriptorByName(testServiceName + ".Check")
		if err != nil {
			t.Fatal(err)
		}
		s.ConnectServer().Register(connect.Method{
			Spec: connect.Spec{Procedure: testCheckPath, StreamType: connect.StreamTypeUnary, Schema: md},
			Handler: func(ctx context.Context, _ connect.Spec, stream connect.ServerStream) error {
				req := &pbhealth.HealthCheckRequest{}
				if err := stream.Receive(req); err != nil {
					return err
				}
				if err := g.pass(ctx, req.GetService()); err != nil {
					return err
				}
				return stream.Send(serving)
			},
		})
		runTestServer(t, s)
		check(t, s, g)
	})
}

// Only a Connect procedure reads its body as messages. To every other handler
// it is one body, whatever the request calls it: it has the limit as a whole,
// and is counted as a whole.
func TestContentTypeDoesNotHideABody(t *testing.T) {
	room := BodyRoom{Bytes: large, PerCaller: large}
	s, _ := flightServer(t, InFlightBodies{Receiving: room, Handling: &room, Wait: "5s"})
	auto := newTestServer(t, WithAutoHTTP(), WithMaxRequestBodyBytes(large), WithBodyLimits(BodyLimitConfig{
		InFlight: &InFlightBodies{FreeBytes: small, Receiving: room, Handling: &room},
	}))
	auto.RegisterService(&testServiceDesc, &testService{})
	runTestServer(t, auto)

	var messages bytes.Buffer
	for messages.Len() <= large {
		writeEnvelope(&messages, 0, jsonOf(small))
	}
	for _, tt := range []struct {
		name, path string
		s          *Server
		tooLarge   int
	}{
		{"a route that is no RPC", "/plain/x", s, http.StatusRequestEntityTooLarge},
		{"rest", restActPath, s, http.StatusTooManyRequests},
		{"auto-HTTP", testCheckPath, auto, http.StatusTooManyRequests},
	} {
		for _, contentType := range []string{"application/connect+json", "application/grpc", "application/grpc-web+proto"} {
			t.Run(tt.name+", "+contentType, func(t *testing.T) {
				got := send(t, http.DefaultClient, tt.s, sent{path: tt.path, contentType: contentType, body: chunked(messages.Bytes())})
				wantAnswer(t, "many messages", got, tt.tooLarge)

				pr, pw := io.Pipe()
				done := make(chan answer, 1)
				go func() {
					done <- trySend(t.Context(), http.DefaultClient, tt.s, sent{path: tt.path, contentType: contentType, body: pr})
				}()
				_, _ = pw.Write(make([]byte, large/2)) // as messages: many, and all empty
				if !eventually(func() bool { return !tt.s.bodies.flight.receiving.isEmpty() }) {
					t.Error("the body has no place")
				}
				_ = pw.Close()
				<-done
			})
		}
	}
}

func writeEnvelope(w *bytes.Buffer, flags byte, message []byte) {
	head := [envelopeSize]byte{flags}
	binary.BigEndian.PutUint32(head[1:], uint32(len(message)))
	_, _ = w.Write(head[:])
	_, _ = w.Write(message)
}

// streamCall makes a Connect stream call from raw bytes, and returns how many
// messages came back and the error the stream ended with.
func streamCall(ctx context.Context, s *Server, path, contentType string, body io.Reader, header ...string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.opts.httpAddr+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := h2cClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	for messages := 0; ; messages++ {
		var head [envelopeSize]byte
		if _, err := io.ReadFull(resp.Body, head[:]); err != nil {
			return messages, fmt.Errorf("no end of the stream, HTTP %d: %w", resp.StatusCode, err)
		}
		message := make([]byte, binary.BigEndian.Uint32(head[1:]))
		if _, err := io.ReadFull(resp.Body, message); err != nil {
			return messages, err
		}
		if head[0]&2 == 0 {
			continue
		}
		if head[0]&1 != 0 {
			if message, err = io.ReadAll(&gunzipReader{src: bytes.NewReader(message)}); err != nil {
				return messages, err
			}
		}
		var end struct {
			Error *struct {
				Code    connect.Code `json:"code"`
				Message string       `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(message, &end); err != nil || end.Error == nil {
			return messages, err
		}
		return messages, connect.NewError(end.Error.Code, end.Error.Message)
	}
}

// Each message of a stream has a place for itself, until the next is asked
// for or, when there is none, until the call ends.
func TestMessagesOfStreamsAreCounted(t *testing.T) {
	const kind = "application/connect+json"
	one := BodyRoom{Bytes: large, PerCaller: large}
	s, g := flightServer(t, InFlightBodies{Receiving: one, Handling: &one})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	noRoom := func(name, path string, flags byte, message []byte) {
		t.Helper()
		var body bytes.Buffer
		writeEnvelope(&body, flags, message)
		if _, err := streamCall(ctx, s, path, kind, &body, "Connect-Content-Encoding", "gzip"); connect.CodeOf(err) != connect.CodeUnavailable {
			t.Errorf("%s: %v, want UNAVAILABLE", name, err)
		}
	}

	// A client stream: far more in all than there is room.
	pr, pw := io.Pipe()
	type result struct {
		messages int
		err      error
	}
	chat := make(chan result, 1)
	go func() {
		n, err := streamCall(ctx, s, streamChatPath, kind, pr)
		chat <- result{n, err}
	}()
	write := func(message []byte) {
		var b bytes.Buffer
		writeEnvelope(&b, 0, message)
		// In pieces, as a network delivers it.
		for piece := range chunksOf(b.Bytes(), 7) {
			if _, err := pw.Write(piece); err != nil {
				t.Errorf("write: %v", err)
			}
		}
	}
	for range 5 {
		write(jsonOf(large))
	}
	write(holding(large))
	<-g.entered
	noRoom("while the message is handled", streamChatPath, 0, jsonOf(large))
	noRoom("server stream meanwhile", streamWatchPath, 0, jsonOf(large))
	noRoom("packed meanwhile", streamChatPath, 1, gzipped(t, jsonOf(large)))
	g.open <- struct{}{}
	// The handler asks for the next message, which does not come.
	if !eventually(s.bodies.flight.handling.isEmpty) {
		t.Error("the place of a message is kept while the next is awaited")
	}
	var body bytes.Buffer
	writeEnvelope(&body, 1, gzipped(t, jsonOf(large)))
	writeEnvelope(&body, 0, nil)
	writeEnvelope(&body, 0, jsonOf(small))
	if n, err := streamCall(ctx, s, streamChatPath, kind, &body, "Connect-Content-Encoding", "gzip"); n != 3 || err != nil {
		t.Errorf("packed, empty and small: %d messages, %v", n, err)
	}
	_ = pw.Close()
	if got := <-chat; got.messages != 6 || got.err != nil {
		t.Errorf("client stream: %+v, want 6 messages", got)
	}

	// A server stream has one message, and works on it until it ends.
	watching, stop := context.WithCancel(ctx)
	body.Reset()
	writeEnvelope(&body, 0, jsonOf(large))
	watch := make(chan error, 1)
	go func() {
		_, err := streamCall(watching, s, streamWatchPath, kind, &body)
		watch <- err
	}()
	if !eventually(func() bool { return !s.bodies.flight.handling.isEmpty() && s.bodies.flight.receiving.isEmpty() }) {
		t.Error("the message of a server stream has no place")
	}
	noRoom("while a server stream runs", streamWatchPath, 0, jsonOf(large))
	stop()
	if err := <-watch; !errors.Is(err, context.Canceled) {
		t.Errorf("the server stream: %v, want it canceled", err)
	}

	// A message that says it is too large is not waited for.
	pr, pw = io.Pipe()
	go func() {
		_, err := streamCall(ctx, s, streamChatPath, kind, pr)
		chat <- result{0, err}
	}()
	_, _ = pw.Write([]byte{0, 0, 0, 0, large + 1})
	if got := <-chat; connect.CodeOf(got.err) != connect.CodeResourceExhausted {
		t.Errorf("a message that says it is too large: %v, want RESOURCE_EXHAUSTED", got.err)
	}
	_ = pw.Close()
}

// slowReader is the answer to a client that takes its time to read it: the
// first byte waits until the test opens it.
type slowReader struct {
	http.ResponseWriter
	begun chan<- struct{}
	open  <-chan struct{}
	once  sync.Once
}

func (w *slowReader) Write(p []byte) (int, error) {
	w.once.Do(func() {
		w.begun <- struct{}{}
		<-w.open
	})
	return w.ResponseWriter.Write(p)
}

func (w *slowReader) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *slowReader) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// How long a client takes to read its answer does not matter to the others:
// the place of its request has ended by then. A method that answers with a
// stream may need its request to the end, and keeps the place.
func TestPlaceEndsWhenTheAnswerBegins(t *testing.T) {
	begun, open := make(chan struct{}), make(chan struct{})
	one := BodyRoom{Bytes: large, PerCaller: large}
	s, _ := flightServer(t, InFlightBodies{Receiving: one, Handling: &one, Uploads: &one},
		WithAutoHTTP(),
		WithPreHTTPMiddleWares(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(&slowReader{ResponseWriter: w, begun: begun, open: open}, r)
			})
		}))
	flight := s.bodies.flight
	for name, path := range map[string]string{
		"connect": testCheckPath, "upload": testMutatePath, "rest": restActPath,
		"auto-HTTP": "/" + restTestService + "/Act", "a route": "/plain/x",
	} {
		done := make(chan answer, 1)
		go func() { done <- trySend(t.Context(), http.DefaultClient, s, call(path, "a", jsonOf(large))) }()
		<-begun
		if !flight.receiving.isEmpty() || !flight.handling.isEmpty() || !flight.uploads.isEmpty() {
			t.Errorf("%s: the place is kept while the client reads the answer", name)
		}
		open <- struct{}{}
		wantAnswer(t, name, <-done, 200)
	}

	watching, stop := context.WithCancel(t.Context())
	defer stop()
	var body bytes.Buffer
	writeEnvelope(&body, 0, jsonOf(large))
	watch := make(chan error, 1)
	go func() {
		_, err := streamCall(watching, s, streamWatchPath, "application/connect+json", &body)
		watch <- err
	}()
	<-begun
	if flight.handling.isEmpty() {
		t.Error("a server stream lost its place with its first answer")
	}
	open <- struct{}{}
	stop()
	if err := <-watch; !errors.Is(err, context.Canceled) {
		t.Errorf("the server stream: %v, want it canceled", err)
	}
	r, _ := s.resolveREST(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/rt/v1/things/a:watch", nil))
	if !s.answersWithStream(r) {
		t.Error("a server stream over REST would lose its place with its first answer")
	}
}

// Before the answer there may be others, which are none.
func TestAnswerWriter(t *testing.T) {
	left := 0
	rec := httptest.NewRecorder()
	c := &bodyCall{}
	w := &answerWriter{ResponseWriter: rec, call: c}
	for _, step := range []struct {
		name string
		do   func()
		want int
	}{
		{"early hints", func() { w.WriteHeader(http.StatusEarlyHints) }, 0},
		{"the status", func() { w.WriteHeader(http.StatusAccepted) }, 1},
		{"a byte", func() { _, _ = w.Write([]byte("a")) }, 1},
		{"a flush", w.Flush, 1},
	} {
		left, c.handling = 0, []func(){func() { left++ }}
		if step.do(); left != step.want {
			t.Errorf("%s: the place was left %d times, want %d", step.name, left, step.want)
		}
	}
	if !rec.Flushed || rec.Body.String() != "a" {
		t.Errorf("flushed %v, body %q", rec.Flushed, rec.Body)
	}
}

func chunksOf(b []byte, n int) func(yield func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(b) > 0 {
			piece := b[:min(n, len(b))]
			if !yield(piece) {
				return
			}
			b = b[len(piece):]
		}
	}
}

// gRPC and gRPC-Web calls on the HTTP port are counted like the others, and
// real clients get along with it.
func TestCountedStreamsConformance(t *testing.T) {
	room := BodyRoom{Bytes: 10 * large, PerCaller: 10 * large}
	s, _ := flightServer(t, InFlightBodies{Receiving: room, Handling: &room})
	for _, p := range streamProtocols {
		t.Run(p.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if p.name == "grpc" {
				t.Skip("the gRPC port is not counted")
			}
			st := p.open(t, s, ctx, streamWatchPath, false, &pbhealth.HealthCheckRequest{Service: strings.Repeat("a", large-20)})
			if resp, err := st.Recv(); err != nil || resp.GetStatus() != pbhealth.HealthCheckResponse_SERVING {
				t.Fatalf("%v, %v", resp, err)
			}
			if s.bodies.flight.handling.isEmpty() {
				t.Error("not counted")
			}
			tooLarge := p.open(t, s, ctx, streamWatchPath, false, &pbhealth.HealthCheckRequest{Service: strings.Repeat("a", large)})
			if _, err := tooLarge.Recv(); streamCode(err) != "ResourceExhausted" {
				t.Errorf("too large: %v", err)
			}
		})
	}
}

// A route that is no RPC is counted when a rule names it. It names its caller
// itself when it signs them in itself.
func TestCountedRoute(t *testing.T) {
	one := BodyRoom{Bytes: 4 * large, PerCaller: large}
	g := &gate{entered: make(chan struct{}, 100), open: make(chan struct{})}
	s, _ := flightServer(t, InFlightBodies{Receiving: one})
	s2 := newTestServer(t, WithBodyLimits(BodyLimitConfig{
		Rules:    []BodyLimitRule{{Match: "/own", Bytes: large}},
		InFlight: &InFlightBodies{FreeBytes: small, Receiving: BodyRoom{Bytes: 16 << 20}, Wait: "150ms"},
	}))
	s2.bodies.flight.receiving.perCaller = large
	s2.Handle("/own", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetBodyLimitSubject(r.Context(), r.Header.Get("X-Own"))
		b, err := io.ReadAll(r.Body)
		if err == nil {
			err = g.pass(r.Context(), string(b))
		}
		if err != nil {
			w.WriteHeader(int(bodyStatus(err).Code()) + 500)
			return
		}
		_, _ = w.Write(b)
	}))
	runTestServer(t, s2)
	SetBodyLimitSubject(t.Context(), "nobody") // outside a request: nothing happens

	own := func(user string, body []byte) sent {
		in := call("/own", "", body)
		in.header["X-Own"] = user
		return in
	}
	hold := []byte("hold" + strings.Repeat("x", large-4))
	held := g.start(t, s2, own("a", hold))
	wantAnswer(t, "same caller", send(t, http.DefaultClient, s2, own("a", jsonOf(large))), 514)
	wantAnswer(t, "another caller", send(t, http.DefaultClient, s2, own("b", jsonOf(large))), 200)
	close(g.open)
	wantAnswer(t, "held", <-held, 200)

	// The plain handler knows net/http's error for a body that is too large.
	wantAnswer(t, "at the limit", send(t, http.DefaultClient, s, call("/plain/x", "a", jsonOf(large))), 200)
	wantAnswer(t, "too large", send(t, http.DefaultClient, s, call("/plain/x", "a", jsonOf(large+1))), 413)
	in := call("/plain/x", "a", nil)
	in.body = chunked(jsonOf(large + 1))
	wantAnswer(t, "too large, length not said", send(t, http.DefaultClient, s, in), 413)
}

// A reader that outlives its handler neither gets a place nor keeps one.
func TestBodyReadAfterTheCall(t *testing.T) {
	room := BodyRoom{Bytes: large, PerCaller: large}
	flight, err := newBodyFlight(&InFlightBodies{FreeBytes: small, Receiving: room, Handling: &room, Wait: "10s"})
	if err != nil {
		t.Fatal(err)
	}
	newCall := func() (*bodyCall, context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		return &bodyCall{
			flight: flight, rule: BodyLimitRule{Bytes: large}, ctx: ctx, subject: "a", conn: http.NewResponseController(discardResponse{}),
		}, cancel
	}
	first, cancelFirst := newCall()
	defer cancelFirst()
	if err := first.arrive(large); err != nil {
		t.Fatal(err)
	}
	second, cancelSecond := newCall()
	waited := make(chan error, 1)
	go func() { waited <- second.arrive(large) }()
	time.Sleep(20 * time.Millisecond)
	cancelSecond() // as the middleware does
	second.end()
	if err := <-waited; err == nil {
		t.Error("a call that has ended got a place")
	}
	first.end()
	if err := first.arrive(large); !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Errorf("after the end: %v", err)
	}
	if err := first.arrived(large); !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Errorf("after the end: %v", err)
	}
	if !flight.receiving.isEmpty() || !flight.handling.isEmpty() {
		t.Error("places were not given back")
	}
}

// Many callers at once: never more than there is, never more than their part,
// and everybody gets a turn.
func TestBodyRoom(t *testing.T) {
	const all, part = 1000, 400
	room, err := newBodyRoom("test", BodyRoom{Bytes: all, PerCaller: part})
	if err != nil {
		t.Fatal(err)
	}
	var used atomic.Int64
	var wg sync.WaitGroup
	for caller := range 5 {
		var own atomic.Int64
		for range 8 {
			wg.Go(func() {
				for range 50 {
					size := rand.Int64N(part) + 1
					leave, ok := room.enter(t.Context(), fmt.Sprint(caller), size)
					if !ok {
						t.Error("no place")
						return
					}
					if n := used.Add(size); n > all {
						t.Errorf("%d bytes in a room of %d", n, all)
					}
					if n := own.Add(size); n > part {
						t.Errorf("%d bytes of one caller, whose part is %d", n, part)
					}
					own.Add(-size)
					used.Add(-size)
					leave()
				}
			})
		}
	}
	wg.Wait()
	if !room.isEmpty() || !room.all.TryAcquire(all) {
		t.Error("places were not given back")
	}
}
