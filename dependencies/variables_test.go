package dependencies

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// address is a dependency that keeps what it was opened with, and refuses a host
// that says so.
type address struct{ *url.URL }

var errRefused = errors.New("refused")

func (a *address) Init(_ context.Context, u *url.URL) error {
	a.URL = u
	if u.Hostname() == "refuses" {
		password, _ := u.User.Password()
		return fmt.Errorf("sign in as %s with %s at %s: %w", u.User.Username(), password, u, errRefused)
	}
	return nil
}

// text is a dependency that reads its address itself.
type text struct{ is string }

func (t *text) Init(_ context.Context, is string) error { t.is = is; return nil }

func from(variables map[string]string) Option {
	return WithVariables(func(name string) (string, bool) { value, ok := variables[name]; return value, ok })
}

// A secret has several places that it can have in a URI. In each of them it
// arrives as it is, whatever is in it.
func TestVariableIsAPartOfAURI(t *testing.T) {
	const secret = `p@ss:w/o?r#d% &=+ü"\{}$;,~`
	var deps struct {
		DB    *address
		Hook  *address
		Query *address
		Two   *address
		Text  *text
	}
	err := Init(t.Context(), &deps, map[string]string{
		"db":    "postgres://app:${SECRET}@db:5432/app?sslmode=disable",
		"hook":  "https://hooks.example.com/services/${SECRET}/new",
		"query": "https://api.example.com?a=1&key=${SECRET}&b=2",
		"two":   "redis://${USER_1}:${SECRET}@redis:6379/3",
		"text":  "arn:of:${USER_1}",
	}, from(map[string]string{"SECRET": secret, "USER_1": "reader"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := deps.DB.User.Password(); got != secret {
		t.Errorf("the password of a database: %q of %s", got, deps.DB.URL)
	}
	if db := deps.DB; db.Host != "db:5432" || db.Path != "/app" || db.Query().Get("sslmode") != "disable" {
		t.Errorf("what stands around it: %s", db.URL)
	}
	if got := deps.Hook.EscapedPath(); strings.Count(got, "/") != 3 || deps.Hook.Path != "/services/"+secret+"/new" {
		t.Errorf("a segment of a path: %q", got)
	}
	if q := deps.Query.Query(); q.Get("key") != secret || q.Get("a") != "1" || q.Get("b") != "2" {
		t.Errorf("a value of a query: %v", q)
	}
	if got, _ := deps.Two.User.Password(); got != secret || deps.Two.User.Username() != "reader" {
		t.Errorf("two variables in one URI: %s", deps.Two.URL)
	}
	if deps.Text.is != "arn:of:reader" {
		t.Errorf("a dependency that reads its text itself: %q", deps.Text.is)
	}
}

// A deployment may keep a whole URI in a place of its own.
func TestVariableIsAWholeURI(t *testing.T) {
	variables := from(map[string]string{
		"DB": "postgres://app:s%40cret@db/app?sslmode=disable", "NONE": "", "OTHER": "${DB}",
	})
	var deps struct {
		DB   *address
		None *address `required:"false"`
		Text *text
	}
	err := Init(t.Context(), &deps, map[string]string{"db": "${DB}", "none": " ${NONE} ", "text": "${OTHER}"}, variables)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := deps.DB.User.Password(); got != "s@cret" || deps.DB.Host != "db" {
		t.Errorf("a whole URI is escaped once more: %s", deps.DB.URL)
	}
	if deps.None != nil {
		t.Errorf("an empty variable is a URI: %v", deps.None)
	}
	if deps.Text.is != "${DB}" {
		t.Errorf("the value of a variable is not looked at for variables: %q", deps.Text.is)
	}

	var needs struct{ DB *address }
	err = Init(t.Context(), &needs, map[string]string{"db": "${NONE}"}, variables)
	if err == nil || !strings.Contains(err.Error(), "dependency DB is required") {
		t.Errorf("a required one that is empty: %v", err)
	}
}

func TestVariableThatIsNotThereEndsTheStart(t *testing.T) {
	variables := from(map[string]string{"THERE": "a-value"})
	for uri, want := range map[string]string{
		"postgres://app:${AWAY}@db/app": "dependency DB: the variable AWAY is not set",
		"${AWAY}":                       "dependency DB: the variable AWAY is not set",
		"db://${AWAY}:${GONE}@db":       "dependency DB: the variable AWAY is not set",
		"db://${THERE}:${}@db":          "dependency DB: a variable is not written as ${NAME}",
		"db://app:${THERE@db/app":       "dependency DB: a variable is not written as ${NAME}",
		"db://app:${THE-RE}@db/app":     "dependency DB: a variable is not written as ${NAME}",
		"db://app:${1A}@db/app":         "dependency DB: a variable is not written as ${NAME}",
		"db://app:${THERE:-else}@db":    "dependency DB: a variable is not written as ${NAME}",
	} {
		var deps struct {
			DB *address `required:"false"`
		}
		err := Init(t.Context(), &deps, map[string]string{"db": uri}, variables)
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant: %s", uri, err, want)
		}
		if deps.DB != nil {
			t.Errorf("%s: it was opened with %s", uri, deps.DB.URL)
		}
	}
}

// Without the option a configuration means what it has always meant.
func TestVariableWithoutTheOption(t *testing.T) {
	const as = "db://app:${AWAY}@db"
	var deps struct{ Text *text }
	if err := Init(t.Context(), &deps, map[string]string{"text": as}); err != nil || deps.Text.is != as {
		t.Errorf("%v, %+v", err, deps.Text)
	}
}

// The library leaves the password of a URI out of its errors. A variable may be
// anywhere in one, and only the option knows that what stands there is a secret.
func TestValueOfAVariableIsInNoError(t *testing.T) {
	const password, segment = "hunter-2@home", "hunter" // the beginning of the other one
	variables := from(map[string]string{"PASSWORD": password, "SEGMENT": segment, "SHORT": "in"})
	for uri, sync := range map[string]bool{
		"db://app:${PASSWORD}@refuses/of/${SEGMENT}/${SHORT}": false,
		"db://${SEGMENT}:${PASSWORD}@refuses?of=${PASSWORD}":  true,
		"db://refuses/${SEGMENT}/${PASSWORD}":                 false,
	} {
		var deps struct{ DB *address }
		options := []Option{variables}
		if sync {
			options = append(options, WithSync())
		}
		err := Init(t.Context(), &deps, map[string]string{"db": uri}, options...)
		if !errors.Is(err, errRefused) {
			t.Fatalf("%s: %v", uri, err)
		}
		for _, secret := range []string{segment, password, url.QueryEscape(password), "-2"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: %q is in the error: %v", uri, secret, err)
			}
		}
		if !strings.Contains(err.Error(), "${SEGMENT}") || !strings.Contains(err.Error(), "sign in as") {
			t.Errorf("%s: nobody finds out what it was: %v", uri, err)
		}
	}
}

func TestVariableInAGroup(t *testing.T) {
	var deps struct {
		Storage struct{ DB *address }
	}
	err := InitMulti(t.Context(), &deps, map[string]map[string]string{"storage": {"db": "db://app:${PASSWORD}@db"}},
		from(map[string]string{"PASSWORD": "a/b"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := deps.Storage.DB.User.Password(); got != "a/b" {
		t.Errorf("the password is %q", got)
	}
}
