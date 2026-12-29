package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ti/common-go/log"
)

type claimsKey struct{}

// NewContext returns ctx carrying validated claims.
func NewContext(ctx context.Context, claims *Claims) context.Context {
	return context.WithValue(ctx, claimsKey{}, claims)
}

// FromContext returns the claims stored by [NewContext] or [Provider.Middleware].
func FromContext(ctx context.Context) (*Claims, bool) {
	claims, ok := ctx.Value(claimsKey{}).(*Claims)

	return claims, ok && claims != nil
}

// HTTPStatus maps an [Provider.Authenticate] error to its HTTP status:
// 401 for a missing or invalid token, 403 for a failed access rule, 503 for a
// token whose issuer does not answer, 500 otherwise (and 200 for nil).
func HTTPStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, ErrMissingToken), errors.Is(err, ErrNotBearer), errors.Is(err, ErrInvalidToken):
		return http.StatusUnauthorized
	case errors.Is(err, ErrAccessDenied):
		return http.StatusForbidden
	case errors.Is(err, ErrIssuerUnavailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// Middleware authenticates every request with [Provider.Authenticate] and
// stores the claims for [FromContext]. Failures are answered with an RFC
// 6750 WWW-Authenticate header and a JSON body
// {"error","error_description"}. While the issuer does not answer there is no
// such header, because another token would not help: the caller has to come
// again. What is wrong with the issuer goes to the log and not to the caller.
func (p *Provider) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := p.Authenticate(r.Context(), r.Header.Get("Authorization"))
		if errors.Is(err, ErrIssuerUnavailable) {
			log.Extract(r.Context()).Action("oidc.Middleware").Warn(err.Error())

			err = ErrIssuerUnavailable
		}

		if err != nil {
			writeAuthError(w, err)

			return
		}

		next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), claims)))
	})
}

func writeAuthError(w http.ResponseWriter, err error) {
	status := HTTPStatus(err)
	code := "internal"

	switch status {
	case http.StatusUnauthorized:
		code = "unauthenticated"

		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	case http.StatusForbidden:
		code = "permission_denied"

		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
	case http.StatusServiceUnavailable:
		code = "unavailable"
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	// The status line is already sent; a failed body write has no recourse.
	writeErr := json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": err.Error()})
	if writeErr != nil {
		return
	}
}
