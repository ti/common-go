package grpcmux

import (
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ti/common-go/log"
)

// The google.rpc.ErrorInfo of a request body the server does not take.
const (
	// BodyLimitDomain is its domain.
	BodyLimitDomain = "bodylimit"
	// ReasonBodyTooLarge: the body is larger than the method takes. The same
	// request fails again. The metadata has the limit in bytes ("limit").
	ReasonBodyTooLarge = "REQUEST_BODY_TOO_LARGE"
	// ReasonBodyNoRoom: the bodies of other calls take what there is for all
	// of them ([InFlightBodies]). The same request may succeed a moment later.
	ReasonBodyNoRoom = "REQUEST_BODY_NO_ROOM"
)

// BodyLimitConfig is the configuration form of [WithBodyLimits].
type BodyLimitConfig struct {
	// NoAuthBytes is the largest body of a method that is exempt from
	// authentication ([WithNoAuthMethods], [WithNoAuthPrefixes]) and so open
	// to everybody. 0 means the limit of the other methods, but at most
	// InFlight.FreeBytes when InFlight is set: calls without authentication
	// then take no place from the others.
	NoAuthBytes int64 `yaml:"noAuthBytes"`
	// Rules set the limit of single methods; the most specific match wins,
	// whatever the order.
	Rules []BodyLimitRule `yaml:"rules"`
	// InFlight bounds what the bodies of all calls take together. Unset, a
	// body has a limit and their number has none.
	InFlight *InFlightBodies `yaml:"inFlight"`
}

// BodyLimitRule is the limit of the methods that match.
type BodyLimitRule struct {
	// Match is a full method ("/pkg.Service/Method") or a whole service
	// ("/pkg.Service/*"). For a route that is no RPC (Handle, HandleFunc) it
	// is the URL path; such a route has no limit unless a rule names it, and
	// then it is one for the whole body. A route of generated gateway code
	// has the limit of its method, or the one of a rule that names its path.
	// "/*" is everything the server serves.
	Match string `yaml:"match"`
	// Bytes is the largest body; 0 means [WithMaxRequestBodyBytes].
	Bytes int64 `yaml:"bytes"`
	// Upload marks methods whose messages carry a file and little else. They
	// are counted apart from the others; see [InFlightBodies].
	Upload bool `yaml:"upload"`
}

// WithBodyLimits limits request bodies on the HTTP port per method, and what
// the bodies of all calls take together (the bodyLimits key of [Config]):
//
//	grpcmux.WithBodyLimits(grpcmux.BodyLimitConfig{
//	    NoAuthBytes: 16 << 10,
//	    Rules: []grpcmux.BodyLimitRule{
//	        {Match: "/file.v1.FileService/Upload", Bytes: 16 << 20, Upload: true},
//	    },
//	})
//
// A rule wins over NoAuthBytes, and both win over [WithMaxRequestBodyBytes],
// the limit of every other method. The limit holds for each message: for the
// body of a unary call, packed as well as unpacked, and for every single
// message of a stream. A larger one fails with RESOURCE_EXHAUSTED, carrying a
// google.rpc.ErrorInfo with [ReasonBodyTooLarge] where this package reads the
// body.
//
// Without InFlight that is all there is to it. The gRPC port is not affected:
// it takes gRPC's own limit, 4 MiB for a message (grpc.MaxRecvMsgSize with
// [WithGRPCServerOption]).
func WithBodyLimits(cfg BodyLimitConfig) Option {
	return func(o *options) {
		o.platform.bodyLimits = &cfg
	}
}

// bodyLimits says how large the body of a request may be.
type bodyLimits struct {
	max    int64 // of a method no rule names
	noAuth int64 // of a method exempt from authentication; 0: max
	exempt func(path string) bool
	rules  methodRules[BodyLimitRule]
	flight *bodyFlight // nil: bodies are not counted
}

func newBodyLimits(o *options) (*bodyLimits, error) {
	l := &bodyLimits{max: o.maxRequestBodyBytes, exempt: o.isOpen}
	cfg := o.platform.bodyLimits
	if cfg == nil {
		return l, nil
	}
	if cfg.NoAuthBytes < 0 {
		return nil, fmt.Errorf("bodyLimits.noAuthBytes: %d is negative", cfg.NoAuthBytes)
	}
	l.noAuth = cfg.NoAuthBytes
	for i, r := range cfg.Rules {
		switch {
		case r.Bytes < 0:
			return nil, fmt.Errorf("bodyLimits.rules[%d]: %d bytes is negative", i, r.Bytes)
		case r.Bytes == 0:
			r.Bytes = l.max
		}
		if err := l.rules.add(r.Match, r); err != nil {
			return nil, fmt.Errorf("bodyLimits.rules[%d]: %w", i, err)
		}
	}
	flight, err := newBodyFlight(cfg.InFlight)
	if err != nil {
		return nil, fmt.Errorf("bodyLimits.inFlight.%w", err)
	}
	if flight == nil {
		return l, nil
	}
	l.flight = flight
	if l.noAuth == 0 {
		l.noAuth = min(l.max, flight.free)
	}
	rules := []BodyLimitRule{{Bytes: l.max}, {Bytes: l.noAuth}}
	for _, r := range l.rules {
		rules = append(rules, r.value)
	}
	for _, r := range rules {
		if err := flight.admits(r); err != nil {
			return nil, fmt.Errorf("bodyLimits: %w", err)
		}
	}
	return l, nil
}

// bodyLimits builds the limits once per server.
func (o *options) bodyLimits() *bodyLimits {
	l, err := newBodyLimits(o)
	if err != nil {
		// A limit that silently is another one is worse than not starting.
		log.Action("grpcmux.Config").Fatal("%v", err)
	}
	return l
}

// isOpen reports whether everybody may call a full method or HTTP path: what
// is exempt from authentication, and the probes, which are served before it.
func (o *options) isOpen(path string) bool {
	return probePaths[path] || path == pbhealth.Health_Check_FullMethodName || o.noAuth(path)
}

// of returns the rule of a method that is called under a path, which is the
// full method itself but for REST.
func (l *bodyLimits) of(fullMethod, path string) BodyLimitRule {
	if rule, ok := l.rules.find(fullMethod); ok {
		return rule
	}
	if l.noAuth > 0 && (l.exempt(fullMethod) || l.exempt(path)) {
		return BodyLimitRule{Bytes: l.noAuth}
	}
	return BodyLimitRule{Bytes: l.max}
}

// limitGenerated gives the request of a generated gateway handler the limit of
// its method. It is an annotator of the gateway mux: such a handler has it
// called before it reads the body, one that is written by hand does not, unless
// it calls runtime.AnnotateContext too. When a rule names the URL path,
// limitBodies has set that limit already. A client stream has none: it is any
// number of messages in one body.
func (s *Server) limitGenerated(ctx context.Context, r *http.Request) metadata.MD {
	fullMethod, _ := runtime.RPCMethod(ctx)
	if _, named := s.bodies.rules.find(r.URL.Path); named || s.isRPC(r) || r.Body == nil {
		return nil
	}
	service, method, _ := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	if md, ok := methodDescriptor(service, method).(protoreflect.MethodDescriptor); ok && md.IsStreamingClient() {
		return nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, s.bodies.of(fullMethod, r.URL.Path).Bytes)
	return nil
}

// receiveBody reads the body of a call with one message. declared is the
// length the request gives, -1 when it gives none.
func receiveBody(body io.Reader, declared, limit int64, gzipped bool) ([]byte, *status.Status) {
	if declared > limit {
		return nil, bodyTooLarge(limit)
	}
	b, err := io.ReadAll(limitedBody(body, limit, gzipped))
	if err != nil {
		return nil, bodyStatus(err)
	}
	return b, nil
}

// limitedBody reads a body that fails beyond limit bytes. A gzip body is
// unpacked while it arrives, so its packed form is not kept beside the other
// one, and both have the limit: few bytes can unpack to very many, and many
// to none.
func limitedBody(body io.Reader, limit int64, gzipped bool) io.Reader {
	r := http.MaxBytesReader(nil, io.NopCloser(body), limit)
	if gzipped {
		r = http.MaxBytesReader(nil, io.NopCloser(&gunzipReader{src: r}), limit)
	}
	return r
}

// gunzipReader unpacks a gzip body. Nothing is read before the first Read,
// and an empty body is an empty message.
type gunzipReader struct {
	src io.Reader
	zr  *gzip.Reader
}

func (g *gunzipReader) Read(p []byte) (int, error) {
	if g.zr == nil {
		zr, err := gzip.NewReader(g.src)
		if err != nil {
			return 0, gzipError(err)
		}
		g.zr = zr
	}
	n, err := g.zr.Read(p)
	return n, gzipError(err)
}

// gzipError gives an error about the gzip data the status of a malformed
// request; an error of the connection stays what it is.
func gzipError(err error) error {
	_, corrupt := errors.AsType[flate.CorruptInputError](err)
	if corrupt || errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &bodyError{st: status.New(codes.InvalidArgument, "invalid gzip body: "+err.Error())}
	}
	return err
}

// bodyError is why a request body cannot be read, in the forms the handlers
// behind it look for: a gRPC status, the *connect.Error connect-go passes on
// as it is, and the *http.MaxBytesError of net/http.
type bodyError struct {
	st       *status.Status
	tooLarge *http.MaxBytesError
}

func (e *bodyError) Error() string { return e.st.Message() }

func (e *bodyError) GRPCStatus() *status.Status { return e.st }

func (e *bodyError) Unwrap() []error {
	errs := []error{statusToConnect(e.st.Err())}
	if e.tooLarge != nil {
		errs = append(errs, e.tooLarge)
	}
	return errs
}

// bodyStatus is the status of a call whose body cannot be read. An error that
// says itself what it means, one of a middleware included, is passed on.
func bodyStatus(err error) *status.Status {
	if e, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return bodyTooLarge(e.Limit)
	}
	if st, ok := status.FromError(err); ok {
		return st
	}
	if e, ok := errors.AsType[*connect.Error](err); ok {
		return status.Convert(connectToStatus(e))
	}
	return status.New(codes.InvalidArgument, "failed to read request body: "+err.Error())
}

func bodyTooLarge(limit int64) *status.Status {
	return detailedStatus(codes.ResourceExhausted, fmt.Sprintf("request body larger than %d bytes", limit),
		&errdetails.ErrorInfo{
			Reason: ReasonBodyTooLarge, Domain: BodyLimitDomain,
			Metadata: map[string]string{"limit": strconv.FormatInt(limit, 10)},
		})
}

func detailedStatus(code codes.Code, msg string, details ...protoadapt.MessageV1) *status.Status {
	st := status.New(code, msg)
	if detailed, err := st.WithDetails(details...); err == nil {
		return detailed
	}
	return st
}
