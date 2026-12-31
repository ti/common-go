// Package jsonerror keeps the value that a JSON parser could not read out of its
// error, which ends up in a log.
package jsonerror

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

// place is where the parser of protobuf was when it gave up.
var place = regexp.MustCompile(`\(line \d+:\d+\)`)

// Unquoted returns err with a text that says what is wrong and where, and never
// with which value: a parser quotes the number, the enum or the time that it
// cannot read, and that may be a token. errors.Is and errors.AsType see err
// itself, whose text has the value.
func Unquoted(err error) error {
	if err == nil {
		return nil
	}
	return &unquoted{err: err, text: text(err)}
}

func text(err error) string {
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return syntax.Error() // one character at most
	}
	if mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		m := *mismatch
		m.Value, _, _ = strings.Cut(m.Value, " ") // "number 42"
		return m.Error()
	}
	if at := place.FindString(err.Error()); at != "" {
		return "invalid value " + at
	}
	return "invalid value"
}

type unquoted struct {
	err  error
	text string
}

func (e *unquoted) Error() string { return e.text }

func (e *unquoted) Unwrap() error { return e.err }
