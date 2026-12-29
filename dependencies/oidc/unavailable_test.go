package oidc

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// While an issuer that has changed its keys does not answer, nobody can say whether a token with a new one is good.
// Whoever has it comes again (503) and does not sign in anew (401). All other tokens hear what they always do.
func TestIssuerDoesNotAnswer(t *testing.T) {
	issuer := newCountingIssuer(t)
	now := time.Now()

	p, err := Open(t.Context(), issuer.uri("groups=admin"), WithHTTPClient(issuer.Client()), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}

	good := issuer.token(t, map[string]any{"groups": "admin"})
	denied := issuer.token(t, map[string]any{"groups": "guests"})

	issuer.kp = generateTestKeyPair(t)
	issuer.kp.kid = "a-new-key"
	renewed := issuer.token(t, map[string]any{"groups": "admin"})

	now = now.Add(DefaultJWKSRefreshInterval)

	issuer.down.Store(true)

	called := func(token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		p.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, req)

		return rec
	}

	for _, tt := range []struct {
		name, token string
		is          error
		status      int
		code        codes.Code
	}{
		{"its key is known", good, nil, http.StatusOK, codes.OK},
		{"its key is known, and it may not do this", denied, ErrAccessDenied, http.StatusForbidden, codes.PermissionDenied},
		{"it is no JWT", "not.a.jwt", ErrInvalidToken, http.StatusUnauthorized, codes.Unauthenticated},
		{"its key is not known", renewed, ErrIssuerUnavailable, http.StatusServiceUnavailable, codes.Unavailable},
	} {
		_, err := p.Authenticate(t.Context(), "Bearer "+tt.token)
		if !errors.Is(err, tt.is) || HTTPStatus(err) != tt.status {
			t.Errorf("%s: %v is HTTP %d, want %v and %d", tt.name, err, HTTPStatus(err), tt.is, tt.status)
		}

		if _, err := p.AuthFunc()(incoming("Bearer " + tt.token)); status.Code(err) != tt.code {
			t.Errorf("%s: AuthFunc returns %v, want %v", tt.name, err, tt.code)
		}

		if rec := called(tt.token); rec.Code != tt.status {
			t.Errorf("%s: Middleware answers %d %s, want %d", tt.name, rec.Code, rec.Body, tt.status)
		}
	}

	if _, err := p.ValidateToken(t.Context(), renewed); errors.Is(err, ErrInvalidToken) || !strings.Contains(err.Error(), "refresh jwks") {
		t.Errorf("%v: it says something of the token, or not what is wrong", err)
	}

	// The caller is not told what is behind the service, nor to get another token.
	_, err = p.AuthFunc()(incoming("Bearer " + renewed))
	rec := called(renewed)

	if said := status.Convert(err).Message() + rec.Body.String(); strings.Contains(said, "jwks") || strings.Contains(said, issuer.URL) {
		t.Errorf("the caller reads %s", said)
	}

	if rec.Header().Get("WWW-Authenticate") != "" || !strings.Contains(rec.Body.String(), `"error":"unavailable"`) {
		t.Errorf("Middleware answers %v %s", rec.Header(), rec.Body)
	}

	issuer.down.Store(false)

	if _, err := p.Authenticate(t.Context(), "Bearer "+renewed); err != nil {
		t.Errorf("when the issuer answers again: %v", err)
	}
}

// The first token that a lazy provider sees may come while its issuer is away. For what is no JWT nobody is asked.
func TestLazyIssuerDoesNotAnswer(t *testing.T) {
	issuer := newCountingIssuer(t)
	issuer.down.Store(true)

	p := lazyProvider(t, issuer, time.Hour, nil)

	_, err := p.ValidateToken(t.Context(), issuer.token(t, nil))
	if !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, ErrInvalidToken) {
		t.Errorf("a token: %v, want ErrIssuerUnavailable", err)
	}

	_, err = p.ValidateToken(t.Context(), "not a token")
	if !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrIssuerUnavailable) {
		t.Errorf("no token: %v, want ErrInvalidToken", err)
	}
}
