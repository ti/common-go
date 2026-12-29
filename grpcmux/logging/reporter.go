package logging

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/ti/common-go/grpcmux/internal/logline"
	"github.com/ti/common-go/log"
	"github.com/ti/common-go/tools/ip"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type reporter struct {
	interceptors.CallMeta
	ctx      context.Context
	fields   logging.Fields // of every line of the call
	logger   logging.Logger
	decision *Decision
	opts     *options
	begins   sync.Once

	// The last message of each direction, as JSON. A stream is sent to while it is
	// received from, and a goroutine may still wait in it when its handler is done.
	mu                sync.Mutex
	request, response string
}

const (
	keyRequest  = "request"
	keyResponse = "response"
	keyDuration = "duration"
)

// PostCall writes the line of a call that has ended.
func (c *reporter) PostCall(err error, duration time.Duration) {
	fields := c.line(duration)
	errStatus := statusFromError(err)
	if errStatus.Code() > 0 {
		fields = append(fields,
			"code", int(errStatus.Code()),
			"error", errStatus.Message(),
		)
	}
	c.logger.Log(c.ctx, CodeToLevel(errStatus.Code()), "finished call", fields...)
}

// PostMsgSend takes a request of a client, or a response of a server.
func (c *reporter) PostMsgSend(payload any, err error, duration time.Duration) {
	if c.IsClient {
		c.begin(err, duration)
		c.keep(&c.request, c.decision.Request, payload, err)
	} else {
		c.keep(&c.response, c.decision.Response, payload, err)
	}
}

// PostMsgReceive takes a request at a server, or a response at a client.
func (c *reporter) PostMsgReceive(payload any, err error, duration time.Duration) {
	if !c.IsClient {
		c.keep(&c.request, c.decision.Request, payload, err)
		c.begin(err, duration)
	} else {
		c.keep(&c.response, c.decision.Response, payload, err)
	}
}

// keep puts a message in the place of the one before it, for a stream can have
// any number of them. What did not get through is none, and neither is the
// empty one with which a stream ends.
func (c *reporter) keep(last *string, isLogged bool, payload any, err error) {
	if !isLogged || err != nil {
		return
	}
	// Now, for whoever has the message may change it, or read the next one into it.
	body := c.opts.bodyEncoder.Encode(payload, c.decision.ClearData)
	c.mu.Lock()
	defer c.mu.Unlock()
	*last = body
}

// begin writes the line that says that a call has begun, with its first request.
func (c *reporter) begin(err error, duration time.Duration) {
	if !c.decision.Start {
		return
	}
	c.begins.Do(func() {
		if errors.Is(err, io.EOF) { // no request at all, which is no fault
			err = nil
		}
		c.logger.Log(c.ctx, CodeToLevel(status.Code(err)), "started call", c.line(duration)...)
	})
}

// line has what is known of a call by now.
func (c *reporter) line(duration time.Duration) logging.Fields {
	c.mu.Lock()
	defer c.mu.Unlock()
	fields := slices.Clip(c.fields) // each line has a copy
	if c.request != "" {
		fields = append(fields, keyRequest, c.request)
	}
	if c.response != "" {
		fields = append(fields, keyResponse, c.response)
	}
	return append(fields, keyDuration, float32(duration.Nanoseconds()/1000)/1000)
}

func reportable(logger logging.Logger, opts *options) interceptors.CommonReportableFunc {
	return func(ctx context.Context, c interceptors.CallMeta) (interceptors.Reporter, context.Context) {
		decision := opts.shouldLog(ctx, c)
		if !decision.Enable {
			return &ignoreReporter{}, ctx
		}
		ctx = log.NewOrFromContext(ctx, log.Default(false))
		kind := logging.KindClientFieldValue
		if !c.IsClient {
			kind = logging.KindServerFieldValue
			ctx = logline.NewContext(ctx)
		}
		fields := logging.ExtractFields(ctx)
		fields = append(fields, logging.Fields{
			"action", "/" + c.Service + "/" + c.Method,
			"protocol", "grpc/" + kind + "/" + string(c.Typ),
		}...)

		if !c.IsClient {
			if remotePeer, ok := peer.FromContext(ctx); ok {
				fields = append(fields, "peer", remotePeer.Addr.String())
			}
			// Set by grpcmux before this interceptor: the peer, or the client a
			// trusted proxy speaks for. Never a header taken at its word.
			if clientIP, ok := ip.ClientIPFromContext(ctx); ok {
				fields = append(fields, "ip", clientIP)
			}
		}
		// Correlate the access log line, and everything the handler logs
		// through the request logger, with the trace (the span is set by the
		// otelgrpc stats handler when the server runs WithTracing).
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() && !c.IsClient {
			log.Inject(ctx, map[string]any{"trace_id": sc.TraceID().String(), "span_id": sc.SpanID().String()})
		}
		if d, ok := ctx.Deadline(); ok {
			fields = append(fields, "deadline", d.Format(time.RFC3339))
		}
		return &reporter{
			CallMeta: c,
			ctx:      ctx,
			fields:   fields,
			logger:   logger,
			decision: decision,
			opts:     opts,
		}, logging.InjectFields(ctx, fields)
	}
}

// CodeToLevel is the level of the access log line of a call that ends with a code.
func CodeToLevel(code codes.Code) logging.Level {
	if code < 100 {
		switch code {
		case codes.OK, codes.Canceled, codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.ResourceExhausted,
			codes.FailedPrecondition, codes.Aborted, codes.OutOfRange, codes.PermissionDenied, codes.Unauthenticated:
			return logging.LevelInfo
		case codes.DeadlineExceeded, codes.Unavailable, codes.DataLoss, codes.Unimplemented:
			return logging.LevelWarn
		case codes.Unknown, codes.Internal:
			return logging.LevelError
		default:
			return logging.LevelWarn
		}
	}
	for code >= 10 {
		code /= 10
	}
	switch code {
	case statusOKPrefix:
		return logging.LevelInfo
	case statusBadRequestPrefix:
		return logging.LevelWarn
	default:
		return logging.LevelWarn
	}
}

func statusFromError(err error) *status.Status {
	if err == nil {
		return status.New(codes.OK, "")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.New(codes.DeadlineExceeded, err.Error())
	}
	if errors.Is(err, context.Canceled) {
		return status.New(codes.Canceled, err.Error())
	}
	return status.Convert(err)
}

const (
	statusOKPrefix         = 2
	statusBadRequestPrefix = 4
)

type ignoreReporter struct{}

func (i *ignoreReporter) PostCall(error, time.Duration) {}

func (i *ignoreReporter) PostMsgSend(any, error, time.Duration) {}

func (i *ignoreReporter) PostMsgReceive(any, error, time.Duration) {}
