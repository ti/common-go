package uri

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	for raw, want := range map[string]string{
		"redis://:s3cret@host:6379?db=1":           "redis://:xxxxx@host:6379?db=1",
		"postgres://app:s3cret@host/db":            "postgres://app:xxxxx@host/db",
		"postgres://host/db?user=a&password=s3cre": "postgres://host/db?user=a&password=xxxxx",
		"dns://host:80?timeout=5s":                 "dns://host:80?timeout=5s",
		"https://host/t?id=1&CorpSecret=s3cret":    "https://host/t?id=1&CorpSecret=xxxxx",
		"/t?refresh_token=s3cret&client_id=a":      "/t?refresh_token=xxxxx&client_id=a",
		"https://host/cb?a=1#access_token=s3cret":  "https://host/cb?a=1#xxxxx",
		"/t?%63ode=s3cret":                         "/t?%63ode=xxxxx",
		"postgres://app:s3/cret@host/db":           "postgres://xxxxx",
		"s3cret\x7f":                               "xxxxx",
	} {
		if got := Redact(raw); got != want {
			t.Errorf("Redact(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestRedactNames: which parameters of a query are credentials.
func TestRedactNames(t *testing.T) {
	for _, name := range []string{
		"password", "passwd", "client_secret", "corpsecret", "refresh_token", "X-Amz-Security-Token",
		"code", "js_code", "auth_code", "code_verifier", "key", "api_key", "apikey", "sig", "sign", "signature",
		"X-Amz-Signature", "assertion", "client_assertion", "ticket", "Code", "API_KEY",
	} {
		if got, want := Redact("/t?a=1&"+name+"=s3cret"), "/t?a=1&"+name+"=xxxxx"; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"keyword", "country_code", "status_code", "monkey", "design", "signed_in", "ticket_id", "error_code",
		"client_id", "X-Amz-Credential", "X-Amz-Date", "redirect_uri", "state",
	} {
		if raw := "/t?" + name + "=readable"; Redact(raw) != raw {
			t.Errorf("%s: %q is masked", name, Redact(raw))
		}
	}
}

func TestRedactError(t *testing.T) {
	const raw = "redis://:s3c%40ret@host:6379"
	u, _ := url.Parse(raw)
	for _, err := range []error{
		fmt.Errorf("can not dial %s: %w", raw, context.Canceled),
		fmt.Errorf("can not dial %s: %w", u, context.Canceled),
		fmt.Errorf("the server refused s3c@ret: %w", context.Canceled),
	} {
		got := RedactError(err, raw)
		if strings.Contains(got.Error(), "s3c") {
			t.Errorf("the password is in %q", got)
		}
		if !errors.Is(got, context.Canceled) {
			t.Errorf("%q does not wrap its cause", got)
		}
	}
	broken := "postgres://app:s3/cret@host/db"
	_, err := url.Parse(broken) //nolint:staticcheck // the point of the case
	if got := RedactError(fmt.Errorf("init: %w", err), broken); !errors.Is(got, ErrInvalid) || strings.Contains(got.Error(), "s3") {
		t.Errorf("a URI that cannot be parsed: %q", got)
	}
	plain := errors.New("connection refused")
	if got := RedactError(plain, raw); got.Error() != plain.Error() || !errors.Is(got, plain) {
		t.Errorf("an error without credentials is replaced: %q", got)
	}
	if RedactError(nil, raw) != nil {
		t.Error("nil becomes an error")
	}
}
