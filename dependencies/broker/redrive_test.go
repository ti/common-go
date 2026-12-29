package broker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// memory is an MQ whose topics have two partitions. A group is committed as soon as a message is handled.
type memory struct {
	MQ
	refuse func(topic string, m *Message) error // the answer to Publish; nil: it is published

	mu     sync.Mutex
	topics map[string]*[2][]*Message
	next   map[string]*[2]int64 // of a group
}

func newMemory() (*memory, *Broker) {
	m := &memory{topics: map[string]*[2][]*Message{}, next: map[string]*[2]int64{}}
	return m, &Broker{MQ: m}
}

func (q *memory) topic(name string) *[2][]*Message {
	if q.topics[name] == nil {
		q.topics[name] = &[2][]*Message{}
	}
	return q.topics[name]
}

func (q *memory) group(name string) *[2]int64 {
	if q.next[name] == nil {
		q.next[name] = &[2]int64{}
	}
	return q.next[name]
}

// Publish has the length of the key decide on the partition.
func (q *memory) Publish(_ context.Context, name string, m *Message) error {
	if q.refuse != nil {
		if err := q.refuse(name, m); err != nil {
			return err
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	partition := len(m.Key) % 2
	at := &q.topic(name)[partition]
	*at = append(*at, &Message{
		Key: m.Key, Header: m.Header, Body: m.Body, Topic: name, Partition: int32(partition), Offset: int64(len(*at)), Time: time.Now(),
	})
	return nil
}

func (q *memory) Consume(ctx context.Context, topics []string, group string, h MessageHandler, opts ConsumeOptions) error {
	var wg sync.WaitGroup
	for partition := range 2 {
		wg.Go(func() {
			for ctx.Err() == nil {
				q.mu.Lock()
				var m *Message
				if all, next := q.topic(topics[0])[partition], q.group(group)[partition]; next < int64(len(all)) {
					m = all[next]
				}
				q.mu.Unlock()
				if m == nil {
					wait(ctx, 10*time.Millisecond)
				} else if Deliver(ctx, m, h, opts) == nil {
					q.mu.Lock()
					q.group(group)[partition]++
					q.mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	return nil
}

func (q *memory) Progress(_ context.Context, topic, group string) ([]Progress, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var places []Progress
	for partition, all := range q.topic(topic) {
		places = append(places, Progress{Partition: int32(partition), Next: q.group(group)[partition], End: int64(len(all))})
	}
	return places, nil
}

// has returns the bodies in a topic, one partition after the other.
func (q *memory) has(topic string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var bodies []string
	for _, all := range q.topic(topic) {
		for _, m := range all {
			bodies = append(bodies, string(m.Body))
		}
	}
	return bodies
}

// away puts a message of topic away, as Consume does with one that is given up.
func away(t *testing.T, b *Broker, topic, key, body string) {
	t.Helper()
	m := &Message{Key: key, Header: map[string]string{"kind": "created"}, Body: []byte(body), Topic: topic, Partition: 1, Offset: 7, Attempt: 3}
	if err := b.DeadLetters("dead")(t.Context(), m, errHandler); err != nil {
		t.Fatal(err)
	}
}

// Each message goes back to its topic as it was, once, and in the order of its key.
func TestRedrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, b := newMemory()
		if n, err := b.Redrive(t.Context(), "dead", "again"); n != 0 || err != nil {
			t.Errorf("from an empty topic: %d, %v", n, err)
		}

		away(t, b, "events", "k", "1")
		away(t, b, "events", "k", "2")
		away(t, b, "orders", "kk", "3")
		away(t, b, "events", "k", "4")
		if n, err := b.Redrive(t.Context(), "dead", "again"); n != 4 || err != nil {
			t.Fatalf("%d went: %v", n, err)
		}
		if events, orders := q.has("events"), q.has("orders"); !slices.Equal(events, []string{"1", "2", "4"}) || !slices.Equal(orders, []string{"3"}) {
			t.Errorf("events have %v, orders %v", events, orders)
		}
		if m := q.topic("events")[1][0]; m.Key != "k" || !maps.Equal(m.Header, map[string]string{"kind": "created"}) {
			t.Errorf("it is not as it was: %+v", m)
		}
		if m := q.topic("dead")[1][0]; m.Header[HeaderDeadTopic] != "events" {
			t.Errorf("the message that was put away has changed: %+v", m)
		}

		away(t, b, "events", "k", "5")
		if n, err := b.Redrive(t.Context(), "dead", "again"); n != 1 || err != nil {
			t.Errorf("the next time %d went: %v", n, err)
		}
		if events := q.has("events"); !slices.Equal(events, []string{"1", "2", "4", "5"}) {
			t.Errorf("events have %v", events)
		}
	})
}

// A message that is given up again at once does not go round and round.
func TestRedriveEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, b := newMemory()
		away(t, b, "events", "k", "1")
		away(t, b, "events", "kk", "2")
		q.refuse = func(topic string, m *Message) error {
			if topic == "events" {
				away(t, b, "events", m.Key, string(m.Body)+" again")
			}
			return nil
		}
		for i, want := range []int{2, 2} {
			if n, err := b.Redrive(t.Context(), "dead", "again"); n != want || err != nil {
				t.Errorf("call %d: %d went, want %d: %v", i+1, n, want, err)
			}
		}
		if events, want := q.has("events"), []string{"2", "2 again", "1", "1 again"}; !slices.Equal(events, want) {
			t.Errorf("events have %q, want %q", events, want)
		}
	})
}

// What cannot go does not hold up the rest.
func TestRedrivePassesOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, b := newMemory()
		q.refuse = func(topic string, m *Message) error {
			if topic == "dead" && string(m.Body) == "large" {
				return Permanent(errors.New("too large with its headers"))
			}
			return nil
		}
		away(t, b, "events", "k", "large")
		if err := b.Publish(t.Context(), "dead", &Message{Key: "k", Body: []byte("from elsewhere")}); err != nil {
			t.Fatal(err)
		}
		away(t, b, "events", "k", "1")
		if n, err := b.Redrive(t.Context(), "dead", "again"); n != 1 || err != nil {
			t.Errorf("%d went: %v", n, err)
		}
		if events := q.has("events"); !slices.Equal(events, []string{"1"}) {
			t.Errorf("events have %q", events)
		}
	})
}

// While the broker is away it waits. When ctx ends first, the next call goes on where it was.
func TestRedriveWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, b := newMemory()
		for i := range 3 {
			away(t, b, "events", "k", fmt.Sprint(i))
		}
		began, tries := time.Now(), 0
		q.refuse = func(string, *Message) error {
			if tries++; tries == 1 || tries > 2 && time.Since(began) < time.Minute {
				return errHandler
			}
			return nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if n, err := b.Redrive(ctx, "dead", "again"); n != 1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%d went: %v", n, err)
		}
		if n, err := b.Redrive(t.Context(), "dead", "again"); n != 2 || err != nil {
			t.Errorf("%d more went: %v", n, err)
		}
		if events := q.has("events"); !slices.Equal(events, []string{"0", "1", "2"}) {
			t.Errorf("events have %q", events)
		}
	})
}

// closing is a memory whose readers are told to go.
type closing struct{ *memory }

func (closing) Consume(context.Context, []string, string, MessageHandler, ConsumeOptions) error {
	return nil
}

func TestRedriveOfABrokerThatIsClosed(t *testing.T) {
	q, b := newMemory()
	away(t, b, "events", "k", "1")
	if n, err := (&Broker{MQ: closing{q}}).Redrive(t.Context(), "dead", "again"); n != 0 || err == nil {
		t.Errorf("%d went: %v", n, err)
	}
}

func TestProgressArguments(t *testing.T) {
	if _, err := (&Broker{MQ: &consumer{}}).Progress(t.Context(), "events", "readers"); status.Code(err) != codes.Unimplemented {
		t.Errorf("an MQ without Progress: %v", err)
	}
	if _, err := (&Broker{MQ: &consumer{}}).Redrive(t.Context(), "dead", "again"); status.Code(err) != codes.Unimplemented {
		t.Errorf("Redrive with an MQ without Progress: %v", err)
	}

	_, b := newMemory()
	for name, of := range map[string][2]string{"no topic": {"", "readers"}, "no group": {"events", ""}} {
		if _, err := b.Progress(t.Context(), of[0], of[1]); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if lag := (Progress{Next: 3, End: 10}).Lag(); lag != 7 {
		t.Errorf("from 3 to 10 there are %d", lag)
	}
}
