package caller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTimeout(t *testing.T) {
	const connect, grpc = "Connect-Timeout-Ms", "Grpc-Timeout"
	for _, tt := range []struct {
		header, value string
		want          time.Duration
	}{
		{connect, "250", 250 * time.Millisecond},
		{connect, "9999999999", 9999999999 * time.Millisecond},
		{grpc, "2H", 2 * time.Hour},
		{grpc, "3M", 3 * time.Minute},
		{grpc, "4S", 4 * time.Second},
		{grpc, "5m", 5 * time.Millisecond},
		{grpc, "6u", 6 * time.Microsecond},
		{grpc, "7n", 7},
		// None that anybody could wait for, and none at all.
		{grpc, "99999999H", 0},
		{connect, "99999999999999999999", 0},
		{connect, "0", 0},
		{connect, "-1", 0},
		{connect, "1s", 0},
		{grpc, "0m", 0},
		{grpc, "-1m", 0},
		{grpc, "10", 0},
		{grpc, "m", 0},
		{grpc, "", 0},
	} {
		if got := timeout(http.Header{tt.header: {tt.value}}); got != tt.want {
			t.Errorf("%s: %q is %s, want %s", tt.header, tt.value, got, tt.want)
		}
	}
	if got := timeout(http.Header{}); got != 0 {
		t.Errorf("no header is %s", got)
	}
}

// endings are the calls of the tests: a caller that waits, one that leaves
// after a second, one whose deadline is then, and one that leaves although it
// has more time.
var endings = map[string]struct {
	timeout string
	leaves  bool
	code    codes.Code
	status  int
}{
	"waits":                      {"", false, codes.OK, 0},
	"waits, and has time":        {"2S", false, codes.OK, 0},
	"gone":                       {"", true, codes.Canceled, 499},
	"gone before its deadline":   {"2S", true, codes.Canceled, 499},
	"late":                       {"1S", false, codes.DeadlineExceeded, 504},
	"late, and gone with that":   {"1S", true, codes.DeadlineExceeded, 504},
	"late by a millisecond only": {"999m", false, codes.DeadlineExceeded, 504},
}

// each runs a test for every ending, on a context of the gRPC transport and on
// one of the HTTP server. The deadline of the one is that of the context, the
// other has it in the header. end lets the call run for its second.
func each(t *testing.T, test func(t *testing.T, ctx context.Context, end func(), code codes.Code, httpStatus int)) {
	for name, e := range endings {
		for _, transport := range []string{"gRPC", "HTTP"} {
			t.Run(name+" on "+transport, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, leave := context.WithCancel(t.Context())
					defer leave()
					header := http.Header{}
					if e.timeout != "" {
						header.Set("Grpc-Timeout", e.timeout)
					}
					if transport == "HTTP" {
						r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
						r.Header = header
						ctx = NewRequest(r).Context()
					} else {
						if d := timeout(header); d > 0 {
							var cancel func()
							ctx, cancel = context.WithTimeout(ctx, d)
							defer cancel()
						}
						ctx = NewContext(ctx)
					}
					test(t, ctx, func() {
						time.Sleep(time.Second)
						if e.leaves {
							leave()
						}
						synctest.Wait()
					}, e.code, e.status)
				})
			})
		}
	}
}

func TestOutcome(t *testing.T) {
	broken := map[string]error{
		"no status":   errors.New("connection reset"),
		"canceled":    fmt.Errorf("find: %w", context.Canceled),
		"late":        fmt.Errorf("find: %w", context.DeadlineExceeded),
		"internal":    status.Error(codes.Internal, "no answer"),
		"wrapped":     fmt.Errorf("find: %w", status.Error(codes.Unavailable, "no answer")),
		"not found":   status.Error(codes.NotFound, "no such thing"),
		"custom code": status.Error(4001, "captcha required"),
	}
	refused := map[string]error{
		"unauthenticated":   status.Error(codes.Unauthenticated, "no"),
		"permission denied": status.Error(codes.PermissionDenied, "no"),
		"over its limit":    status.Error(codes.ResourceExhausted, "no"),
	}
	each(t, func(t *testing.T, ctx context.Context, end func(), code codes.Code, _ int) {
		// A context that the server derives, and ends, is not the caller's.
		derived, cancel := context.WithCancel(ctx)
		cancel()
		for name, err := range broken {
			if got := Outcome(derived, err); !errors.Is(got, err) {
				t.Errorf("%s, while the caller waits: %v", name, got)
			}
		}
		end()
		for name, err := range broken {
			got := Outcome(derived, err)
			if code == codes.OK {
				if !errors.Is(got, err) {
					t.Errorf("%s: %v, want it unchanged", name, got)
				}
				continue
			}
			if st := status.Convert(got); st.Code() != code || st.Message() != status.Convert(err).Message() {
				t.Errorf("%s: %v, want %s with its message", name, got, code)
			}
		}
		for name, err := range refused {
			if got := Outcome(ctx, err); !errors.Is(got, err) {
				t.Errorf("%s: %v, want it unchanged", name, got)
			}
		}
		if err := Outcome(ctx, nil); err != nil {
			t.Errorf("success: %v", err)
		}
		Panicked(derived)
		if got := Outcome(ctx, broken["internal"]); !errors.Is(got, broken["internal"]) {
			t.Errorf("panic: %v, want it unchanged", got)
		}
	})
}

// The end that the server gives a call is its end, also when the caller goes
// because of it. A success stays one, and so does a panic.
func TestEndedByServer(t *testing.T) {
	end := status.Error(codes.Aborted, "too old")
	broken := status.Error(codes.Internal, "no answer")
	for _, tt := range []struct {
		name      string
		err, want error
		panicked  bool
	}{
		{name: "failed", err: broken, want: end},
		{name: "succeeded"},
		{name: "panicked", err: broken, want: broken, panicked: true},
	} {
		ctx, leave := context.WithCancel(t.Context())
		ctx = NewContext(ctx)
		if tt.panicked {
			Panicked(ctx)
		}
		got := EndedByServer(ctx, end, tt.err)
		leave()
		if got = Outcome(ctx, got); !errors.Is(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if got := EndedByServer(t.Context(), end, broken); !errors.Is(got, end) {
		t.Errorf("without a caller: %v, want %v", got, end)
	}
}

func TestHTTPStatus(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, end func(), code codes.Code, want int) {
		end()
		gone := from(ctx).ctx.Err() != nil
		for _, sent := range []int{400, 404, 499, 500, 502, 503, 504} {
			logged, theirs := HTTPStatus(ctx, sent)
			// A caller that is still there has received what was sent.
			its := code != codes.OK && (gone || sent == want)
			if theirs != its || its && logged != want || !its && logged != sent {
				t.Errorf("%d is logged as %d (%t), want %d (%t)", sent, logged, theirs, want, its)
			}
		}
		unchanged := func(why string, sent int) {
			if logged, theirs := HTTPStatus(ctx, sent); logged != sent || theirs {
				t.Errorf("%s: %d is logged as %d", why, sent, logged)
			}
		}
		for _, sent := range []int{101, 200, 304} {
			unchanged("no error", sent)
		}
		for _, sent := range []int{401, 403, 429} {
			unchanged("refused", sent)
		}
		Panicked(ctx)
		unchanged("panic", 500)
	})
}

// Whoever asks first says who the caller is, and without it nothing is known.
func TestContext(t *testing.T) {
	ctx, leave := context.WithCancel(t.Context())
	leave()
	err := errors.New("broken")
	Panicked(ctx)
	if got := Outcome(ctx, err); !errors.Is(got, err) {
		t.Errorf("without a caller: %v", got)
	}

	r := NewRequest(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))
	if ctx := NewContext(r.Context()); ctx != r.Context() {
		t.Error("the caller of the request is replaced")
	}

	// The context of a request that becomes a WebSocket says nothing.
	r = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Header.Set("Upgrade", "WebSocket")
	if NewRequest(r) != r {
		t.Error("a WebSocket has a caller before its handler knows it")
	}
}
