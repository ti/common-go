package redis

import (
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/rueidis"
)

func TestSelectDB(t *testing.T) {
	for raw, want := range map[string]int{
		"redis://h:6379":           0,
		"redis://h:6379/":          0,
		"redis://h:6379?db=3":      3,
		"redis://h:6379/3":         3,
		"redis://h:6379/3?db=3":    3,
		"redis://h:6379/3?db=4":    -1,
		"redis://h:6379/app":       -1,
		"redis://h:6379?db=x":      -1,
		"redis://h:6379?db=-1":     -1,
		"redis://a:1,b:2/5?x=true": 5,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := selectDB(u)
		if (err != nil) != (want < 0) || (err == nil && got != want) {
			t.Errorf("selectDB(%s) = %d, %v, want %d", raw, got, err, want)
		}
	}
}

func TestNewKeepsThePasswordOutOfItsError(t *testing.T) {
	for _, raw := range []string{"redis://:s3cret-word@127.0.0.1:1", "redis://:s3cret-word/x@127.0.0.1:1"} {
		_, err := New(t.Context(), raw)
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("New: %v", err)
		}
	}
}

// Every documented parameter is accepted by a server, and the client is on the
// database it names. TEST_REDIS_URI is a server, without a path or a query; the
// databases 1 and 2 of it are used.
func TestNewOnAServer(t *testing.T) {
	server := os.Getenv("TEST_REDIS_URI")
	if server == "" {
		t.Skip("TEST_REDIS_URI is not set")
	}
	key := "common-go:test:" + rand.Text()
	open := func(suffix string) *Redis {
		r, err := New(t.Context(), server+suffix)
		if err != nil {
			t.Fatalf("New with %q: %v", suffix, err)
		}
		t.Cleanup(func() { _ = r.Close(t.Context()) })
		return r
	}
	first := open("?db=1&client=common-go-test&shuffle=true&cache=true&timeout=3s&keyprefix=common-go-test")
	if err := first.Cmdable().Set(t.Context(), key, "1", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	for suffix, want := range map[string]int64{"?db=1": 1, "/1": 1, "/1?db=1": 1, "?db=2": 0, "/2": 0, "": 0} {
		if got := open(suffix).Cmdable().Exists(t.Context(), key).Val(); got != want {
			t.Errorf("%q: %d keys, want %d", suffix, got, want)
		}
	}
}

// A client is often closed twice: by whoever made it and at the shutdown. The
// second time does nothing, and what comes later is told that it is closed.
func TestCloseAgain(t *testing.T) {
	server := os.Getenv("TEST_REDIS_URI")
	if server == "" {
		t.Skip("TEST_REDIS_URI is not set")
	}
	r, err := New(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.Close(t.Context()); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
	if _, err := r.Get(t.Context(), "common-go:test"); !errors.Is(err, rueidis.ErrClosing) {
		t.Errorf("Get after Close: %v, want %v", err, rueidis.ErrClosing)
	}
}
