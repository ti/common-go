package grpcmux

import (
	"errors"
	"fmt"
	"strings"
)

// methodRules are values configured per method. The match of a rule is a full
// method ("/pkg.Service/Method") or a whole service ("/pkg.Service/*"); the
// most specific match wins, whatever the order.
type methodRules[T any] []methodRule[T]

type methodRule[T any] struct {
	exact, tree string
	value       T
}

// add appends a rule.
func (m *methodRules[T]) add(match string, value T) error {
	rule := methodRule[T]{value: value}
	switch tree, ok := strings.CutSuffix(match, "*"); {
	case match == "":
		return errors.New("no match")
	case ok && !strings.HasSuffix(tree, "/"):
		return fmt.Errorf("match %q: \"*\" must follow a \"/\"", match)
	case ok:
		rule.tree = tree
	default:
		rule.exact = match
	}
	*m = append(*m, rule)
	return nil
}

// find returns the value of the most specific rule for a method, and whether
// there is one.
func (m methodRules[T]) find(fullMethod string) (value T, found bool) {
	best := -1
	for _, r := range m {
		score := -1
		switch {
		case r.exact != "":
			if r.exact == fullMethod {
				score = 2*len(r.exact) + 1
			}
		case len(fullMethod) > len(r.tree) && strings.HasPrefix(fullMethod, r.tree):
			score = 2 * len(r.tree)
		}
		if score > best {
			value, best = r.value, score
		}
	}
	return value, best >= 0
}
