package kafka

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/IBM/sarama"

	"github.com/ti/common-go/background"
	"github.com/ti/common-go/log"
)

// errUnreadable comes with a line of sarama in the log, which has the reason.
var errUnreadable = errors.New("kafka: a partition cannot be read")

const (
	// goodbye is how long the last commit and the leaving of a group may take. The brokers may be away.
	goodbye = 5 * time.Second
	// steady is how long a reader is in its group before the next failure counts as the first one again.
	steady = time.Minute
	// changes is how often in a row a reader joins its group again without a pause.
	changes = 5
	// away is the attempt after which the pauses do not grow any more while the brokers are away: at about 8 seconds.
	// What was published meanwhile waits that much longer when they are back.
	away = 4
	// slowest is what a member may take, after its handler had its grace, to be there again when a group is formed anew.
	slowest = 10 * time.Second
	// ahead is how many messages of a partition wait in memory for their turn. With the 256 of sarama a service that
	// comes back to a day of large messages would hold them all at once.
	ahead = 1
	// fetched is what all partitions together get with one answer of a broker, for the same reason.
	fetched = 8 << 20
)

// readerConfig is the configuration of a client that reads.
func (k *kafkaBroker) readerConfig() *sarama.Config {
	usual := sarama.NewConfig()
	config := k.clientConfig()
	config.Consumer.Return.Errors = true
	config.Consumer.Offsets.Initial = sarama.OffsetNewest
	// One request at a time is what an idempotent producer needs. Here a commit would wait for a fetch.
	config.Producer.Idempotent, config.Net.MaxOpenRequests = false, usual.Net.MaxOpenRequests
	// The answer to a member that joins comes when all have joined, and that is not for the timeout of the URL to end.
	config.Net.ReadTimeout = max(config.Net.ReadTimeout, usual.Net.ReadTimeout)
	return config
}

// consumeConfig is that of [kafkaBroker.Consume], whose handlers end when grace is over.
func (k *kafkaBroker) consumeConfig(fromOldest bool, grace time.Duration) *sarama.Config {
	config := k.readerConfig()
	if fromOldest {
		config.Consumer.Offsets.Initial = sarama.OffsetOldest
	}
	config.Consumer.Group.Rebalance.Timeout = grace + slowest
	config.Net.ReadTimeout = max(config.Consumer.Group.Rebalance.Timeout+goodbye, k.opts.timeout)
	config.ChannelBufferSize = ahead
	config.Consumer.Fetch.MaxBytes = min(config.Consumer.Fetch.MaxBytes, max(fetched, 2*config.Consumer.Fetch.Default))
	return config
}

// reader is a member of a consumer group, for one Subscribe or one Consume. It implements sarama.ConsumerGroupHandler.
type reader struct {
	addrs  []string
	topics []string
	group  string
	config *sarama.Config
	grace  time.Duration
	// handle does what is to be done with a message, and reports whether the next one may come.
	handle func(sess sarama.ConsumerGroupSession, m *sarama.ConsumerMessage) bool
	// rest: when a partition goes to another reader, what is here of it is handled still. A group that has committed
	// nothing begins at the newest message, so nobody else would get it.
	rest bool

	ctx  context.Context
	stop context.CancelFunc
	done chan struct{} // closed when it has left its group

	mu       sync.Mutex
	ending   bool           // guarded by mu: nothing is begun any more, for somebody waits for handling
	handling sync.WaitGroup // what is being handled
}

func newReader(ctx context.Context, addrs, topics []string, group string, config *sarama.Config, grace time.Duration) *reader {
	r := &reader{addrs: addrs, topics: topics, group: group, config: config, grace: grace, done: make(chan struct{})}
	r.ctx, r.stop = context.WithCancel(ctx)
	return r
}

func (r *reader) log() log.StdLogger {
	return log.With(map[string]any{"action": "kafka", "group": r.group, "topics": r.topics})
}

// join returns a client for the group. It is in the group when it consumes.
func (r *reader) join() (sarama.ConsumerGroup, error) {
	member, err := sarama.NewConsumerGroup(r.addrs, r.group, r.config)
	if err != nil {
		return nil, err
	}
	go func() {
		for err := range member.Errors() { // until it is closed
			r.log().Warn("consumer error: %v", err)
		}
	}()
	return member, nil
}

// run is in the group until ctx ends. Whatever goes wrong with the brokers is tried again.
func (r *reader) run(member sarama.ConsumerGroup) {
	defer close(r.done)
	defer func() {
		if member != nil {
			if err := member.Close(); err != nil {
				r.log().Warn("the group was not left: %v", err)
			}
		}
	}()

	failed, changed := 0, 0
	for {
		began := time.Now()
		var err error
		if member == nil {
			member, err = r.join()
		}
		if err == nil {
			err = member.Consume(r.ctx, r.topics, r)
		}
		if r.ctx.Err() != nil {
			return
		}
		if time.Since(began) >= steady {
			failed, changed = 0, 0
		}

		var pause time.Duration
		if err != nil {
			if failed++; !errors.Is(err, errUnreadable) {
				failed = min(failed, away)
			}
			pause = background.DefaultBackoff(failed)
			r.log().Error("nothing is read, next attempt in %s: %v", pause.Round(time.Millisecond), err)
		} else if changed++; changed > changes {
			// The members of the group have changed, and the others wait for this one: the pause does not grow.
			pause = background.DefaultBackoff(1)
		}
		select {
		case <-time.After(pause):
		case <-r.ctx.Done():
			return
		}
	}
}

// end stops the reader and waits until it has left its group: a handler that is at work has its grace, and what is said
// to the brokers after that a few seconds.
func (r *reader) end(ctx context.Context) error {
	r.stop()
	r.mu.Lock()
	r.ending = true
	r.mu.Unlock()
	idle := make(chan struct{})
	go func() {
		r.handling.Wait()
		close(idle)
	}()

	select {
	case <-r.done:
		return nil
	case <-idle:
	case <-time.After(r.grace + goodbye):
		return fmt.Errorf("kafka: a handler of the group %s has not returned", r.group)
	case <-ctx.Done():
		return fmt.Errorf("kafka: a handler of the group %s is at work: %w", r.group, ctx.Err())
	}
	select {
	case <-r.done:
		return nil
	case <-time.After(goodbye):
		return fmt.Errorf("kafka: the group %s was not left in time, the last messages may come again", r.group)
	case <-ctx.Done():
		return fmt.Errorf("kafka: the group %s is not left yet: %w", r.group, ctx.Err())
	}
}

func (r *reader) begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ending || r.ctx.Err() != nil {
		return false
	}
	r.handling.Add(1)
	return true
}

// Setup has nothing to do.
func (*reader) Setup(sarama.ConsumerGroupSession) error { return nil }

// Cleanup makes it an error that a session has ended because a partition cannot be read. Without that the reader would be
// back at once, and each time all the others in the group have to stop for it.
func (*reader) Cleanup(sess sarama.ConsumerGroupSession) error {
	if errors.Is(context.Cause(sess.Context()), sarama.ErrSessionConsumeClaimExited) {
		return errUnreadable
	}
	return nil
}

// ConsumeClaim handles the messages of one partition, one after the other.
func (r *reader) ConsumeClaim(sess sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	ended := sess.Context().Done()
	if r.rest {
		ended = r.ctx.Done()
	}
	for {
		select {
		case <-ended:
			return nil
		case m, ok := <-claim.Messages(): // closed when the session has ended
			if !ok || !r.begin() {
				return nil
			}
			next := r.handle(sess, m)
			r.handling.Done()
			if !next {
				return nil
			}
		}
	}
}
