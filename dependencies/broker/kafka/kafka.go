// Package kafka provider kafka implement for broker
package kafka

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/IBM/sarama"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/broker"
	"github.com/ti/common-go/log"
)

// errClosed is Unavailable, so that a caller goes to another replica of the service.
var errClosed = status.Error(codes.Unavailable, "kafka: the broker is closed")

type kafkaBroker struct {
	opts kafkaOpts

	mu       sync.Mutex // guards what follows
	producer *producer  // nil until there is a connection
	dialing  *dialing   // the attempt to get one that is under way
	readers  map[*reader]struct{}
	stopping bool           // nothing is read any more
	closed   bool           // and nothing is published
	sending  sync.WaitGroup // those who use the producer
}

type kafkaOpts struct {
	defaultQueue string
	addr         []string
	// config is that of the URL. A client gets a copy (clientConfig).
	config *sarama.Config
	// timeout is the longest that Publish waits; 0: as long as its context.
	timeout time.Duration
	// lazy: a broker that cannot be reached is no error of Init and Subscribe.
	lazy bool
}

type producer struct {
	sarama.SyncProducerContext
	client sarama.Client
}

// dialing is one attempt to connect, for everybody who waits for it.
type dialing struct {
	done chan struct{}
	err  error // to be read after done
}

type publication struct {
	sess sarama.ConsumerGroupSession
	km   *sarama.ConsumerMessage
	m    *broker.Message
}

func init() {
	broker.RegisterImplements("kafka", func(ctx context.Context, u *url.URL) (broker.MQ, error) {
		k := &kafkaBroker{}
		return k, k.Init(ctx, u)
	})
}

// Init reads the URL ([Config]) and connects. With lazy=true it does not wait for the brokers: whoever publishes first
// does, and a service that can do without Kafka for a while starts while Kafka is away.
func (k *kafkaBroker) Init(ctx context.Context, u *url.URL) error {
	addrs, config, err := Config(u)
	if err != nil {
		return err
	}

	k.opts = kafkaOpts{addr: addrs, config: config, lazy: u.Query().Get("lazy") == "true"}
	if len(u.Path) > 1 {
		k.opts.defaultQueue = u.Path[1:]
	}
	if u.Query().Get("timeout") != "" {
		k.opts.timeout = config.Net.ReadTimeout
	}
	k.readers = make(map[*reader]struct{})

	if k.opts.lazy {
		return config.Validate() // a wrong setting is one now, and not when the first message is published
	}
	_, done, err := k.use(ctx)
	if err != nil {
		k.mu.Lock()
		k.stopping, k.closed = true, true // an attempt that goes on behind ctx closes what it gets
		k.mu.Unlock()
		return err
	}
	done()
	return nil
}

// Message implement the message.
func (p *publication) Message() *broker.Message {
	return p.m
}

// Ack the ack
func (p *publication) Ack() error {
	p.sess.MarkMessage(p.km, "")
	return nil
}

// Topic the topic
func (p *publication) Topic() string {
	return p.km.Topic
}

// Close ends every Subscribe and Consume, waits for the handlers that are at work, commits what they have done, and
// leaves the groups, so that other readers have the partitions at once. Then it closes the producer. ctx says how long
// all of that may take. A second Close does nothing.
func (k *kafkaBroker) Close(ctx context.Context) error {
	k.mu.Lock()
	if k.stopping {
		k.mu.Unlock()
		return nil
	}
	k.stopping = true
	k.mu.Unlock()

	errs := []error{k.end(ctx, func(*reader) bool { return true })}

	k.mu.Lock()
	k.closed = true // not before: a handler that ends may still publish
	p := k.producer
	k.mu.Unlock()
	if p == nil {
		return errors.Join(errs...)
	}

	done := make(chan error, 1)
	go func() {
		k.sending.Wait()
		done <- errors.Join(p.Close(), p.client.Close())
	}()
	select {
	case err := <-done:
		errs = append(errs, err)
	case <-ctx.Done():
		errs = append(errs, errors.New("kafka: messages are still on their way"))
	}
	return errors.Join(errs...)
}

// end stops the readers that which chooses, and waits for them.
func (k *kafkaBroker) end(ctx context.Context, which func(*reader) bool) error {
	k.mu.Lock()
	var chosen []*reader
	for r := range k.readers {
		if which(r) {
			chosen = append(chosen, r)
		}
	}
	k.mu.Unlock()

	errs := make([]error, len(chosen))
	var wg sync.WaitGroup
	for i, r := range chosen {
		wg.Go(func() { errs[i] = r.end(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// clientConfig is the configuration of the URL for one more client, which may change it. Each client has metrics of its
// own: sarama takes those of a client away when it is closed.
func (k *kafkaBroker) clientConfig() *sarama.Config {
	config := *k.opts.config
	config.MetricRegistry = sarama.NewConfig().MetricRegistry
	return &config
}

// use returns the producer, connecting it if need be. The caller says when it is done with it.
func (k *kafkaBroker) use(ctx context.Context) (*producer, func(), error) {
	for {
		k.mu.Lock()
		if k.closed {
			k.mu.Unlock()
			return nil, nil, errClosed
		}
		if p := k.producer; p != nil {
			k.sending.Add(1)
			k.mu.Unlock()
			return p, k.sending.Done, nil
		}
		if k.dialing == nil {
			k.dialing = &dialing{done: make(chan struct{})}
			go k.dial(k.dialing)
		}
		d := k.dialing
		k.mu.Unlock()

		select {
		case <-d.done:
			if d.err != nil {
				return nil, nil, d.err
			}
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (k *kafkaBroker) dial(d *dialing) {
	p, err := k.connect()
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil && k.closed {
		go func() { _, _ = p.Close(), p.client.Close() }()
		p, err = nil, errClosed
	}
	k.producer, k.dialing = p, nil
	d.err = err
	close(d.done)
}

func (k *kafkaBroker) connect() (*producer, error) {
	config := k.clientConfig()
	config.Producer.Return.Successes = true
	config.Producer.Return.Errors = true

	c, err := sarama.NewClient(k.opts.addr, config)
	if err != nil {
		return nil, err
	}
	p, err := sarama.NewSyncProducerFromClient(c)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return &producer{SyncProducerContext: p.(sarama.SyncProducerContext), client: c}, nil
}

// Unsubscribe ends each Subscribe and Consume that was called with these topics, and waits for the handlers that are at
// work.
func (k *kafkaBroker) Unsubscribe(ctx context.Context, topics []string) error {
	return k.end(ctx, func(r *reader) bool { return slices.Equal(r.topics, topics) })
}

// Subscribe subscribe
func (k *kafkaBroker) Subscribe(ctx context.Context, topics []string,
	consumerGroup string, handler broker.Handler, autoAck bool,
) error {
	if consumerGroup == "" {
		consumerGroup = k.opts.defaultQueue
	}
	if len(topics) == 0 {
		topics = []string{k.opts.defaultQueue}
	}
	r := newReader(ctx, k.opts.addr, topics, consumerGroup, k.readerConfig(), broker.DefaultGrace)
	r.rest = true
	r.handle = func(sess sarama.ConsumerGroupSession, km *sarama.ConsumerMessage) bool {
		err := handler(&publication{sess: sess, km: km, m: message(km)})
		if err != nil {
			log.With(map[string]any{
				"action": "kafka", "topic": km.Topic, "partition": km.Partition, "offset": km.Offset,
			}).Error("subscriber error %v", err)
		} else if autoAck {
			sess.MarkMessage(km, "")
		}
		return true
	}

	var member sarama.ConsumerGroup
	if !k.opts.lazy {
		var err error
		if member, err = r.join(); err != nil {
			r.stop()
			return err
		}
	}
	return k.start(r, member)
}

// Consume implements [broker.Consumer].
func (k *kafkaBroker) Consume(ctx context.Context, topics []string, group string,
	h broker.MessageHandler, opts broker.ConsumeOptions,
) error {
	grace := opts.Grace
	if grace <= 0 {
		grace = broker.DefaultGrace
	}
	config := k.consumeConfig(opts.FromOldest, grace)
	if err := config.Validate(); err != nil {
		return err
	}

	r := newReader(ctx, k.opts.addr, topics, group, config, grace)
	r.handle = func(sess sarama.ConsumerGroupSession, km *sarama.ConsumerMessage) bool {
		// This is the place of the group from now on. If it had none, the next session would begin at the newest
		// message, and one that has only failed so far would be lost.
		sess.MarkOffset(km.Topic, km.Partition, km.Offset, "")
		if broker.Deliver(sess.Context(), message(km), h, opts) != nil {
			return false // the partition is somebody else's, and the message comes again there
		}
		sess.MarkMessage(km, "")
		return true
	}
	if err := k.start(r, nil); err != nil {
		return err
	}

	<-r.ctx.Done() // that of the caller, Close, or Unsubscribe
	return r.end(context.WithoutCancel(ctx))
}

// start has r read, beginning as member if there is one.
func (k *kafkaBroker) start(r *reader, member sarama.ConsumerGroup) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopping {
		r.stop()
		if member != nil {
			go func() { _ = member.Close() }()
		}
		return errClosed
	}
	k.readers[r] = struct{}{}
	go func() {
		r.run(member)
		k.mu.Lock()
		delete(k.readers, r)
		k.mu.Unlock()
	}()
	return nil
}

// Publish sends msg, and returns when the brokers have it as acks asks. It ends with ctx, and after the timeout of the
// URL; then nothing is known of the message, and it may still be written. The error for a message that is too large is
// marked with [broker.Permanent].
func (k *kafkaBroker) Publish(ctx context.Context, topic string, msg *broker.Message) error {
	if topic == "" {
		topic = k.opts.defaultQueue
	}
	if k.opts.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, k.opts.timeout)
		defer cancel()
	}
	p, done, err := k.use(ctx)
	if err != nil {
		return err
	}
	defer done()

	key := msg.Key
	if key == "" {
		key = uuid.New().String()
	}
	headers := make([]sarama.RecordHeader, 0, len(msg.Header))
	for k, v := range msg.Header {
		headers = append(headers, sarama.RecordHeader{
			Key:   []byte(k),
			Value: []byte(v),
		})
	}
	_, _, err = p.SendMessageContext(ctx, &sarama.ProducerMessage{
		Topic:   topic,
		Value:   sarama.ByteEncoder(msg.Body),
		Headers: headers,
		Key:     sarama.StringEncoder(key),
	})
	// The first is what the client says to one that is too large, the second what the topic says.
	if _, ok := errors.AsType[sarama.ConfigurationError](err); ok || errors.Is(err, sarama.ErrMessageSizeTooLarge) {
		return broker.Permanent(err)
	}
	return err
}

func message(km *sarama.ConsumerMessage) *broker.Message {
	header := make(map[string]string, len(km.Headers))
	for _, v := range km.Headers {
		header[string(v.Key)] = string(v.Value)
	}
	return &broker.Message{
		Header: header, Body: km.Value, Key: string(km.Key),
		Topic: km.Topic, Partition: km.Partition, Offset: km.Offset, Time: km.Timestamp,
	}
}
