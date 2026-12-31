package mqlru

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/ti/common-go/dependencies/broker"
)

// recorder is a broker that remembers what is subscribed to.
type recorder struct {
	broker.MQ
	mu     sync.Mutex
	topics []string
}

func (r *recorder) Subscribe(_ context.Context, topics []string, _ string, _ broker.Handler, _ bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.topics = append(r.topics, topics...)
	return nil
}

// An address without a topic is an error. It was a panic without a path, and a
// subscription to the topic "" with "/".
func TestAddressWithoutATopic(t *testing.T) {
	mq := &recorder{}
	broker.RegisterImplements("recorder", func(context.Context, *url.URL) (broker.MQ, error) { return mq, nil })
	for _, uri := range []string{"recorder://host:9092", "recorder://host:9092/", "recorder://host:9092?ttl=1m"} {
		if _, err := New(t.Context(), uri); err == nil || !strings.Contains(err.Error(), "topic") {
			t.Errorf("%s: %v, want an error that says there is no topic", uri, err)
		}
	}
	if len(mq.topics) != 0 {
		t.Errorf("it has subscribed to %q", mq.topics)
	}
	// Where nothing is published there is nothing to name.
	for _, uri := range []string{"", "cache://memory", "recorder://host:9092?mq=false"} {
		if _, err := New(t.Context(), uri); err != nil {
			t.Errorf("%q: %v", uri, err)
		}
	}
	if _, err := New(t.Context(), "recorder://host:9092/users"); err != nil || len(mq.topics) != 1 || mq.topics[0] != "users" {
		t.Errorf("subscribed to %q, %v; want users", mq.topics, err)
	}
}
