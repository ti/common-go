package uri

import (
	"errors"
	"net/url"
	"slices"
	"strings"
)

const (
	redacted = "xxxxx" // What url.URL.Redacted writes.
	// A shorter password is not looked for in a message: it would blank out
	// ordinary words. The URI itself is replaced as a whole all the same.
	minPassword = 4
)

// The value of a query parameter is a credential when one of secretWords is
// anywhere in its name (refresh_token, corpsecret, X-Amz-Signature), or when the
// name is one of secretNames. Those are too short to be looked for in a name:
// keyword, country_code and design are none.
var (
	secretWords = []string{"password", "passwd", "secret", "token", "signature", "assertion", "credential"}
	secretNames = []string{
		"key", "api_key", "apikey", "sig", "sign", "ticket",
		"code", "js_code", "auth_code", "code_verifier",
	}
)

func isSecret(key string) bool {
	if name, err := url.QueryUnescape(key); err == nil {
		key = name
	}
	key = strings.ToLower(key)
	return slices.Contains(secretNames, key) ||
		slices.ContainsFunc(secretWords, func(word string) bool { return strings.Contains(key, word) })
}

// ErrInvalid is a URI that cannot be parsed. The text of the parser is left
// out: it quotes the URI, and with it the password.
var ErrInvalid = errors.New("invalid URI")

// Redact returns raw without its credentials, for messages: the password of the
// user part, the values of query parameters such as password, token and code,
// and the fragment, which is where an OAuth answer has its token. Of a URI that
// cannot be parsed only the scheme is left.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		scheme, _, ok := strings.Cut(raw, "://")
		if !ok {
			return redacted
		}
		return scheme + "://" + redacted
	}
	if u.RawQuery != "" {
		pairs := strings.Split(u.RawQuery, "&")
		for i, pair := range pairs {
			key, _, ok := strings.Cut(pair, "=")
			if ok && isSecret(key) {
				pairs[i] = key + "=" + redacted
			}
		}
		u.RawQuery = strings.Join(pairs, "&")
	}
	if u.Fragment != "" {
		u.Fragment, u.RawFragment = redacted, ""
	}
	return u.Redacted()
}

// RedactError returns err with the credentials of raw removed from its text.
// errors.Is and errors.AsType see the original error.
func RedactError(err error, raw string) error {
	if err == nil {
		return nil
	}
	if parse, ok := errors.AsType[*url.Error](err); ok && parse.Op == "parse" {
		return ErrInvalid
	}
	text := strings.ReplaceAll(err.Error(), raw, Redact(raw))
	if u, perr := url.Parse(raw); perr == nil {
		text = strings.ReplaceAll(text, u.String(), Redact(raw))
		if password, ok := u.User.Password(); ok && len(password) >= minPassword {
			_, escaped, _ := strings.Cut(u.User.String(), ":")
			text = strings.NewReplacer(escaped, redacted, password, redacted).Replace(text)
		}
	}
	if text == err.Error() {
		return err
	}
	return &redactedError{err: err, text: text}
}

type redactedError struct {
	err  error
	text string
}

func (e *redactedError) Error() string { return e.text }

func (e *redactedError) Unwrap() error { return e.err }
