package kafka

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/broker"
)

func TestProgress(t *testing.T) {
	from := func(oldest int64) map[string]sarama.MockResponse {
		return map[string]sarama.MockResponse{
			"OffsetRequest": sarama.NewMockOffsetResponse(t).SetOffset("events", 0, sarama.OffsetOldest, oldest).
				SetOffset("events", 0, sarama.OffsetNewest, 5),
		}
	}
	for name, test := range map[string]struct {
		committed, oldest, next int64
	}{
		"in the middle":                         {2, 0, 2},
		"at the end":                            {5, 0, 5},
		"without a place":                       {-1, 0, 0},
		"without a place, the first ones gone":  {-1, 3, 3},
		"its place is gone":                     {1, 3, 3},
		"its place was in a topic before this":  {90, 3, 3},
		"at the oldest message of those kept":   {3, 3, 3},
		"at the end, and nothing is there more": {5, 5, 5},
	} {
		t.Run(name, func(t *testing.T) {
			server := play(t, 5, test.committed, from(test.oldest))
			b, err := broker.New(t.Context(), "kafka://"+server.Addr()+"?lazy=true")
			if err != nil {
				t.Fatal(err)
			}
			defer shut(t, b)
			places, err := b.Progress(t.Context(), "events", "readers")
			if want := []broker.Progress{{Next: test.next, End: 5}}; err != nil || !slices.Equal(places, want) {
				t.Errorf("%+v, want %+v: %v", places, want, err)
			}
		})
	}
}

func TestProgressErrors(t *testing.T) {
	moved := sarama.NewMockWrapper(&sarama.OffsetResponse{Version: 3, Blocks: map[string]map[int32]*sarama.OffsetResponseBlock{
		"events": {0: {Err: sarama.ErrNotLeaderForPartition}},
	}})
	usual := sarama.NewMockOffsetResponse(t).SetOffset("events", 0, sarama.OffsetOldest, 0).SetOffset("events", 0, sarama.OffsetNewest, 5)
	server := play(t, 5, 2, map[string]sarama.MockResponse{"OffsetRequest": sarama.NewMockSequence(moved, usual)})
	b, err := broker.New(t.Context(), "kafka://"+server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer shut(t, b)

	if _, err := b.Progress(t.Context(), "nothing", "readers"); status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), "nothing") {
		t.Errorf("a topic that is not there: %v", err)
	}

	// The partition has another leader now. The next call has to know which one.
	if _, err := b.Progress(t.Context(), "events", "readers"); !errors.Is(err, sarama.ErrNotLeaderForPartition) {
		t.Errorf("a partition with another leader: %v", err)
	}
	last := ""
	for _, r := range server.History() {
		switch r.Request.(type) {
		case *sarama.OffsetRequest:
			last = "an offset"
		case *sarama.MetadataRequest:
			last = "the leaders"
		}
	}
	if last != "the leaders" {
		t.Errorf("after the error nobody asked for the leaders, the last question was for %s", last)
	}
	if places, err := b.Progress(t.Context(), "events", "readers"); err != nil || !slices.Equal(places, []broker.Progress{{Next: 2, End: 5}}) {
		t.Errorf("after it: %+v, %v", places, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Progress(ctx, "events", "readers"); !errors.Is(err, context.Canceled) {
		t.Errorf("without time: %v", err)
	}
}

// What a handler could not do is put away, goes back when the handler is repaired, and is done then.
func TestKafkaRedrive(t *testing.T) {
	t.Parallel()
	b := open(t, "v=4.2.0&idempotent=true")
	topic, dead := newTopic(t, Topic{Partitions: 3}), newTopic(t, Topic{Partitions: 2})

	var mu sync.Mutex
	broken, done := true, []string(nil)
	run(t, b, topic, func(_ context.Context, m *broker.Message) error {
		mu.Lock()
		defer mu.Unlock()
		if broken && m.Key == "bad" {
			return broker.Permanent(errors.New("cannot read it"))
		}
		done = append(done, m.Key+m.Header["n"])
		return nil
	}, broker.ConsumeOptions{FromOldest: true, DeadLetter: b.DeadLetters(dead)})

	for _, n := range []string{"1", "2", "3"} {
		for _, key := range []string{"good", "bad"} {
			send(t, b, topic, &broker.Message{Key: key, Header: map[string]string{"n": n}, Body: []byte(n)})
		}
	}
	through := func(of, group string) func() bool {
		return func() bool {
			places, err := b.Progress(t.Context(), of, group)
			return err == nil && !slices.ContainsFunc(places, func(p broker.Progress) bool { return p.Lag() > 0 })
		}
	}
	eventually(t, "all are handled or put away", 30*time.Second, through(topic, topic))
	if n, err := b.Redrive(t.Context(), dead, dead); n != 3 || err != nil {
		t.Fatalf("%d went back while the handler was broken: %v", n, err)
	}
	eventually(t, "all are put away once more", 30*time.Second, through(topic, topic))

	mu.Lock()
	broken = false
	mu.Unlock()
	if n, err := b.Redrive(t.Context(), dead, dead); n != 3 || err != nil {
		t.Fatalf("%d went back: %v", n, err)
	}
	eventually(t, "all are handled", 30*time.Second, through(topic, topic))
	mu.Lock()
	defer mu.Unlock()
	if of := func(key string) []string {
		return slices.DeleteFunc(slices.Clone(done), func(one string) bool { return !strings.HasPrefix(one, key) })
	}; !slices.Equal(of("bad"), []string{"bad1", "bad2", "bad3"}) || !slices.Equal(of("good"), []string{"good1", "good2", "good3"}) {
		t.Errorf("handled: %v", done)
	}
	if n, err := b.Redrive(t.Context(), dead, dead); n != 0 || err != nil {
		t.Errorf("then %d more: %v", n, err)
	}
}
