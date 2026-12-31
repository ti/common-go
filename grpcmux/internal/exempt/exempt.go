// Package exempt says whether a path is on a list of paths that need no
// authentication, whichever way the path is spelled.
package exempt

import (
	"path"
	"strings"
)

// Path reports whether listed holds for p as it came and for the path that p
// means once its dot segments and doubled slashes are resolved.
//
// p is a decoded path (url.URL.Path), so "/public/%2e%2e/admin" arrives here as
// "/public/../admin": below "/public/" as it is written, and somewhere else for
// whoever resolves it, which http.ServeMux does not do for an escaped segment
// but a file server or the server behind a reverse proxy does. Such a path is
// exempt only when both readings are.
func Path(p string, listed func(string) bool) bool {
	if !listed(p) {
		return false
	}
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/" // path.Clean drops it, and a list tells "/a" from "/a/"
	}
	return clean == p || listed(clean)
}
