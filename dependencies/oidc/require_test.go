package oidc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A condition holds on every way in. Its error is the reason for a 401, also
// when it looks like the one of an access rule.
func TestRequire(t *testing.T) {
	issuer := newFakeIssuer(t)

	open := func() *Provider {
		p, err := Open(t.Context(), issuer.uri(""), WithHTTPClient(issuer.Client()))
		if err != nil {
			t.Fatal(err)
		}

		return p
	}
	without, with := open(), open()
	with.Require(Unbound)
	with.Require(func(claims *Claims) error {
		if claims.Raw["machine"] != nil {
			return fmt.Errorf("%w: not a person", ErrAccessDenied)
		}

		return nil
	})

	for _, tt := range []struct {
		name    string
		claims  map[string]any
		refusal string // with the conditions
	}{
		{"nothing against it", nil, ""},
		{"bound to nothing", map[string]any{"cnf": nil}, ""},
		{"bound for DPoP", map[string]any{"cnf": map[string]string{"jkt": "x"}}, "token bound to a key (cnf)"},
		{"bound for mutual TLS", map[string]any{"cnf": map[string]string{"x5t#S256": "x"}}, "token bound to a key (cnf)"},
		{"the second condition", map[string]any{"machine": "x"}, "access denied: not a person"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token := issuer.token(t, tt.claims)
			checkWaysIn(t, without, token, "")
			checkWaysIn(t, with, token, tt.refusal)
		})
	}

	t.Run("the checks of the package come first", func(t *testing.T) {
		checkWaysIn(t, with, issuer.token(t, map[string]any{"cnf": "x", "exp": time.Now().Add(-time.Hour).Unix()}), "token expired")
	})

	t.Run("no authentication", func(t *testing.T) {
		var off *Provider
		off.Require(Unbound)

		if _, err := off.AuthFunc()(incoming("")); err != nil {
			t.Fatal(err)
		}
	})
}

// checkWaysIn presents a token to all that takes one. An empty refusal means
// that it is accepted.
func checkWaysIn(t *testing.T, p *Provider, token, refusal string) {
	t.Helper()

	code, httpStatus, message := codes.OK, http.StatusOK, ""
	if refusal != "" {
		code, httpStatus, message = codes.Unauthenticated, http.StatusUnauthorized, "invalid token: "+refusal
	}

	_, err := p.Authenticate(t.Context(), "Bearer "+token)
	if HTTPStatus(err) != httpStatus || err != nil && err.Error() != refusal {
		t.Errorf("Authenticate: %v, want %q", err, refusal)
	}

	_, err = p.AuthFunc()(incoming("Bearer " + token))
	if status.Code(err) != code || status.Convert(err).Message() != message {
		t.Errorf("AuthFunc: %v, want %v %q", err, code, message)
	}

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.Header.Set("Authorization", "Bearer "+token)

	answer := httptest.NewRecorder()
	p.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(answer, request)

	if answer.Code != httpStatus {
		t.Errorf("Middleware: %d %s, want %d", answer.Code, answer.Body, httpStatus)
	}
}
