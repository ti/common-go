package grpcmux

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"

	"github.com/ti/common-go/tools/ratelimit"
)

// rawRequest sends a request line as it is written here: http.Client cleans a
// path and refuses a method such as TRACE with a body or CONNECT with a path.
func rawRequest(t *testing.T, s *Server, method, path string, header ...string) (int, string) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", s.opts.httpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	lines := append([]string{method + " " + path + " HTTP/1.1", "Host: test", "Connection: close"}, header...)
	if _, err := fmt.Fprint(conn, strings.Join(lines, "\r\n")+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// serveTrees mounts handlers that look at the path alone, and not at the method:
// a file server with a public and a private directory, and a reverse proxy.
func serveTrees(t *testing.T, s *Server) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"public/a.txt": "public", "private/s.txt": "PRIVATE"} {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "backend saw %s", r.RequestURI)
	}))
	t.Cleanup(backend.Close)
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/files/", http.StripPrefix("/files/", http.FileServer(http.Dir(dir))))
	s.Handle("/api/", &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }})
}

// A path that leaves an exempt tree by a dot segment is not exempt, whoever
// resolves it: the file server here, or the server behind the proxy.
func TestExemptPathWithDotSegments(t *testing.T) {
	for name, exempt := range map[string]Option{
		"prefixes": WithNoAuthPrefixes("/files/public/", "/api/public/"),
		"methods":  WithNoAuthMethods("/files/public/*", "/api/public/*"),
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, WithAuthFunc(denyAll), exempt)
			serveTrees(t, s)
			runTestServer(t, s)
			for path, want := range map[string]int{
				"/files/public/a.txt":                    http.StatusOK,
				"/files/public/%61.txt":                  http.StatusOK,
				"/files/public/x%2f..%2fa.txt":           http.StatusOK, // stays in the tree
				"/api/public/a?next=/../b":               http.StatusOK,
				"/files/private/s.txt":                   http.StatusUnauthorized,
				"/files/public/%2e%2e/private/s.txt":     http.StatusUnauthorized,
				"/files/public/..%2fprivate/s.txt":       http.StatusUnauthorized,
				"/files/public/x/%2e%2e/..%2fprivate/":   http.StatusUnauthorized,
				"/files/public/%2e%2e%2fprivate%2fs.txt": http.StatusUnauthorized,
				"/api/public/%2e%2e/admin":               http.StatusUnauthorized,
				"/api/public/..%2fadmin":                 http.StatusUnauthorized,
			} {
				if got, body := rawRequest(t, s, http.MethodGet, path); got != want {
					t.Errorf("GET %s = %d %q, want %d", path, got, body, want)
				}
			}
			// The credentials open what the list does not.
			if got, body := rawRequest(t, s, http.MethodGet, "/files/public/%2e%2e/private/s.txt", "Authorization: Bearer good"); got != http.StatusOK || body != "PRIVATE" {
				t.Errorf("with credentials: %d %q", got, body)
			}
			if o := s.opts; o.isOpen("/files/public/../private/s.txt") || !o.isOpen("/files/public/a.txt") {
				t.Error("the body limit of calls without authentication does not follow the exemption")
			}
		})
	}
}

// A handler that does not look at the method serves TRACE and CONNECT as it
// serves GET, so they are authenticated, limited and logged like it.
func TestTraceAndConnectAreAuthenticated(t *testing.T) {
	for name, opts := range map[string][]Option{
		"CORS on":  nil,
		"CORS off": {WithCORS(CORSConfig{Disabled: true})},
	} {
		t.Run(name, func(t *testing.T) {
			lines := captureLogs(t)
			s := newTestServer(t, append(opts, WithAuthFunc(denyAll))...)
			serveTrees(t, s)
			s.Handle("/plain", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, "handler ran for %s", r.Method)
			}))
			runTestServer(t, s)
			for _, method := range []string{http.MethodTrace, http.MethodConnect} {
				for _, path := range []string{"/files/private/s.txt", "/api/admin", "/plain"} {
					if got, body := rawRequest(t, s, method, path); got != http.StatusUnauthorized {
						t.Errorf("%s %s = %d %q, want 401", method, path, got, body)
					}
				}
				if got, body := rawRequest(t, s, method, "/plain", "Authorization: Bearer good"); got != http.StatusOK || body != "handler ran for "+method {
					t.Errorf("%s /plain with credentials = %d %q", method, got, body)
				}
			}
			if l := findLog(t, lines, "/plain"); l["msg"] != http.MethodTrace {
				t.Errorf("log msg = %v, want TRACE", l["msg"])
			}
		})
	}
}

// An OPTIONS request never gets a 401: a preflight has no credentials. Without
// the CORS handler of the server it is the handler's to answer.
func TestPreflightNeedsNoCredentials(t *testing.T) {
	for name, tc := range map[string]struct {
		opts []Option
		want int
	}{
		"CORS on":  {nil, http.StatusOK},
		"CORS off": {[]Option{WithCORS(CORSConfig{Disabled: true})}, http.StatusNoContent},
	} {
		s := newTestServer(t, append(tc.opts, WithAuthFunc(denyAll))...)
		s.Handle("/plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
		RegisterConnectService(s, &testServiceDesc, &testService{})
		runTestServer(t, s)
		if got, _ := rawRequest(t, s, http.MethodOptions, "/plain", "Origin: https://x.example"); got != tc.want {
			t.Errorf("%s: OPTIONS = %d, want %d", name, got, tc.want)
		}
		// No RPC runs for one.
		if got, body := rawRequest(t, s, http.MethodOptions, testCheckPath); name == "CORS off" && got != http.StatusMethodNotAllowed {
			t.Errorf("%s: OPTIONS of an RPC = %d %q, want 405", name, got, body)
		}
	}
}

// The rules by the client's address are checked before the credentials, where
// TRACE did not come by.
func TestTraceIsRateLimited(t *testing.T) {
	s := newTestServer(t, WithRateLimit(ratelimit.Config{Default: &ratelimit.Rule{Rate: "1/h", Burst: 1, Key: ratelimit.KeyIP}}))
	s.Handle("/plain", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	runTestServer(t, s)
	for i, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
		if got, _ := rawRequest(t, s, http.MethodTrace, "/plain"); got != want {
			t.Errorf("request %d: TRACE = %d, want %d", i, got, want)
		}
	}
}

// A server that authenticates says at the start that any website may send it the
// cookies of a visitor, unless somebody has decided about the origins.
func TestOpenCORSIsSaidAtTheStart(t *testing.T) {
	auth := WithAuthFunc(denyAll)
	for name, tc := range map[string]struct {
		opts []Option
		want bool
	}{
		"no decision":    {[]Option{auth}, true},
		"other settings": {[]Option{auth, WithCORS(CORSConfig{ExposeHeaders: []string{"X-A"}})}, true},
		"no AuthFunc":    {nil, false},
		"a list":         {[]Option{auth, WithCORS(CORSConfig{AllowedOrigins: []string{"https://x.example"}})}, false},
		"all, by choice": {[]Option{auth, WithCORS(CORSConfig{AllowedOrigins: []string{"*"}})}, false},
		"disabled":       {[]Option{auth, WithCORS(CORSConfig{Disabled: true})}, false},
	} {
		var mu sync.Mutex
		var said int
		s := newTestServer(t, tc.opts...)
		s.Logger = logging.LoggerFunc(func(_ context.Context, level logging.Level, msg string, _ ...any) {
			mu.Lock()
			defer mu.Unlock()
			if level == logging.LevelWarn && strings.HasPrefix(msg, "CORS: ") {
				said++
			}
		})
		runTestServer(t, s)
		mu.Lock()
		if (said == 1) != tc.want || said > 1 {
			t.Errorf("%s: said %d times, want it: %v", name, said, tc.want)
		}
		mu.Unlock()
	}
}
