package grpcmux

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// lagging forwards connections to addr. What the server says, also that it has closed the connection, arrives lag
// later: as on every network, only longer.
func lagging(t *testing.T, addr string, lag time.Duration) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	forward := func(client net.Conn) {
		defer func() { _ = client.Close() }()
		server, err := (&net.Dialer{}).DialContext(context.WithoutCancel(t.Context()), "tcp", addr)
		if err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		buf := make([]byte, 32<<10)
		for {
			n, err := server.Read(buf)
			time.Sleep(lag)
			if n > 0 {
				_, _ = client.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go forward(client)
		}
	}()
	return l.Addr().String()
}

// inPreStop begins to close s, which waits for as long as wait says, and returns when s is no longer ready. The
// function it returns waits for the end.
func inPreStop(t *testing.T, s *Server, wait string) (ended func()) {
	t.Helper()
	t.Setenv("PRE_STOP", wait)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	done := make(chan error, 1)
	go func() { done <- s.Close(ctx) }()
	for s.health.ready(t.Context()) {
		time.Sleep(time.Millisecond)
	}
	return func() {
		t.Helper()
		defer cancel()
		if err := <-done; err != nil {
			t.Errorf("Close: %v", err)
		}
		t.Setenv("PRE_STOP", "") // for the Close of the cleanup
	}
}

// sayHello sends a POST, which a client does not repeat by itself. It returns the answer, and whether that was the last
// one of the connection.
func sayHello(t *testing.T, client *http.Client, to string) (answer string, last bool, err error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, to, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return string(body), resp.Close, err
}

// remoteAddr answers with the client's end of the connection.
func remoteAddr(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.RemoteAddr) }

// In the PRE_STOP wait requests are served as usual, also on a connection that the client has kept: a request that is
// on its way when the wait begins must not meet a connection that was closed a moment ago.
func TestPreStopServesKeptConnections(t *testing.T) {
	const lag = 100 * time.Millisecond
	for name, transport := range map[string]*http.Transport{
		"HTTP/1.1": {},
		"HTTP/2":   {Protocols: h2cClient.Transport.(*http.Transport).Protocols},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			s.Handle("/who", http.HandlerFunc(remoteAddr))
			runTestServer(t, s)
			client := &http.Client{Transport: transport}
			defer transport.CloseIdleConnections()
			to := "http://" + lagging(t, s.opts.httpAddr, lag) + "/who"

			if _, _, err := sayHello(t, client, to); err != nil {
				t.Fatal(err)
			}
			ended := inPreStop(t, s, "1s")
			time.Sleep(lag / 4) // what the server did when the wait began is done, and the client has not heard of it
			for i := range 3 {
				if _, _, err := sayHello(t, client, to); err != nil {
					t.Errorf("request %d in the wait: %v", i+1, err)
				}
			}
			ended()
		})
	}
}

// A client that keeps its connection must leave before the listeners close. Over HTTP/1.1 the answer to its next
// request says so. An HTTP/2 connection stays: its client gets a GOAWAY at the end of the wait, and a request that
// crosses a GOAWAY is refused.
func TestPreStopEndsConnectionsWithAnAnswer(t *testing.T) {
	s := newTestServer(t)
	s.Handle("/who", http.HandlerFunc(remoteAddr))
	runTestServer(t, s)
	to := "http://" + s.opts.httpAddr + "/who"
	http1 := &http.Client{Transport: &http.Transport{}}
	http2 := &http.Client{Transport: &http.Transport{Protocols: h2cClient.Transport.(*http.Transport).Protocols}}
	ask := func(client *http.Client) (from string, last bool) {
		t.Helper()
		from, last, err := sayHello(t, client, to)
		if err != nil {
			t.Fatal(err)
		}
		return from, last
	}

	first, last := ask(http1)
	if last {
		t.Error("HTTP/1.1: an answer ends the connection before the wait")
	}
	first2, _ := ask(http2)

	ended := inPreStop(t, s, "1s")
	time.Sleep(20 * time.Millisecond)
	if from, last := ask(http1); from != first || !last {
		t.Errorf("HTTP/1.1, first request in the wait: connection %s, last answer %v; want %s, true", from, last, first)
	}
	if from, last := ask(http1); from == first || !last {
		t.Errorf("HTTP/1.1, second request in the wait: connection %s, last answer %v; want a new one, true", from, last)
	}
	for range 2 {
		if from, _ := ask(http2); from != first2 {
			t.Errorf("HTTP/2 in the wait: connection %s, want %s", from, first2)
		}
	}
	ended()
}

// An answer that switches protocols says so in the header Connection. It is left alone in the wait: a reverse proxy
// adds what the server behind it answered to what is there.
func TestPreStopLeavesUpgradesAlone(t *testing.T) {
	behind := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = buf.Flush()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, line)
	}))
	defer behind.Close()
	target, err := url.Parse(behind.URL)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := streamServer(t, WithConnectWebSocket(WebSocketConfig{}))
	proxy := newTestServer(t)
	proxy.Handle("/ws", httputil.NewSingleHostReverseProxy(target))
	runTestServer(t, proxy)

	ended, proxyEnded := inPreStop(t, s, "1s"), inPreStop(t, proxy, "1s")
	time.Sleep(20 * time.Millisecond)
	if err := wsChat(t, s, http.DefaultClient, nil); err != nil {
		t.Errorf("a Connect stream over WebSocket in the wait: %v", err)
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+proxy.opts.httpAddr+"/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Values("Connection"); resp.StatusCode != http.StatusSwitchingProtocols || !slices.Equal(got, []string{"Upgrade"}) {
		t.Fatalf("answer %d, Connection: %q; want 101, Upgrade", resp.StatusCode, got)
	}
	conn := resp.Body.(io.ReadWriter)
	_, _ = io.WriteString(conn, "well\n")
	if line, err := bufio.NewReader(conn).ReadString('\n'); line != "well\n" {
		t.Errorf("echo %q, %v", line, err)
	}
	ended()
	proxyEnded()
}
