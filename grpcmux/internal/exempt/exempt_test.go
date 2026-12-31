package exempt

import (
	"strings"
	"testing"
)

func TestPath(t *testing.T) {
	public := func(p string) bool { return strings.HasPrefix(p, "/public/") || p == "/login" }
	for p, want := range map[string]bool{
		"/public/a.txt":            true,
		"/public/":                 true, // the slash at the end stays
		"/public/sub/":             true,
		"/public//a.txt":           true,
		"/public/sub/../a.txt":     true, // stays below /public/
		"/login":                   true,
		"/public":                  false,
		"/private/a.txt":           false,
		"/public/../private/a.txt": false,
		"/public/..":               false,
		"/public/../":              false,
		"/public/./../admin":       false,
		"/public/sub/../../admin":  false,
		"/private/../public/a.txt": false, // only one of the readings is listed
		"/login/../admin":          false,
		"":                         false,
	} {
		if got := Path(p, public); got != want {
			t.Errorf("Path(%q) = %v, want %v", p, got, want)
		}
	}
	// A list that holds for everything keeps doing so.
	if all := func(string) bool { return true }; !Path("/a/../b", all) || !Path("", all) {
		t.Error("a list of everything refuses a path")
	}
}
