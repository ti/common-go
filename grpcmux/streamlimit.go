package grpcmux

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/ti/common-go/grpcmux/internal/caller"
	"github.com/ti/common-go/log"
)

// The google.rpc.ErrorInfo of a stream that a limit has ended.
const (
	// StreamLimitDomain is its domain.
	StreamLimitDomain = "streamlimit"
	// ReasonStreamExpired: the stream has reached its maximum age. The client
	// opens another one.
	ReasonStreamExpired = "STREAM_EXPIRED"
	// ReasonStreamStalled: a message of the stream waited too long for its
	// client to read.
	ReasonStreamStalled = "STREAM_STALLED"
)

// The cancellation causes (context.Cause) of a streaming call's context that
// was canceled by a limit; see [WithStreamLimits].
var (
	ErrStreamExpired = streamLimitEnd(ReasonStreamExpired, "the stream has reached its maximum age")
	ErrStreamStalled = streamLimitEnd(ReasonStreamStalled, "the client does not read the stream")
)

func streamLimitEnd(reason, message string) error {
	return &serverEnd{detailedStatus(codes.Aborted, message, &errdetails.ErrorInfo{Reason: reason, Domain: StreamLimitDomain})}
}

// lastWords is how long the last message of a stream that has expired, and its
// end, may take on the HTTP port when there is no SendTimeout.
const lastWords = 5 * time.Second

// StreamLimitConfig bounds streaming calls (the streamLimits key of [Config]):
//
//	apis:
//	  streamLimits:
//	    maxAge: 30m
//	    sendTimeout: 30s
//	    rules:
//	      - {match: "/report.v1.ReportService/Export", maxAge: 2h}
//	      - {match: "/agent.v1.AgentService/*", maxAge: none}
//
// See [WithStreamLimits].
type StreamLimitConfig struct {
	// MaxAge is how long a stream may stay open: a Go duration, or empty, "0"
	// or "none" for no bound.
	MaxAge string `yaml:"maxAge"`
	// SendTimeout is how long one message may wait for a client that does not
	// read: a Go duration, or empty, "0" or "none" for no bound.
	SendTimeout string `yaml:"sendTimeout"`
	// Rules are for single methods; the most specific match wins.
	Rules []StreamLimitRule `yaml:"rules"`
}

// StreamLimitRule has the limits of one method or service.
type StreamLimitRule struct {
	// Match is a full method ("/pkg.Service/Method") or a whole service
	// ("/pkg.Service/*").
	Match string `yaml:"match"`
	// MaxAge and SendTimeout replace those for all methods. One that is empty
	// does not; "0" or "none" lifts it.
	MaxAge      string `yaml:"maxAge"`
	SendTimeout string `yaml:"sendTimeout"`
}

// WithStreamLimits bounds streaming calls, on every protocol. Unary calls have
// [WithTimeouts].
//
// MaxAge ends a stream that has been open for so long. A stream is
// authenticated once, when it opens, and stays on the replica it came to; so a
// client has to open a new one now and then. The context of the stream is
// canceled with the cause [ErrStreamExpired], a handler that waits in Recv is
// woken, and Recv and Send fail from then on. The call ends with ABORTED and a
// google.rpc.ErrorInfo ([ReasonStreamExpired]), delivered as a normal end of
// stream; a handler that returns nil ends it with OK.
//
// SendTimeout ends a stream when one message, or its end, has waited so long
// for a client that keeps the connection and does not read. Without it that
// client holds the handler, and all that the handler holds, for as long as it
// likes. The cause is [ErrStreamStalled], the reason [ReasonStreamStalled]. On
// the HTTP port the stream is reset, for nothing can be sent to such a client;
// on the gRPC port it finds the status behind the messages when it does read
// on. The largest message has to get through a slow line in this time.
//
// The health Watch stream has no maximum age unless a rule names it. A route of
// generated gateway code is a client of the stream itself: its stream ends, but
// not what the route still writes. Off by default.
func WithStreamLimits(cfg StreamLimitConfig) Option {
	return func(o *options) {
		o.platform.streamLimits = &cfg
	}
}

// streamLimit has the limits of one stream; 0 is none.
type streamLimit struct{ maxAge, sendTimeout time.Duration }

// streamLimits is the compiled form of StreamLimitConfig.
type streamLimits struct {
	deflt streamLimit
	rules methodRules[streamLimit]
}

func newStreamLimits(cfg *StreamLimitConfig) (*streamLimits, error) {
	parse := func(maxAge, sendTimeout string, deflt streamLimit) (l streamLimit, err error) {
		l = deflt
		if maxAge != "" {
			if l.maxAge, err = parseTimeout(maxAge); err != nil {
				return l, fmt.Errorf("maxAge: %w", err)
			}
		}
		if sendTimeout != "" {
			if l.sendTimeout, err = parseTimeout(sendTimeout); err != nil {
				return l, fmt.Errorf("sendTimeout: %w", err)
			}
		}
		return l, nil
	}
	l := &streamLimits{}
	var err error
	if l.deflt, err = parse(cfg.MaxAge, cfg.SendTimeout, streamLimit{}); err != nil {
		return nil, fmt.Errorf("streamLimits.%w", err)
	}
	for i, r := range cfg.Rules {
		limit, err := parse(r.MaxAge, r.SendTimeout, l.deflt)
		if err == nil {
			err = l.rules.add(r.Match, limit)
		}
		if err != nil {
			return nil, fmt.Errorf("streamLimits.rules[%d]: %w", i, err)
		}
	}
	return l, nil
}

// forMethod returns the limits of a method.
func (l *streamLimits) forMethod(fullMethod string) streamLimit {
	limit, ok := l.rules.find(fullMethod)
	if !ok {
		limit = l.deflt
		if fullMethod == healthpb.Health_Watch_FullMethodName {
			limit.maxAge = 0 // a client whose watch ends takes the server for unhealthy
		}
	}
	return limit
}

// streamLimits returns the limits, nil without any. NewServer builds them.
func (o *options) streamLimits() *streamLimits {
	p := &o.platform
	if p.streamLimits == nil || p.compiledStreamLimits != nil {
		return p.compiledStreamLimits
	}
	var err error
	if p.compiledStreamLimits, err = newStreamLimits(p.streamLimits); err != nil {
		log.Action("grpcmux.Config").Fatal("%v", err)
	}
	return p.compiledStreamLimits
}

// limitedStream is an open stream with limits, whatever its protocol.
type limitedStream struct {
	limit   streamLimit
	expires time.Time       // zero without a maximum age
	ctx     context.Context // the handler's
	cancel  context.CancelCauseFunc
	// over ends at a limit only, and before ctx does: what a handler sends when
	// the server drains still goes out.
	over    context.Context
	endOver context.CancelCauseFunc
	conn    *connection
	wake    func() // wakes a handler that waits for the next message
}

func newLimitedStream(ctx context.Context, limit streamLimit) *limitedStream {
	s := &limitedStream{limit: limit, conn: connectionOf(ctx), wake: func() {}}
	if limit.maxAge > 0 {
		s.expires = time.Now().Add(limit.maxAge)
	}
	s.over, s.endOver = context.WithCancelCause(context.WithoutCancel(ctx))
	s.ctx, s.cancel = context.WithCancelCause(ctx)
	return s
}

// run runs the handler of the stream.
func (s *limitedStream) run(handler func() error) error {
	defer s.cancel(nil)
	defer s.endOver(nil)
	defer s.conn.release()
	if s.limit.maxAge > 0 {
		expired := time.AfterFunc(s.limit.maxAge, func() { s.end(ErrStreamExpired) })
		defer expired.Stop()
	}
	err := handler()
	if !errors.Is(context.Cause(s.over), ErrStreamStalled) {
		s.conn.writeUntil(time.Now().Add(s.patience())) // for the end of the stream
	}
	if end := endOf(s.over); end != nil {
		return caller.EndedByServer(s.ctx, end, err)
	}
	return err
}

// end ends the stream. The first cause counts.
func (s *limitedStream) end(cause error) {
	s.endOver(cause)
	s.cancel(cause)
	s.wake()
}

// patience is how long a message, or the end of the stream, may wait for the
// client: the send timeout, and without one as long as the stream lasts.
func (s *limitedStream) patience() time.Duration {
	if s.limit.sendTimeout > 0 {
		return s.limit.sendTimeout
	}
	return max(0, time.Until(s.expires)) + lastWords
}

// send sends one message. When a limit has ended the stream it returns the
// status of that, and the context of the handler has the cause.
func (s *limitedStream) send(message func() error) error {
	if endOf(s.over) == nil {
		stalled := time.AfterFunc(s.patience(), func() {
			s.end(ErrStreamStalled)
			s.conn.writeUntil(time.Now())
		})
		defer stalled.Stop()
		if err := message(); err == nil || endOf(s.over) == nil {
			return err
		}
	}
	<-s.ctx.Done()
	return endOf(s.over)
}

func limitStreamInterceptor(limits *streamLimits) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		limit := limits.forMethod(info.FullMethod)
		if limit == (streamLimit{}) {
			return handler(srv, ss)
		}
		s := newLimitedStream(ss.Context(), limit)
		return s.run(func() error { return handler(srv, &limitedServerStream{ServerStream: ss, limited: s}) })
	}
}

// limitedServerStream is a limitedStream over gRPC, where nothing interrupts
// a RecvMsg or SendMsg that waits (see untilEnd).
type limitedServerStream struct {
	grpc.ServerStream
	limited *limitedStream
}

func (s *limitedServerStream) Context() context.Context { return s.limited.ctx }

func (s *limitedServerStream) RecvMsg(m any) error {
	return untilEnd(s.limited.ctx, func() error { return s.ServerStream.RecvMsg(m) })
}

func (s *limitedServerStream) SendMsg(m any) error {
	return s.limited.send(func() error {
		return untilEnd(s.limited.over, func() error { return s.ServerStream.SendMsg(m) })
	})
}

// limitConnectInterceptor is limitStreamInterceptor for the streaming
// procedures of the connect-go server on the HTTP port.
func limitConnectInterceptor(limits *streamLimits) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			limit := limits.forMethod(spec.Procedure)
			if spec.StreamType == connect.StreamTypeUnary || limit == (streamLimit{}) {
				return next(ctx, spec, stream)
			}
			s := newLimitedStream(ctx, limit)
			in := newEndableStream(s.ctx, stream, s.conn)
			s.wake = in.wake
			return s.run(func() error { return next(s.ctx, spec, &limitedConnectStream{endableStream: in, limited: s}) })
		}
	}
}

// limitedConnectStream is a limitedStream over HTTP, where the deadlines of
// the connection interrupt what waits.
type limitedConnectStream struct {
	*endableStream
	limited *limitedStream
}

func (s *limitedConnectStream) Send(msg any) error {
	err := s.limited.send(func() error { return s.ServerStream.Send(msg) })
	if end := endOf(s.limited.over); end != nil && err != nil {
		return statusToConnect(end)
	}
	return err
}
