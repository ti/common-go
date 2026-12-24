package http

import (
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// countingBody is a body of x that counts what is read of it. It fails at 1 MiB:
// a client without a limit ends there and not at the end of the memory.
type countingBody struct{ read int }

func (b *countingBody) Read(p []byte) (int, error) {
	if b.read += len(p); b.read > 1<<20 {
		return 0, errors.New("read more than 1 MiB")
	}
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

// What is above maxResponse is an error of its own, and is not read.
func TestMaxResponse(t *testing.T) {
	const limit = 1000
	for _, tt := range []struct {
		name string
		size int // of the answer
		code int
		want error
	}{
		{"at the limit", limit, 200, nil},
		{"one more", limit + 1, 200, ErrResponseTooLarge},
		{"one more, with an error status", limit + 1, 404, ErrResponseTooLarge},
	} {
		for way, client := range map[string]func(rt http.RoundTripper) *HTTP{
			"URI": func(rt http.RoundTripper) *HTTP { return uriClient(t, "maxResponse=1000", rt) },
			"option": func(rt http.RoundTripper) *HTTP {
				return newTestClient(t, "http://users.invalid?metrics=false",
					WithHTTPClient(&http.Client{Transport: rt}), WithMaxResponse(limit))
			},
			"URI before the option": func(rt http.RoundTripper) *HTTP {
				return newTestClient(t, "http://users.invalid?metrics=false&maxResponse=1000",
					WithHTTPClient(&http.Client{Transport: rt}), WithMaxResponse(1))
			},
		} {
			t.Run(tt.name+"/"+way, func(t *testing.T) {
				rt := &attempts{answer: func(int, *http.Request) (*http.Response, error) {
					resp := answer(tt.code)
					resp.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", tt.size)))
					return resp, nil
				}}
				body := "before"
				err := client(rt).Request(t.Context(), http.MethodGet, "/", nil, nil, &body)
				if !errors.Is(err, tt.want) {
					t.Fatalf("err = %v, want %v", err, tt.want)
				}
				if tt.want == nil && len(body) != tt.size || tt.want != nil && body != "before" {
					t.Fatalf("the answer has %d bytes: %.20q", len(body), body)
				}
				if tt.code != http.StatusOK && status.Code(err) != codes.Code(tt.code) {
					t.Fatalf("status.Code = %d, want %d", status.Code(err), tt.code)
				}
			})
		}
	}
}

func TestMaxResponseEndless(t *testing.T) {
	body := &countingBody{}
	rt := &attempts{answer: func(int, *http.Request) (*http.Response, error) {
		resp := answer(200)
		resp.Body = io.NopCloser(body)
		return resp, nil
	}}
	err := uriClient(t, "try=2&maxResponse=1000", rt).Request(t.Context(), http.MethodGet, "/", nil, nil, nil)
	if !errors.Is(err, ErrResponseTooLarge) || rt.count() != 1 {
		t.Fatalf("err = %v after %d attempts", err, rt.count())
	}
	if body.read > 1001 {
		t.Fatalf("%d bytes were read, want at most 1001", body.read)
	}
}

// The bytes are those that are kept, not those that arrive.
func TestMaxResponseCountsDecompressed(t *testing.T) {
	var sent atomic.Int64
	srv, _ := countingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		var packed strings.Builder
		z := gzip.NewWriter(&packed)
		_, _ = io.WriteString(z, strings.Repeat("x", 100_000))
		_ = z.Close()
		sent.Store(int64(packed.Len()))
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = io.WriteString(w, packed.String())
	})
	err := newTestClient(t, srv.URL+"?maxResponse=50000").Request(t.Context(), http.MethodGet, "/", nil, nil, nil)
	if !errors.Is(err, ErrResponseTooLarge) || sent.Load() >= 50_000 {
		t.Fatalf("err = %v for an answer of %d bytes on the wire", err, sent.Load())
	}
}

// Off until it is set. HEAD has a length and no body.
func TestMaxResponseLeavesAlone(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 100_000))
	})
	for _, query := range []string{"", "?maxResponse=0", "?maxResponse=9223372036854775807"} {
		var body string
		err := newTestClient(t, srv.URL+query).Request(t.Context(), http.MethodGet, "/", nil, nil, &body)
		if err != nil || len(body) != 100_000 {
			t.Errorf("%q: err = %v, %d bytes", query, err, len(body))
		}
	}
	h := newTestClient(t, srv.URL+"?maxResponse=10")
	if err := h.Request(t.Context(), http.MethodHead, "/", nil, nil, nil); err != nil {
		t.Errorf("HEAD: %v", err)
	}
	var out strings.Builder
	if _, err := h.Download(t.Context(), "/", &out); err != nil || out.Len() != 100_000 {
		t.Errorf("Download: err = %v, %d bytes", err, out.Len())
	}
}

// A limit that is not understood is no limit, so the client is not made.
func TestMaxResponseNotValid(t *testing.T) {
	for _, v := range []string{"10MB", "-1", "99999999999999999999"} {
		if _, err := New(t.Context(), "http://users.invalid?maxResponse="+v); err == nil || !strings.Contains(err.Error(), "maxResponse") {
			t.Errorf("%s: err = %v, want one that names maxResponse", v, err)
		}
	}
	if _, err := New(t.Context(), "http://users.invalid", WithMaxResponse(-1)); err == nil {
		t.Error("a negative option: want an error")
	}
}
