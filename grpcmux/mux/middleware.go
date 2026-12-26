package mux

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/grpclog"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// WriteHTTPErrorResponse set HTTP status code and write error description to the body.
func WriteHTTPErrorResponse(w http.ResponseWriter, r *http.Request, err error) {
	WriteHTTPErrorResponseWithMarshaler(w, err, defaultOptions.errorMarshaler, defaultOptions.newErrorBody)
}

// WriteHTTPErrorResponseWithMarshaler set HTTP status code and write error description to the body.
// The details are rendered as the package defaults say (see
// [WithTypedErrorDetails] and [SetDefaultOptions]).
func WriteHTTPErrorResponseWithMarshaler(w http.ResponseWriter, err error, marshaler runtime.Marshaler,
	newErrorBody func(grpcStatus *status.Status, statusCodeStr string) proto.Message,
) {
	writeHTTPError(w, err, marshaler, newErrorBody, defaultOptions.typedErrorDetails)
}

func writeHTTPError(w http.ResponseWriter, err error, marshaler runtime.Marshaler,
	newErrorBody func(grpcStatus *status.Status, statusCodeStr string) proto.Message, typedDetails bool,
) {
	s, ok := status.FromError(err)
	if !ok {
		s = status.New(codes.Unknown, err.Error())
	}
	if marshaler == nil {
		marshaler = defaultOptions.errorMarshaler
	}
	buf, merr := newErrorBytes(s, marshaler, newErrorBody, typedDetails)
	if merr != nil {
		w.WriteHeader(http.StatusInternalServerError)
		if _, err := io.WriteString(w, getFallback(false)); err != nil {
			grpclog.Infof("Failed to write response: %v", err)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(codeToStatus(s.Code()))
	_, _ = w.Write(buf)
}

func newErrorBytes(s *status.Status, marshaler runtime.Marshaler,
	newErrorBody func(grpcStatus *status.Status, statusCodeStr string) proto.Message, typedDetails bool,
) ([]byte, error) {
	errorCodeStr := codeToError(s.Code())
	body := newErrorBody(s, errorCodeStr)
	buf, merr := marshaler.Marshal(body)
	if merr != nil {
		return nil, merr
	}
	// By default a detail is the bare JSON of its message, and a detail
	// with no set fields ("{}") is left out: the wire format existing clients
	// were written against. With typed details each one is
	// google.protobuf.Any JSON, the message's fields plus "@type", so a
	// client can tell an ErrorInfo from a RetryInfo (the Connect error body
	// names the type too), and none is left out for being empty. Either way
	// a detail whose type is not linked into the binary cannot be rendered
	// and is skipped.
	var detailsJSON [][]byte
	if typedDetails {
		for _, d := range s.Proto().GetDetails() {
			if b, err := marshaler.Marshal(d); err == nil && len(b) > 2 {
				detailsJSON = append(detailsJSON, b)
			}
		}
	} else {
		for _, v := range s.Details() {
			if b, err := marshaler.Marshal(v); err == nil && len(b) > 2 {
				detailsJSON = append(detailsJSON, b)
			}
		}
	}
	if len(detailsJSON) > 0 {
		buf = buf[0 : len(buf)-1]
		buf = append(buf, []byte(`,"details":[`)...)
		details := bytes.Join(detailsJSON, []byte(","))
		buf = append(buf, details...)
		buf = append(buf, []byte(`]}`)...)
	}
	return buf, nil
}

// connectError is the body of an error of a unary call in the Connect protocol.
// https://connectrpc.com/docs/protocol/#error-end-stream
type connectError struct {
	Code    string               `json:"code"`
	Message string               `json:"message,omitempty"`
	Details []connectErrorDetail `json:"details,omitempty"`
}

type connectErrorDetail struct {
	Type  string `json:"type"`
	Value string `json:"value"` // base64 (standard, unpadded) of the serialized message
}

// WriteConnectError answers a unary Connect call with an error. The body is
// always JSON, also for binary requests. The code and the HTTP status come from
// [CodeToError] and [CodeToHTTPStatus], so codes registered with
// [RegisterErrorCodes] keep their names and statuses.
func WriteConnectError(w http.ResponseWriter, st *status.Status) {
	body := connectError{Code: codeToError(st.Code()), Message: st.Message()}
	for _, d := range st.Proto().GetDetails() {
		body.Details = append(body.Details, connectErrorDetail{
			Type:  strings.TrimPrefix(d.GetTypeUrl(), "type.googleapis.com/"),
			Value: base64.RawStdEncoding.EncodeToString(d.GetValue()),
		})
	}
	b, err := json.Marshal(body)
	if err != nil {
		b = []byte(`{"code":"internal","message":"failed to marshal error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(codeToStatus(st.Code()))
	_, _ = w.Write(b)
}

// protocolErrorWriter writes errors in the Connect streaming, gRPC and
// gRPC-Web wire formats.
var protocolErrorWriter = connecthttp.NewErrorWriter()

// isRPCProtocolRequest reports whether r is unambiguously an RPC protocol
// request that cannot read a plain HTTP error: a Connect stream, gRPC or
// gRPC-Web. For a unary Connect call see isConnectUnary.
func isRPCProtocolRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.HasPrefix(ct, "application/grpc") || strings.HasPrefix(ct, "application/connect+")
}

// isConnectUnary reports whether the client of a unary call says that it speaks
// Connect, as generated clients do: with a header on a POST, in the query of a
// GET. The body and the path of such a call are those of any other request with
// JSON or protobuf, so a client that does not say it may read either form.
func isConnectUnary(r *http.Request) bool {
	if r.Method == http.MethodGet {
		return r.URL.Query().Get("connect") == "v1"
	}
	return r.Method == http.MethodPost && r.Header.Get("Connect-Protocol-Version") != ""
}

// writeError answers a request the middleware rejects and returns the HTTP
// status it wrote.
func (o *options) writeError(w http.ResponseWriter, r *http.Request, err error) int {
	st := convertErrorToStatus(err)
	switch {
	case o.protocolErrors && isRPCProtocolRequest(r):
		if werr := protocolErrorWriter.Write(w, r, toConnectError(err)); werr != nil {
			grpclog.Infof("Failed to write response: %v", werr)
		}
		return http.StatusOK
	case o.protocolErrors && isConnectUnary(r):
		WriteConnectError(w, st)
	default:
		writeHTTPError(w, err, o.errorMarshaler, o.newErrorBody, o.typedErrorDetails)
	}
	return codeToStatus(st.Code())
}

// toConnectError converts a gRPC status error into a *connect.Error with the
// same code, message and details.
func toConnectError(err error) *connect.Error {
	st := convertErrorToStatus(err)
	cerr := connect.NewError(connect.Code(st.Code()), st.Message())
	for _, d := range st.Proto().GetDetails() {
		cerr = cerr.WithDetail(&connect.ErrorDetail{
			Type:  strings.TrimPrefix(d.GetTypeUrl(), "type.googleapis.com/"),
			Value: d.GetValue(),
		})
	}
	return cerr
}
