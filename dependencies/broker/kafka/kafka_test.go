package kafka

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/IBM/sarama"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/broker"
)

// The tests in this file need a Kafka that they may make topics in: TEST_KAFKA_URI=kafka://127.0.0.1:9092.

// address is the URL of that Kafka with more parameters.
func address(t *testing.T, query string) *url.URL {
	t.Helper()
	uri := os.Getenv("TEST_KAFKA_URI")
	if uri == "" {
		t.Skip("TEST_KAFKA_URI is not set")
	}
	u := parse(t, uri)
	values, more := u.Query(), parse(t, "?"+query).Query()
	for name := range more {
		values.Set(name, more.Get(name))
	}
	u.RawQuery = values.Encode()
	return u
}

func open(t *testing.T, query string) *broker.Broker {
	t.Helper()
	b, err := broker.New(t.Context(), address(t, query).String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shut(t, b) })
	return b
}

func shut(t *testing.T, b *broker.Broker) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := b.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func admin(t *testing.T) sarama.ClusterAdmin {
	t.Helper()
	addrs, config, err := Config(address(t, "v=4.2.0"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := sarama.NewClusterAdmin(addrs, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// newTopic makes a topic for one test, with a name of its own unless it has one.
func newTopic(t *testing.T, topic Topic) string {
	t.Helper()
	if topic.Name == "" {
		topic.Name = "test-" + uuid.New().String()
	}
	a := admin(t)
	t.Cleanup(func() { _, _ = a.DeleteTopic(topic.Name), a.DeleteConsumerGroup(topic.Name) })
	if err := EnsureTopics(t.Context(), address(t, ""), topic); err != nil {
		t.Fatal(err)
	}
	return topic.Name
}

// run is Consume in the background. stop ends it and returns what it has returned. The group has the name of the topic:
// a group is one for all topics, so tests with the same name would stop each other.
func run(t *testing.T, b *broker.Broker, topic string, h broker.MessageHandler, opts broker.ConsumeOptions) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Consume(ctx, []string{topic}, topic, h, opts) }()
	stop = sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	t.Cleanup(func() { _ = stop() })
	return stop
}

func send(t *testing.T, b *broker.Broker, topic string, m *broker.Message) {
	t.Helper()
	if err := b.Publish(t.Context(), topic, m); err != nil {
		t.Fatal(err)
	}
}

// place returns what the group of a topic has committed for partition 0; -1: nothing.
func place(t *testing.T, a sarama.ClusterAdmin, topic string) int64 {
	t.Helper()
	answer, err := a.ListConsumerGroupOffsets(topic, map[string][]int32{topic: {0}})
	if err != nil {
		t.Fatal(err)
	}
	return answer.GetBlock(topic, 0).Offset
}

func quickly(int) time.Duration { return 300 * time.Millisecond }

func TestKafkaKeysKeepTheOrder(t *testing.T) {
	for _, query := range []string{"", "v=4.2.0&idempotent=true"} { // with the oldest protocol, and as it should be
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			b, topic := open(t, query), newTopic(t, Topic{Partitions: 4})

			const keys, each = 10, 20
			got := make(chan broker.Message, 2*keys*each)
			for range 2 {
				run(t, b, topic, func(_ context.Context, m *broker.Message) error {
					got <- *m
					return nil
				}, broker.ConsumeOptions{FromOldest: true})
			}

			began := time.Now()
			var publishers sync.WaitGroup
			for key := range keys {
				publishers.Go(func() {
					for i := range each {
						err := b.Publish(t.Context(), topic, &broker.Message{
							Key: "key-" + strconv.Itoa(key), Body: []byte(strconv.Itoa(i)), Header: map[string]string{"kind": "test"},
						})
						if err != nil {
							t.Error(err)
						}
					}
				})
			}
			publishers.Wait()

			next, partition, used := map[string]int{}, map[string]int32{}, map[int32]bool{}
			for range keys * each {
				m := receive(t, got)
				if want := strconv.Itoa(next[m.Key]); string(m.Body) != want {
					t.Errorf("%s: %s came where %s was due", m.Key, m.Body, want)
				}
				if p, ok := partition[m.Key]; ok && p != m.Partition {
					t.Errorf("%s is in partition %d and in %d", m.Key, p, m.Partition)
				}
				next[m.Key]++
				partition[m.Key], used[m.Partition] = m.Partition, true
				if m.Topic != topic || m.Attempt != 1 || m.Offset < 0 || m.Header["kind"] != "test" ||
					m.Time.Before(began.Add(-time.Minute)) || m.Time.After(time.Now().Add(time.Minute)) {
					t.Errorf("a message that was received: %+v", m)
				}
			}
			if len(used) < 2 {
				t.Errorf("all keys are in one partition: %v", used)
			}

			// Without a key they are spread, as before.
			clear(used)
			for range 40 {
				send(t, b, topic, &broker.Message{})
				used[receive(t, got).Partition] = true
			}
			if len(used) < 2 {
				t.Errorf("messages without a key are in one partition: %v", used)
			}
		})
	}
}

// A message that fails holds up its partition, also over the end of its reader, until it is put away.
func TestKafkaConsumeLosesNothing(t *testing.T) {
	t.Parallel()
	b, topic, dead, a := open(t, "v=4.2.0"), newTopic(t, Topic{Partitions: 1}), newTopic(t, Topic{Partitions: 1}), admin(t)

	type step struct {
		body    string
		attempt int
	}
	var mu sync.Mutex
	var steps []step
	bad := errors.New("cannot read it")
	handler := func(_ context.Context, m *broker.Message) error {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, step{string(m.Body), m.Attempt})
		if string(m.Body) == "bad" {
			return bad
		}
		return nil
	}
	seen := func() []step {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(steps)
	}
	for _, body := range []string{"a", "bad", "b", "c"} {
		send(t, b, topic, &broker.Message{Key: "k", Header: map[string]string{"kind": "test"}, Body: []byte(body)})
	}

	stop := run(t, b, topic, handler, broker.ConsumeOptions{FromOldest: true, Backoff: quickly})
	eventually(t, "it is tried again and again", 30*time.Second, func() bool { return len(seen()) > 6 })
	if err := stop(); err != nil {
		t.Error(err)
	}
	for i, s := range seen() {
		if i == 0 && s != (step{"a", 1}) || i > 0 && s != (step{"bad", i}) {
			t.Fatalf("the steps of the first reader: %v", seen())
		}
	}
	if at := place(t, a, topic); at != 1 {
		t.Errorf("the group is at %d, want 1", at)
	}

	// The next reader begins with it. After three attempts it is in the other topic, and the rest is handled.
	mu.Lock()
	steps = nil
	mu.Unlock()
	stop = run(t, b, topic, handler, broker.ConsumeOptions{
		FromOldest: true, Backoff: quickly, MaxAttempts: 3, DeadLetter: b.DeadLetters(dead),
	})
	want := []step{{"bad", 1}, {"bad", 2}, {"bad", 3}, {"b", 1}, {"c", 1}}
	eventually(t, "the rest is handled", 30*time.Second, func() bool { return len(seen()) >= len(want) })
	if err := stop(); err != nil || !slices.Equal(seen(), want) {
		t.Errorf("the steps of the second reader: %v, want %v: %v", seen(), want, err)
	}
	if at := place(t, a, topic); at != 4 {
		t.Errorf("the group is at %d, want 4", at)
	}

	letters := make(chan broker.Message, 10)
	run(t, b, dead, func(_ context.Context, m *broker.Message) error {
		letters <- *m
		return nil
	}, broker.ConsumeOptions{FromOldest: true})
	m := receive(t, letters)
	if string(m.Body) != "bad" || m.Key != "k" || m.Header["kind"] != "test" || m.Header[broker.HeaderDeadReason] != bad.Error() ||
		m.Header[broker.HeaderDeadAttempts] != "3" || m.Header[broker.HeaderDeadTopic] != topic || m.Header[broker.HeaderDeadOffset] != "1" {
		t.Errorf("the message that was put away: %+v", m)
	}
}

// Readers come and go while messages are published: each is handled once, in the order of its partition.
func TestKafkaReadersTakeOver(t *testing.T) {
	t.Parallel()
	b, topic := open(t, "v=4.2.0"), newTopic(t, Topic{Partitions: 6})

	const all = 600
	var mu sync.Mutex
	handled, last, by := map[string]int{}, map[int32]int64{}, map[int]int{}
	reader := func(id int) func() error {
		return run(t, b, topic, func(_ context.Context, m *broker.Message) error {
			time.Sleep(5 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if before, ok := last[m.Partition]; ok && m.Offset != before+1 {
				t.Errorf("partition %d: %d came after %d", m.Partition, m.Offset, before)
			}
			last[m.Partition] = m.Offset
			handled[string(m.Body)]++
			by[id]++
			return nil
		}, broker.ConsumeOptions{FromOldest: true})
	}
	count := func(id int) int {
		mu.Lock()
		defer mu.Unlock()
		if id > 0 {
			return by[id]
		}
		return len(handled)
	}

	stopFirst := reader(1)
	eventually(t, "the first reads", 30*time.Second, func() bool {
		send(t, b, topic, &broker.Message{Body: []byte("warm-" + uuid.New().String())})
		return count(1) > 0
	})
	warm := make(chan struct{})
	go func() {
		defer close(warm)
		for i := range all {
			if err := b.Publish(context.Background(), topic, &broker.Message{Body: []byte(strconv.Itoa(i))}); err != nil {
				t.Error(err)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	reader(2)
	eventually(t, "the second has a share", 30*time.Second, func() bool { return count(2) > 0 })
	began := time.Now()
	if err := stopFirst(); err != nil {
		t.Error(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the first needed %s to end", took)
	}
	reader(3)
	eventually(t, "the third has a share", 30*time.Second, func() bool { return count(3) > 0 })
	<-warm
	eventually(t, "all are handled", 30*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for i := range all {
			if handled[strconv.Itoa(i)] == 0 {
				return false
			}
		}
		return true
	})
	mu.Lock()
	defer mu.Unlock()
	for body, times := range handled {
		if times != 1 {
			t.Errorf("%s was handled %d times, and no reader was cut off", body, times)
		}
	}
}

// At the end a handler finishes, may still publish, and the partition is the next reader's at once.
func TestKafkaCloseWaitsForTheHandler(t *testing.T) {
	t.Parallel()
	topic, answers := newTopic(t, Topic{Partitions: 1}), newTopic(t, Topic{Partitions: 1})
	b, other := open(t, "v=4.2.0"), open(t, "v=4.2.0")
	send(t, b, topic, &broker.Message{Body: []byte("slow")})

	at := make(chan struct{})
	var finished atomic.Bool
	ended := make(chan error, 1)
	go func() {
		ended <- b.Consume(context.Background(), []string{topic}, topic, func(ctx context.Context, _ *broker.Message) error {
			close(at)
			time.Sleep(1500 * time.Millisecond)
			if err := b.Publish(ctx, answers, &broker.Message{Body: []byte("done")}); err != nil {
				t.Errorf("the handler publishes while the broker closes: %v", err)
			}
			finished.Store(true)
			return nil
		}, broker.ConsumeOptions{FromOldest: true})
	}()
	receive(t, at)
	shut(t, b)
	if !finished.Load() {
		t.Error("Close did not wait")
	}
	if err := receive(t, ended); err != nil {
		t.Errorf("Consume: %v", err)
	}

	if err := b.Publish(t.Context(), topic, &broker.Message{}); status.Code(err) != codes.Unavailable {
		t.Errorf("Publish after Close: %v", err)
	}
	if err := b.Consume(t.Context(), []string{topic}, topic, func(context.Context, *broker.Message) error { return nil },
		broker.ConsumeOptions{}); status.Code(err) != codes.Unavailable {
		t.Errorf("Consume after Close: %v", err)
	}
	if err := b.Subscribe(t.Context(), []string{topic}, topic, func(broker.Publication) error { return nil }, true); err == nil {
		t.Error("Subscribe after Close")
	}
	shut(t, b) // a second time

	// The first message is not handled again, and nobody waits for a member that has gone.
	send(t, other, topic, &broker.Message{Body: []byte("next")})
	began := time.Now()
	got := make(chan string, 10)
	run(t, other, topic, func(_ context.Context, m *broker.Message) error {
		got <- string(m.Body)
		return nil
	}, broker.ConsumeOptions{FromOldest: true})
	if body := receive(t, got); body != "next" || time.Since(began) > 8*time.Second {
		t.Errorf("the next reader got %s after %s", body, time.Since(began))
	}
}

func TestKafkaLargeMessages(t *testing.T) {
	t.Parallel()
	const largest = 3 << 20
	b := open(t, "v=4.2.0&idempotent=true&maxMessageBytes="+strconv.Itoa(largest+4<<10))
	topic, dead := newTopic(t, Topic{Partitions: 1, MaxMessageBytes: largest + 8<<10}), newTopic(t, Topic{Partitions: 1, MaxMessageBytes: largest + 8<<10})
	small := newTopic(t, Topic{Partitions: 1})

	body := make([]byte, largest)
	send(t, b, topic, &broker.Message{Body: body})
	// This one is at the limit. It gets as far as the topic, and the headers of a dead letter are too much for it.
	full := make([]byte, largest+4<<10-100)
	send(t, b, topic, &broker.Message{Body: full})

	for name, err := range map[string]error{
		"the client": b.Publish(t.Context(), topic, &broker.Message{Body: make([]byte, largest+5<<10)}),
		"the topic":  b.Publish(t.Context(), small, &broker.Message{Body: body}),
	} {
		if !broker.IsPermanent(err) {
			t.Errorf("a message that is too large for %s: %v", name, err)
		}
	}

	sizes := make(chan int, 10)
	run(t, b, topic, func(_ context.Context, m *broker.Message) error {
		sizes <- len(m.Body)
		return broker.Permanent(errors.New("not for me"))
	}, broker.ConsumeOptions{FromOldest: true, DeadLetter: b.DeadLetters(dead)})
	for _, want := range []int{len(body), len(full)} {
		if size := receive(t, sizes); size != want {
			t.Errorf("a message of %d bytes, want %d", size, want)
		}
	}
	letters := make(chan broker.Message, 10)
	run(t, b, dead, func(_ context.Context, m *broker.Message) error {
		letters <- *m
		return nil
	}, broker.ConsumeOptions{FromOldest: true})
	if m := receive(t, letters); len(m.Body) != len(body) || m.Header[broker.HeaderDeadBody] != "" {
		t.Errorf("the first that was put away has %d bytes: %v", len(m.Body), m.Header)
	}
	if m := receive(t, letters); len(m.Body) != 0 || m.Header[broker.HeaderDeadBody] != "left out" || m.Header[broker.HeaderDeadOffset] != "1" {
		t.Errorf("the second that was put away has %d bytes: %v", len(m.Body), m.Header)
	}
}

func TestKafkaEnsureTopics(t *testing.T) {
	t.Parallel()
	a := admin(t)
	describe := func(name string) (int32, map[string]string) {
		partitions, err := partitionsOf(a, name)
		if err != nil {
			t.Fatal(err)
		}
		topics, err := a.DescribeConfigs([]*sarama.ConfigResource{{Type: sarama.TopicResource, Name: name}}, sarama.DescribeConfigsOptions{})
		if err != nil {
			t.Fatal(err)
		}
		settings := map[string]string{}
		for _, e := range topics[0].Configs {
			settings[e.Name] = e.Value
		}
		return partitions, settings
	}

	topic := Topic{
		Name: "test-" + uuid.New().String(), Partitions: 3, Replicas: 1, Retention: 24 * time.Hour, MaxMessageBytes: 3 << 20,
		Config: map[string]string{"min.insync.replicas": "1"},
	}
	t.Cleanup(func() { _ = a.DeleteTopic(topic.Name) })

	// Several replicas of a service start at the same time.
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() { errs <- EnsureTopics(context.Background(), address(t, ""), topic) }()
	}
	for range cap(errs) {
		if err := receive(t, errs); err != nil {
			t.Errorf("at the same time: %v", err)
		}
	}
	check := func(partitions int32, want map[string]string) {
		t.Helper()
		var now int32
		var settings map[string]string
		differs := func() string {
			if now, settings = describe(topic.Name); now != partitions {
				return fmt.Sprintf("%d partitions, want %d", now, partitions)
			}
			for name, value := range want {
				if settings[name] != value {
					return fmt.Sprintf("%s is %q, want %q", name, settings[name], value)
				}
			}
			return ""
		}
		for range 50 { // the brokers know it a moment later
			if differs() == "" {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Error(differs())
	}
	check(3, map[string]string{"retention.ms": "86400000", "segment.ms": "10800000", "max.message.bytes": "3145728"})

	// It grows, and keeps what is not spoken of. It never shrinks.
	for _, partitions := range []int32{5, 2, 0} {
		if err := EnsureTopics(t.Context(), address(t, "v=4.2.0"), Topic{Name: topic.Name, Partitions: partitions, Retention: time.Minute}); err != nil {
			t.Fatal(err)
		}
		check(5, map[string]string{"retention.ms": "60000", "segment.ms": "60000", "max.message.bytes": "3145728"})
	}

	err := EnsureTopics(t.Context(), address(t, ""), Topic{Name: topic.Name, Config: map[string]string{"no.such.setting": "1"}})
	if err == nil || !strings.Contains(err.Error(), topic.Name) {
		t.Errorf("a setting that does not exist: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := EnsureTopics(ctx, parse(t, "kafka://127.0.0.1:1"), topic); err == nil {
		t.Error("no Kafka, and no error")
	}
}

// A new topic takes a message for each of its partitions as soon as EnsureTopics returns, and so do partitions that were
// added. The producer of this test does not try twice.
func TestKafkaEnsureTopicsReturnsWhenTheyTakeMessages(t *testing.T) {
	t.Parallel()
	addrs, config, err := Config(address(t, "v=4.2.0"))
	if err != nil {
		t.Fatal(err)
	}
	config.Metadata.Retry.Max, config.Metadata.AllowAutoTopicCreation = 0, false
	config.Producer.Retry.Max, config.Producer.Return.Successes = 0, true
	config.Producer.Partitioner = sarama.NewManualPartitioner
	fill := func(topic string, partitions int32) {
		t.Helper()
		p, err := sarama.NewSyncProducer(addrs, config)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		for partition := range partitions {
			if _, _, err := p.SendMessage(&sarama.ProducerMessage{Topic: topic, Partition: partition, Value: sarama.StringEncoder("first")}); err != nil {
				t.Errorf("partition %d of %d: %v", partition, partitions, err)
			}
		}
	}
	for range 5 {
		topic := newTopic(t, Topic{Partitions: 30})
		fill(topic, 30)
		if err := EnsureTopics(t.Context(), address(t, ""), Topic{Name: topic, Partitions: 60}); err != nil {
			t.Fatal(err)
		}
		fill(topic, 60)
	}
}

// network is what the clients of a test reach Kafka through. It can be down, and it counts.
type network struct {
	mu    sync.Mutex
	down  bool
	conns map[net.Conn]struct{}
	dials atomic.Int64
	bytes atomic.Int64
}

type counted struct {
	net.Conn
	bytes *atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.bytes.Add(int64(n))
	return n, err
}

func (n *network) Dial(network, addr string) (net.Conn, error) {
	n.dials.Add(1)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return nil, errors.New("the network is down")
	}
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	n.conns[c] = struct{}{}
	return &counted{Conn: c, bytes: &n.bytes}, nil
}

func (n *network) set(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down = down; down {
		for c := range n.conns {
			_ = c.Close()
		}
		clear(n.conns)
	}
}

// through returns a broker that is not connected yet, and the network it will use.
func through(t *testing.T, query string) (*broker.Broker, *network) {
	t.Helper()
	b := open(t, "v=4.2.0&lazy=true&"+query)
	n := &network{conns: map[net.Conn]struct{}{}}
	config := b.MQ.(*kafkaBroker).opts.config
	config.Net.Proxy.Enable, config.Net.Proxy.Dialer = true, n
	return b, n
}

// A service starts while Kafka is away, waits without a storm, and goes on when it comes, and after each outage.
func TestKafkaOutages(t *testing.T) {
	t.Parallel()
	topic := newTopic(t, Topic{Partitions: 1})
	b, network := through(t, "timeout=1s&idempotent=true")
	network.set(true)

	got := make(chan string, 1000)
	stop := run(t, b, topic, func(_ context.Context, m *broker.Message) error {
		got <- string(m.Body)
		return nil
	}, broker.ConsumeOptions{FromOldest: true})

	for i := range 3 {
		before := network.dials.Load()
		began := time.Now()
		if err := b.Publish(t.Context(), topic, &broker.Message{Body: []byte("lost")}); err == nil {
			t.Error("published while the network is down")
		} else if took := time.Since(began); took > 2*time.Second {
			t.Errorf("Publish gave up after %s: %v", took, err)
		}
		time.Sleep(4 * time.Second)
		if dials := network.dials.Load() - before; dials > 40 {
			t.Errorf("outage %d: %d connections were tried in 5 seconds", i, dials)
		}

		network.set(false)
		body := "after outage " + strconv.Itoa(i)
		eventually(t, "it can be published", 30*time.Second, func() bool {
			return b.Publish(t.Context(), topic, &broker.Message{Body: []byte(body)}) == nil
		})
		for receive(t, got) != body { // one that failed may have arrived all the same
		}
		network.set(true)
	}
	network.set(false)
	if err := stop(); err != nil {
		t.Error(err)
	}
}

// Two readers with a timeout far below the time that a group needs to form: the answer to a member that joins comes when
// the handler of the other one is ready.
func TestKafkaTimeoutIsNotForJoining(t *testing.T) {
	t.Parallel()
	b, topic := open(t, "v=4.2.0&timeout=1s"), newTopic(t, Topic{Partitions: 2})
	for i := range 20 {
		send(t, b, topic, &broker.Message{Body: []byte(strconv.Itoa(i))})
	}
	var first, second atomic.Int64
	slow := func(count *atomic.Int64, d time.Duration) broker.MessageHandler {
		return func(context.Context, *broker.Message) error {
			count.Add(1)
			time.Sleep(d)
			return nil
		}
	}
	run(t, b, topic, slow(&first, 4*time.Second), broker.ConsumeOptions{FromOldest: true})
	eventually(t, "the first is at work", 30*time.Second, func() bool { return first.Load() > 0 })
	run(t, b, topic, slow(&second, 10*time.Millisecond), broker.ConsumeOptions{FromOldest: true})
	eventually(t, "the second has its share", 15*time.Second, func() bool { return second.Load() > 0 })
}

// What waits for a slow handler does not pile up in memory.
func TestKafkaReadsNotFarAhead(t *testing.T) {
	t.Parallel()
	topic := newTopic(t, Topic{Partitions: 1, MaxMessageBytes: 2 << 20})
	b, network := through(t, "maxMessageBytes=2097152")
	const each, all = 1 << 20, 60
	for range all {
		send(t, b, topic, &broker.Message{Body: make([]byte, each)})
	}
	before := network.bytes.Load()

	at, release := make(chan struct{}, all), make(chan struct{})
	run(t, b, topic, func(context.Context, *broker.Message) error {
		at <- struct{}{}
		<-release
		return nil
	}, broker.ConsumeOptions{FromOldest: true})
	receive(t, at)
	time.Sleep(3 * time.Second)
	if ahead := network.bytes.Load() - before; ahead > 12*each {
		t.Errorf("%d MiB of %d were read while the first message was handled", ahead>>20, all)
	}
	close(release)
	for range all - 1 {
		receive(t, at)
	}
}

// A context that ends in the middle of Publish ends it.
func TestKafkaPublishEndsWithItsContext(t *testing.T) {
	t.Parallel()
	topic := newTopic(t, Topic{Partitions: 1})
	b, network := through(t, "")
	send(t, b, topic, &broker.Message{})
	network.set(true)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := b.Publish(ctx, topic, &broker.Message{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > time.Second {
		t.Errorf("after %s: %v", time.Since(began), err)
	}
	network.set(false)
}
