package grpcmux

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// panickingThings is a thingService that panics in every method.
type panickingThings struct{}

func (panickingThings) unary(context.Context, *pbhealth.HealthCheckRequest) (*pbhealth.HealthCheckResponse, error) {
	panic("boom")
}

func (panickingThings) watch(*pbhealth.HealthCheckRequest, grpc.ServerStream) error { panic("boom") }

// A caller learns that the call failed, on every protocol, and what the
// handler panicked with only where the server says so. The log has it always.
func TestPanicValueStaysInTheLog(t *testing.T) {
	for _, tt := range []struct {
		name    string
		opts    []Option
		details bool
	}{
		{"default", nil, false},
		{"without interceptors", []Option{WithoutHTTPInterceptors()}, false},
		{"details", []Option{WithPanicDetails()}, true},
		{"details, without interceptors", []Option{WithConfig(&Config{PanicDetails: true, DisableHTTPInterceptors: true})}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := captureLogs(t)
			s := newTestServer(t, append([]Option{WithREST()}, tt.opts...)...)
			RegisterConnectService(s, &testServiceDesc, &testService{})
			s.RegisterService(&thingServiceDesc, panickingThings{})
			s.Handle("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
			runTestServer(t, s)

			said := map[string]string{}
			for name, in := range map[string][2]string{
				"connect": {testCheckPath, `{"service": "panic"}`}, "rest": {"/rt/v1/things/a:act", "{}"}, "a route": {"/boom", ""},
			} {
				resp, text := restDo(t, s, http.MethodPost, in[0], in[1])
				if said[name] = text; resp.StatusCode != http.StatusInternalServerError {
					t.Errorf("%s: HTTP %d", name, resp.StatusCode)
				}
			}
			_, said["rest stream"] = restDo(t, s, http.MethodGet, "/rt/v1/things/a:watch", "")

			cc, err := grpc.NewClient(s.opts.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cc.Close() }()
			err = cc.Invoke(t.Context(), "/"+restTestService+"/Act", &pbhealth.HealthCheckRequest{}, &pbhealth.HealthCheckResponse{})
			if said["gRPC"] = err.Error(); status.Code(err) != codes.Internal {
				t.Errorf("gRPC: %v", err)
			}

			for name, text := range said {
				if strings.Contains(text, "boom") != tt.details || strings.Contains(text, "internal error") == tt.details {
					t.Errorf("%s: %s", name, text)
				}
			}
			logged := func() (n int) {
				for _, line := range lines() {
					if strings.Contains(fmt.Sprint(line), "boom") {
						n++
					}
				}
				return n
			}
			if !eventually(func() bool { return logged() >= len(said) }) {
				t.Errorf("%d lines of the log have the value, want one for each of the %d calls: %v", logged(), len(said), lines())
			}
		})
	}
}
