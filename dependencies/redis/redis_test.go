package redis

import (
	"net/url"
	"strings"
	"testing"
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
