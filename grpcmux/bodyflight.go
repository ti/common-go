package grpcmux

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"golang.org/x/sync/semaphore"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/ti/common-go/log"
	"github.com/ti/common-go/tools/ip"
)

const (
	defaultFreeBytes      = 32 << 10
	defaultBodyWait       = 5 * time.Second
	defaultReceiveTimeout = time.Minute

	// maxInflate is how much deflate packs at most: 1032 bytes into one.
	maxInflate = 1032
	// noRoomRetryDelay is what a refused caller is asked to wait.
	noRoomRetryDelay = time.Second
	// anonymousIPv6Bits: an IPv6 client can pick any address of its /64.
	anonymousIPv6Bits = 64
)

// InFlightBodies bounds what the request bodies of all calls on the HTTP port
// take together, so that many large ones at once cannot use up the memory of
// the process:
//
//	apis:
//	  bodyLimits:
//	    inFlight:
//	      receiving: {bytes: 67108864, perCaller: 16777216}
//	      handling: {bytes: 33554432, perCaller: 8388608}
//
// A body of more than FreeBytes takes a place of its size before it is read,
// and waits for one at most Wait. The size is the Content-Length; a body that
// does not give one, or is packed, takes its limit, because a place is taken
// as a whole: calls that hold a part and wait for the rest would wait for each
// other. Who finds no place gets UNAVAILABLE with a google.rpc.RetryInfo and a
// google.rpc.ErrorInfo ([ReasonBodyNoRoom]), HTTP 503.
//
// The places of one caller are bounded too, so that nobody keeps the others
// out. The caller is the subject of the rate limiter
// ([WithRateLimitSubject]; by default the user, else the client, of the
// request's AuthInfo), and the client IP when there is none. A route that is
// exempt from the server's authentication and has its own names the caller
// with [SetBodyLimitSubject].
//
// The place ends when the answer begins, so it does not matter to the others how
// long a client takes to read it.
//
// Each message of a stream takes a place for itself, and a client stream gives
// it back when it asks for the next message. A server stream keeps the place of
// its one message until it ends: give a method that stays open a limit of at
// most FreeBytes.
//
// Not counted: messages on the gRPC port and over WebSocket, which have their
// limit each, routes that are no RPC and that no rule names, and what net/http
// buffers of a connection before the body is read (for HTTP/2 at most 1 MiB
// each).
type InFlightBodies struct {
	// FreeBytes is the size up to which a body is not counted (default
	// 32 KiB): the many small calls never wait for the few large ones.
	FreeBytes int64 `yaml:"freeBytes"`
	// Receiving is for bodies on their way in.
	Receiving BodyRoom `yaml:"receiving"`
	// Handling is for bodies that have arrived, until their answers begin. It
	// is apart so that slow senders do not hold it, and usually smaller: a
	// message with many small fields takes a multiple of its bytes once it is
	// decoded. Unset, a body keeps its place in Receiving.
	Handling *BodyRoom `yaml:"handling"`
	// Uploads is for the bodies of methods a rule marks as uploads, from
	// their first byte until the answer begins. Unset, they use Receiving.
	Uploads *BodyRoom `yaml:"uploads"`
	// Wait is how long a call waits for a place, as a Go duration; empty
	// means 5s, "0" not at all.
	Wait string `yaml:"wait"`
	// ReceiveTimeout is how long a body may take to arrive, as a Go duration;
	// empty means 1m, "0" or "none" any time. It holds for small bodies too,
	// and starts again when a large one gets its place. It ends with the body:
	// it does not limit the call. In a stream of requests it is for each
	// message, from its first byte: the next one may be as long in coming as it
	// likes.
	ReceiveTimeout string `yaml:"receiveTimeout"`
}

// BodyRoom is a number of bytes that calls share; see [InFlightBodies].
type BodyRoom struct {
	// Bytes is what the bodies of all callers take together.
	Bytes int64 `yaml:"bytes"`
	// PerCaller is what the bodies of one caller take; 0 means a quarter of
	// Bytes. The largest body that comes here has to fit into it.
	PerCaller int64 `yaml:"perCaller"`
}

// SetBodyLimitSubject names the caller of the request in ctx for
// [InFlightBodies]. A handler that authenticates its requests itself calls it
// before it reads the body. Without InFlight it does nothing.
func SetBodyLimitSubject(ctx context.Context, subject string) {
	if c, ok := ctx.Value(bodyCallKey{}).(*bodyCall); ok {
		c.mu.Lock()
		c.subject = subject
		c.mu.Unlock()
	}
}

// bodyFlight is the compiled form of InFlightBodies.
type bodyFlight struct {
	free                         int64
	receiving, handling, uploads *bodyRoom // handling may be nil
	wait, receiveTimeout         time.Duration
}

func newBodyFlight(cfg *InFlightBodies) (*bodyFlight, error) {
	if cfg == nil {
		return nil, nil //nolint:nilnil // nil means "not counted"
	}
	f := &bodyFlight{free: cfg.FreeBytes, wait: defaultBodyWait, receiveTimeout: defaultReceiveTimeout}
	var err error
	switch {
	case f.free < 0:
		return nil, fmt.Errorf("freeBytes: %d is negative", f.free)
	case f.free == 0:
		f.free = defaultFreeBytes
	}
	if cfg.Wait != "" {
		if f.wait, err = parseTimeout(cfg.Wait); err != nil {
			return nil, fmt.Errorf("wait: %w", err)
		}
	}
	if cfg.ReceiveTimeout != "" {
		if f.receiveTimeout, err = parseTimeout(cfg.ReceiveTimeout); err != nil {
			return nil, fmt.Errorf("receiveTimeout: %w", err)
		}
	}
	if f.receiving, err = newBodyRoom("receiving", cfg.Receiving); err != nil {
		return nil, err
	}
	f.uploads = f.receiving
	if cfg.Uploads != nil {
		if f.uploads, err = newBodyRoom("uploads", *cfg.Uploads); err != nil {
			return nil, err
		}
	}
	if cfg.Handling != nil {
		if f.handling, err = newBodyRoom("handling", *cfg.Handling); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// roomFor is where a body of a method is received.
func (f *bodyFlight) roomFor(rule BodyLimitRule) *bodyRoom {
	if rule.Upload {
		return f.uploads
	}
	return f.receiving
}

// admits checks that the largest body of a rule finds a place when nobody else
// has one: it would always wait in vain otherwise.
func (f *bodyFlight) admits(rule BodyLimitRule) error {
	rooms := []*bodyRoom{f.roomFor(rule)}
	if !rule.Upload && f.handling != nil {
		rooms = append(rooms, f.handling)
	}
	for _, room := range rooms {
		if rule.Bytes > f.free && rule.Bytes > room.perCaller {
			return fmt.Errorf("a body of %d bytes never fits: inFlight.%s has %d bytes for one caller",
				rule.Bytes, room.name, room.perCaller)
		}
	}
	return nil
}

// bodyRoom is a number of bytes shared by the bodies of all calls, of which
// one caller has at most a part.
type bodyRoom struct {
	name      string
	perCaller int64
	all       *semaphore.Weighted

	mu      sync.Mutex
	callers map[string]*bodyCaller
}

// bodyCaller exists while a call of the caller waits or has a place.
type bodyCaller struct {
	own   *semaphore.Weighted
	calls int
}

func newBodyRoom(name string, cfg BodyRoom) (*bodyRoom, error) {
	if cfg.PerCaller == 0 {
		cfg.PerCaller = cfg.Bytes / 4
	}
	if cfg.PerCaller <= 0 || cfg.PerCaller > cfg.Bytes {
		return nil, fmt.Errorf("%s: %d bytes and %d for one caller: both have to be positive, and the second not above the first",
			name, cfg.Bytes, cfg.PerCaller)
	}
	return &bodyRoom{
		name: name, perCaller: cfg.PerCaller, all: semaphore.NewWeighted(cfg.Bytes), callers: map[string]*bodyCaller{},
	}, nil
}

// enter waits for a place until ctx ends, and returns how to leave it. A
// caller waits for its own calls first, and takes nothing from the others
// meanwhile.
func (r *bodyRoom) enter(ctx context.Context, caller string, size int64) (leave func(), ok bool) {
	r.mu.Lock()
	c := r.callers[caller]
	if c == nil {
		c = &bodyCaller{own: semaphore.NewWeighted(r.perCaller)}
		r.callers[caller] = c
	}
	c.calls++
	r.mu.Unlock()
	gone := func() {
		r.mu.Lock()
		if c.calls--; c.calls == 0 {
			delete(r.callers, caller)
		}
		r.mu.Unlock()
	}

	if !acquire(ctx, c.own, size) {
		gone()
		return nil, false
	}
	if !acquire(ctx, r.all, size) {
		c.own.Release(size)
		gone()
		return nil, false
	}
	return func() {
		r.all.Release(size)
		c.own.Release(size)
		gone()
	}, true
}

// acquire takes what is there at once, also when ctx has no time to wait.
func acquire(ctx context.Context, s *semaphore.Weighted, size int64) bool {
	return s.TryAcquire(size) || s.Acquire(ctx, size) == nil
}

type bodyCallKey struct{}

// bodyCall is what one call holds of the rooms.
type bodyCall struct {
	flight *bodyFlight
	rule   BodyLimitRule
	ctx    context.Context //nolint:containedctx // an io.Reader is given none
	// identify names the caller when no handler has (SetBodyLimitSubject).
	identify func(context.Context) string
	conn     *http.ResponseController
	// header is that of the answer while nobody else can be writing it: for a
	// unary RPC, whose handler answers after it has read the body. Else nil.
	header http.Header

	mu        sync.Mutex
	subject   string
	receiving func()   // gives back the place of the message on its way in
	handling  []func() // and those of the messages that have arrived
	ended     bool
	refused   string // the room that had no place
}

// arrive takes a place for a message that is about to be received.
func (c *bodyCall) arrive(size int64) error {
	leave, err := c.enter(c.flight.roomFor(c.rule), size)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		leave()
		return http.ErrBodyReadAfterClose
	}
	c.receiving = leave
	// Whoever has a place and sends no more must give it back.
	c.expect()
	return nil
}

// expect starts the time in which a message has to arrive.
func (c *bodyCall) expect() {
	if t := c.flight.receiveTimeout; t > 0 {
		_ = c.conn.SetReadDeadline(time.Now().Add(t))
	}
}

// complete ends it. The deadline is for one message: the next one of a stream
// may take as long to come as it likes, and so may the answer. After an error
// it stays, because net/http reads what is left of a body before it answers.
func (c *bodyCall) complete() {
	if c.flight.receiveTimeout > 0 {
		_ = c.conn.SetReadDeadline(time.Time{})
	}
}

// arrived moves the message that is whole now to the room of the calls that
// run.
func (c *bodyCall) arrived(size int64) error {
	c.complete()
	var leave func()
	if room := c.flight.handling; room != nil && !c.rule.Upload {
		var err error
		if leave, err = c.enter(room, size); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.ended: // the place it came from is given back already
		if leave != nil {
			leave()
		}
		return http.ErrBodyReadAfterClose
	case leave == nil:
		leave = c.receiving
	default:
		c.receiving()
	}
	c.receiving = nil
	c.handling = append(c.handling, leave)
	return nil
}

func (c *bodyCall) enter(room *bodyRoom, size int64) (func(), error) {
	c.mu.Lock()
	subject := c.subject
	c.mu.Unlock()
	if subject == "" {
		subject = c.identify(c.ctx)
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.flight.wait)
	defer cancel()
	if leave, ok := room.enter(ctx, subject, size); ok {
		return leave, nil
	}
	if err := c.ctx.Err(); err != nil { // the call has ended, not the wait
		return nil, &bodyError{st: status.FromContextError(err)}
	}
	c.mu.Lock()
	c.refused = room.name
	c.mu.Unlock()
	if c.header != nil {
		c.header.Set("Retry-After", retryAfterSeconds(noRoomRetryDelay))
	}
	return nil, &bodyError{st: detailedStatus(codes.Unavailable, "too many large requests at once, try again",
		&errdetails.RetryInfo{RetryDelay: durationpb.New(noRoomRetryDelay)},
		&errdetails.ErrorInfo{Reason: ReasonBodyNoRoom, Domain: BodyLimitDomain, Metadata: map[string]string{"room": room.name}},
	)}
}

// handled gives back the places of the messages that have arrived.
func (c *bodyCall) handled() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leaveHandling()
}

func (c *bodyCall) leaveHandling() {
	for _, leave := range c.handling {
		leave()
	}
	c.handling = nil
}

// end gives back everything. A reader that outlives the handler gets no place
// after it.
func (c *bodyCall) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = true
	c.leaveHandling()
	if c.receiving != nil {
		c.receiving()
		c.receiving = nil
	}
	if c.refused != "" {
		log.Inject(c.ctx, map[string]any{"body_limit_room": c.refused})
	}
}

// readError is the error of a body as the handler sees it.
func (c *bodyCall) readError(err error) error {
	if e, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return &bodyError{st: bodyTooLarge(e.Limit), tooLarge: e}
	}
	if t := c.flight.receiveTimeout; t > 0 && errors.Is(err, os.ErrDeadlineExceeded) {
		return &bodyError{st: status.Newf(codes.DeadlineExceeded, "the request body took longer than %s to arrive", t)}
	}
	return err
}

// tooLarge is the error of a message that says it is larger than its limit.
func (c *bodyCall) tooLarge() error {
	return c.readError(&http.MaxBytesError{Limit: c.rule.Bytes})
}

// messageBody is a body that is one message.
type messageBody struct {
	io.Closer
	src  io.Reader // with the limit, and unpacked
	call *bodyCall
	// size is what the request says it has, else (exact is false) the most it
	// may have.
	size, read               int64
	exact                    bool
	expected, counted, whole bool
	err                      error // it stays: the bytes that came with it are lost
}

func (b *messageBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.receive(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

func (b *messageBody) receive(p []byte) (int, error) {
	free := b.call.flight.free
	switch {
	case b.counted:
	case b.size > b.call.rule.Bytes:
		return 0, b.call.tooLarge()
	case b.size > free && b.read >= free:
		if err := b.call.arrive(b.size); err != nil {
			return 0, err
		}
		b.counted = true
	default:
		p = p[:min(int64(len(p)), max(free-b.read, 1))]
	}
	if !b.expected {
		b.expected = true
		if !b.counted {
			b.call.expect()
		}
	}
	n, err := b.src.Read(p)
	b.read += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, b.call.readError(err)
	}
	if !b.whole && (err != nil || b.exact && b.read >= b.size) {
		b.whole = true
		if !b.counted {
			b.call.complete()
			return n, err
		}
		if err := b.call.arrived(b.read); err != nil {
			return 0, err
		}
	}
	return n, err
}

// envelopeSize is the length of what precedes each message of a stream: a byte
// of flags, the lowest of which says that the message is packed, and four of
// its length. gRPC, gRPC-Web and Connect streams have it in common.
const envelopeSize = 5

// envelopedBody is a body with any number of messages, each of which is
// counted for itself.
type envelopedBody struct {
	io.ReadCloser
	call *bodyCall
	// single is set when the call has one message: nothing is asked for
	// after it but the end, so its place is kept until the call ends.
	single bool
	// asked is set when the first message has been asked for.
	asked bool

	head    [envelopeSize]byte
	headN   int
	rest    int64 // of the message, still to come
	size    int64 // what the message counts
	counted bool
	err     error
}

func (b *envelopedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.receive(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

func (b *envelopedBody) receive(p []byte) (int, error) {
	if b.rest == 0 {
		return b.receiveHead(p)
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), b.rest)])
	b.rest -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, b.call.readError(err)
	}
	if b.rest == 0 && !b.counted {
		b.call.complete()
	}
	if b.rest == 0 && b.counted {
		b.counted = false
		// Not with the last bytes: an error beside them is not looked at.
		if err := b.call.arrived(b.size); err != nil {
			return 0, err
		}
	}
	return n, err
}

func (b *envelopedBody) receiveHead(p []byte) (int, error) {
	if b.headN == 0 && !b.single {
		b.call.handled() // the next message is asked for
	}
	if b.single && !b.asked {
		b.call.expect() // nobody has a reason to open the call and wait
	}
	b.asked = true
	n, err := b.ReadCloser.Read(p[:min(len(p), envelopeSize-b.headN)])
	if b.headN == 0 && n > 0 {
		b.call.expect() // a message has begun
	}
	copy(b.head[b.headN:], p[:n])
	b.headN += n
	if err != nil && !errors.Is(err, io.EOF) {
		return n, b.call.readError(err)
	}
	if b.headN < envelopeSize {
		return n, err
	}
	b.headN = 0
	b.rest = int64(binary.BigEndian.Uint32(b.head[1:]))
	b.size = b.rest
	limit := b.call.rule.Bytes
	if b.rest > limit {
		return 0, b.call.tooLarge() // rather than read it to throw it away
	}
	if b.head[0]&1 != 0 {
		b.size = min(limit, b.rest*maxInflate)
	}
	switch {
	case b.rest == 0:
		b.call.complete()
	case b.size > b.call.flight.free:
		if err := b.call.arrive(b.size); err != nil {
			return 0, err
		}
		b.counted = true
	}
	return n, err
}

// limitBodies is the middleware for what a handler does not do itself: the
// limit of a route that is no RPC and of a form the gateway mux reads, and
// counting what all bodies take. It runs after authentication, so the caller
// is known.
func (s *Server) limitBodies(next http.Handler) http.Handler {
	flight := s.bodies.flight
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := rpcMethodOf(r)
		rule, named := s.bodies.rules.find(method)
		rpc := s.isRPC(r)
		form := !rpc && !named && s.isGatewayForm(r)
		switch {
		case rpc && flight == nil, !rpc && !named && !form:
			next.ServeHTTP(w, r)
			return
		case !named:
			rule = s.bodies.of(method, r.URL.Path)
		}
		whole := r.Body
		serve := func(r *http.Request) {
			if form {
				r.Body = &formBody{ReadCloser: r.Body, whole: whole}
			}
			next.ServeHTTP(w, r)
		}
		if flight == nil {
			r = r.WithContext(r.Context()) // a copy: the request is not ours
			r.Body = http.MaxBytesReader(w, whole, rule.Bytes)
			serve(r)
			return
		}

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		call := &bodyCall{flight: flight, rule: rule, identify: s.bodySubject}
		call.ctx = context.WithValue(ctx, bodyCallKey{}, call)
		call.conn, _ = ctx.Value(responseControllerKey{}).(*http.ResponseController)
		defer call.end()
		r = r.WithContext(call.ctx)
		if rpc && !s.isEnveloped(r) {
			call.header = w.Header()
		}
		if !s.answersWithStream(r) {
			w = &answerWriter{ResponseWriter: w, call: call}
		}
		if err := s.countBody(call, r); err != nil {
			s.writeRPCError(w, r, bodyStatus(err))
			return
		}
		serve(r)
	})
}

// answerWriter writes the answer of a call that has one. What of the request
// has arrived by then gives its place back: the handler is done with it, and
// the client decides how long it takes to read the answer.
type answerWriter struct {
	http.ResponseWriter
	call *bodyCall
}

// WriteHeader implements http.ResponseWriter. A status below 200 is no answer
// yet.
func (w *answerWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.call.handled()
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write implements http.ResponseWriter.
func (w *answerWriter) Write(p []byte) (int, error) {
	w.call.handled()
	return w.ResponseWriter.Write(p)
}

// Flush implements http.Flusher, which handlers look for in the writer they
// get.
func (w *answerWriter) Flush() {
	w.call.handled()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap is for the http.ResponseController of a handler.
func (w *answerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// formBody is a form on its way to the gateway mux. That mux takes a form
// posted to a route for GET for its query parameters, and reads it itself,
// which has the limit. A handler that takes forms gets the body as it came
// (handOverForm).
type formBody struct {
	io.ReadCloser
	whole io.ReadCloser
}

// handOverForm is a middleware of the gateway mux: it runs when the route has
// been found.
func handOverForm(next runtime.HandlerFunc) runtime.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, params map[string]string) {
		if form, ok := r.Body.(*formBody); ok {
			r.Body = form.whole
		}
		next(w, r, params)
	}
}

// isGatewayForm reports whether the gateway mux may read the body of a request
// before it knows the handler.
func (s *Server) isGatewayForm(r *http.Request) bool {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return r.Method == http.MethodPost && strings.HasPrefix(ct, "application/x-www-form-urlencoded") && !s.hasOwnHandler(r)
}

// countBody replaces the body of r, which is a copy, by one that is counted
// while it is read.
func (s *Server) countBody(call *bodyCall, r *http.Request) error {
	connectRPC := s.isConnectProcedure(r)
	if connectRPC && r.Method == http.MethodGet {
		// The message is in the URL, so it is here already.
		q := r.URL.Query()
		size := int64(len(q.Get("message")))
		if c := q.Get("compression"); c != "" && c != "identity" {
			size = min(call.rule.Bytes, size*maxInflate)
		}
		if size <= call.flight.free || size > call.rule.Bytes { // the handler refuses the latter
			return nil
		}
		if err := call.arrive(size); err != nil {
			return err
		}
		return call.arrived(size)
	}
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	if s.isEnveloped(r) {
		r.Body = &envelopedBody{ReadCloser: r.Body, call: call, single: s.streams[r.URL.Path]&connect.StreamTypeClient == 0}
		return nil
	}
	// Connect handlers unpack the body. It is done here for them, so that
	// what counts is what it unpacks to.
	gzipped := connectRPC && strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip")
	body := &messageBody{
		Closer: r.Body, src: limitedBody(r.Body, call.rule.Bytes, gzipped), call: call,
		size: r.ContentLength, exact: r.ContentLength >= 0 && !gzipped,
	}
	if !body.exact && body.size <= call.rule.Bytes {
		body.size = call.rule.Bytes
	}
	if gzipped {
		r.Header = r.Header.Clone()
		r.Header.Del("Content-Encoding")
		r.Header.Del("Content-Length")
		r.ContentLength = -1
	}
	r.Body = body
	return nil
}

// isEnveloped reports whether the handler of a request reads its body as a
// number of messages, each in an envelope. Only a Connect procedure does. To
// every other handler it is one body, whatever the request calls it.
func (s *Server) isEnveloped(r *http.Request) bool {
	return enveloped(r) && s.isConnectProcedure(r)
}

// answersWithStream reports whether a request is for a method that answers with
// any number of messages, and may need its request until the last of them.
func (s *Server) answersWithStream(r *http.Request) bool {
	if m := restMatchFrom(r.Context()); m != nil && m.route != nil {
		return m.route.stream != nil
	}
	return s.isConnectProcedure(r) && s.streams[r.URL.Path]&connect.StreamTypeServer != 0
}

// enveloped reports whether a request says that its body is a number of
// messages, each in an envelope: a Connect stream, gRPC or gRPC-Web.
func enveloped(r *http.Request) bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.HasPrefix(ct, "application/connect+") || strings.HasPrefix(ct, "application/grpc")
}

// bodySubject names the caller whose bodies are counted together.
func (s *Server) bodySubject(ctx context.Context) string {
	if subject := s.opts.rateSubject(ctx); subject != "" {
		return subject
	}
	return "ip:" + ip.NetworkOf(ClientIP(ctx), anonymousIPv6Bits)
}

// isRPC reports whether a request is for a method this package serves on the
// HTTP port: over Connect or gRPC-Web, as a REST route, or through
// WithAutoHTTP.
func (s *Server) isRPC(r *http.Request) bool {
	if m := restMatchFrom(r.Context()); m != nil && m.route != nil {
		return true
	}
	return s.isConnectProcedure(r) || s.autoHTTPMethods[r.URL.Path]
}
