package dependencies

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// WithVariables lets the URIs of the configuration name variables: ${NAME}
// stands for what lookup finds under that name. A password can stay out of the
// configuration in this way:
//
//	db: postgres://app:${DB_PASSWORD}@db:5432/app
//
//	config.Init(ctx, "", &cfg, dependencies.WithVariables(os.LookupEnv))
//
// Inside a URI a variable is one part of it: a name, a password, a segment of
// the path or a value in the query. It may have any character, which is escaped.
// A URI that is one variable and nothing else is the value as it is, a whole
// URI; an empty one counts as no URI.
//
// A variable that lookup does not find is an error, which names it and the
// dependency. In the error of a dependency that cannot be initialized, the value
// of a variable is its name again. Without this option ${NAME} has no meaning.
func WithVariables(lookup func(name string) (string, bool)) Option {
	return func(o *options) {
		o.lookup = lookup
	}
}

var (
	variable     = regexp.MustCompile(`\$\{[^{}]*\}?`)
	variableName = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// fill puts the values of the variables into a URI. hide takes them out of an
// error again.
func (o *options) fill(uri string) (filled string, hide func(error) error, err error) {
	hide = func(err error) error { return err }
	if o.lookup == nil || !strings.Contains(uri, "${") {
		return uri, hide, nil
	}
	if whole := variableName.FindStringSubmatch(strings.TrimSpace(uri)); whole != nil {
		filled, err = o.valueOf(whole[1])
		return filled, hide, err
	}

	var used []filling
	filled = variable.ReplaceAllStringFunc(uri, func(text string) string {
		name := variableName.FindStringSubmatch(text)
		if name == nil {
			// Without the text: its end may be missing, and then it has all that
			// comes behind it in it.
			err = cmp.Or(err, errors.New("a variable is not written as ${NAME}"))
			return ""
		}
		value, missing := o.valueOf(name[1])
		err = cmp.Or(err, missing)
		// A space is the one character that QueryEscape writes in a way that
		// means it in a query alone.
		escaped := strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
		used = append(used, filling{value, text}, filling{escaped, text})
		return escaped
	})
	if err != nil {
		return "", hide, err
	}
	return filled, func(err error) error { return withNames(err, used) }, nil
}

// filling is a text that stands in a URI for a variable, and how the
// configuration writes that one.
type filling struct{ value, name string }

func (o *options) valueOf(name string) (string, error) {
	value, ok := o.lookup(name)
	if !ok {
		return "", fmt.Errorf("the variable %s is not set", name)
	}
	return value, nil
}

// A shorter value is not looked for in an error: it would take the place of
// ordinary words. uri.RedactError has the same limit.
const minHidden = 4

func withNames(err error, used []filling) error {
	if err == nil {
		return nil
	}
	// The longest first: one value can be the beginning of another, whose end
	// would stay.
	used = slices.SortedFunc(slices.Values(used), func(a, b filling) int {
		return cmp.Compare(len(b.value), len(a.value))
	})
	text := err.Error()
	for _, is := range used {
		if len(is.value) >= minHidden {
			text = strings.ReplaceAll(text, is.value, is.name)
		}
	}
	if text == err.Error() {
		return err
	}
	return &hiddenError{err: err, text: text}
}

// hiddenError is an error whose text has the names of variables in the place of
// their values.
type hiddenError struct {
	err  error
	text string
}

func (e *hiddenError) Error() string { return e.text }

func (e *hiddenError) Unwrap() error { return e.err }
