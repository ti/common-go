package oidc

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// body is an answer that begins with start, goes on with fill and counts what is
// read of it. It fails at 8 MiB: a client without a limit ends there and not at
// the end of the memory.
type body struct {
	start string
	fill  byte
	read  int
}

func (b *body) Read(p []byte) (int, error) {
	if b.read > 8<<20 {
		return 0, errors.New("read more than 8 MiB")
	}
	n := copy(p, b.start)
	b.start = b.start[n:]
	for i := n; i < len(p); i++ {
		p[i] = b.fill
	}
	b.read += len(p)
	return len(p), nil
}

func (b *body) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(b)}, nil
}

// A discovery document and a JWKS have the limit of a token answer.
func TestAnswerWithoutAnEnd(t *testing.T) {
	const issuer = "https://issuer.invalid"
	for _, tt := range []struct {
		name  string
		fetch func(t *testing.T, client *http.Client) error
		start string
		fill  byte
	}{
		{"discovery, a text", fetchDocument, `{"issuer":"`, 'x'},
		{"discovery, spaces", fetchDocument, `{"issuer":"` + issuer + `"`, ' '},
		{"JWKS, a text", fetchKeys, `{"keys":[{"kid":"`, 'x'},
		{"JWKS, spaces", fetchKeys, `{"keys":[`, ' '},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := &body{start: tt.start, fill: tt.fill}
			err := tt.fetch(t, &http.Client{Transport: b})
			if err == nil || !strings.Contains(err.Error(), "more than 1048576 bytes") {
				t.Errorf("err = %v, want one that names the limit", err)
			}
			if b.read > maxResponse+1 {
				t.Errorf("%d bytes were read, want at most one more than %d", b.read, maxResponse)
			}
		})
	}
}

func fetchDocument(t *testing.T, client *http.Client) error {
	_, err := fetchDiscovery(t.Context(), client, "https://issuer.invalid")
	return err
}

func fetchKeys(t *testing.T, client *http.Client) error {
	p := &Provider{opts: defaultOptions()}
	p.opts.httpClient = client
	p.discovery.Store(&discoveryState{doc: Discovery{JwksURI: "https://issuer.invalid/jwks"}})
	_, err := p.fetchJWKS(t.Context())
	return err
}

// The limit itself is allowed.
func TestAnswerAtTheLimit(t *testing.T) {
	const start, end = `{"issuer":"https://issuer.invalid"`, `}`
	b := &body{start: start + strings.Repeat(" ", maxResponse-len(start)-len(end)) + end}
	if err := fetchDocument(t, &http.Client{Transport: b}); err != nil {
		t.Fatal(err)
	}
}
