package broker

import (
	"context"
	"errors"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/background"
	"github.com/ti/common-go/log"
)

// DefaultGrace is [ConsumeOptions.Grace] when it is not set.
const DefaultGrace = 10 * time.Second

// MessageHandler handles one message of [Broker.Consume]. It has to return soon after ctx has ended, and must not change
// the message: the next attempt gets the same one. The text of its error goes to the log.
type MessageHandler func(ctx context.Context, m *Message) error

// ConsumeOptions configure [Broker.Consume]. With the zero value a message is given to the handler until it succeeds.
type ConsumeOptions struct {
	// FromOldest has a group begin at the oldest message where it has no place in a partition yet: when the group is
	// new, when the partition is, and when the messages at its place are gone. Otherwise it begins there with what is
	// published from then on, and passes over what was published before. It has a place once it was given a message.
	FromOldest bool
	// MaxAttempts is how often a message is given to the handler before it is given up. An attempt that ends with an
	// [Unavailable] error does not count. 0: only a [Permanent] error gives a message up. The count is kept in memory
	// and begins again when readers come or go, so a message that ends the process each time is never given up.
	MaxAttempts int
	// Backoff returns the pause before the next attempt, given the number of attempts made so far (1 after the first
	// failure). Default [background.DefaultBackoff]: 1s, 2s, 4s, ... one minute.
	Backoff func(attempt int) time.Duration
	// DeadLetter puts away a message that is given up, for example into another topic ([Broker.DeadLetters]). Until it
	// returns nil it is called again, after the same pauses, and the message keeps its place. Without DeadLetter a
	// message that is given up is logged and passed over.
	DeadLetter func(ctx context.Context, m *Message, reason error) error
	// Grace is what a handler that is at work has left when Consume has to end, or when the partition goes to another
	// reader. After that its context ends. Default [DefaultGrace].
	Grace time.Duration
}

// Consumer is what an [MQ] has on top of its interface when [Broker.Consume] works with it. An implementation gives
// each message to [Deliver], and moves on when that returns nil.
type Consumer interface {
	Consume(ctx context.Context, topics []string, group string, h MessageHandler, opts ConsumeOptions) error
}

// Consume gives the messages of topics to h, and loses none. It blocks until ctx ends; run it with background.Loop.
//
//   - The readers of a group, in one process or in many, share the partitions of the topics. h is called for several
//     partitions at the same time, and within a partition for one message after the other, in their order.
//   - When h fails or panics, it gets the same message again after a pause. What comes after it in the partition waits,
//     and is not marked as done either, until h has succeeded or the message is given up ([ConsumeOptions.MaxAttempts],
//     [Permanent]) and put away.
//   - A message can come more than once: what was handled is committed every second, when a partition goes to another
//     reader and at the end, and a process can die in between. h has to have the effect of once.
//   - While the broker is away it waits, with growing pauses, and then goes on. That is no error.
//   - When ctx ends it takes no more messages. A handler that is at work has [ConsumeOptions.Grace] to finish, what it
//     has done is committed, and the partitions go to the other readers at once. Then Consume returns nil.
//
// Closing the broker ends it too, in the same way. An error means that it could not begin, or that at the end a handler
// did not return or the last commit did not get through: then the messages in question come again.
func (b *Broker) Consume(ctx context.Context, topics []string, group string, h MessageHandler, opts ConsumeOptions) error {
	c, ok := b.MQ.(Consumer)
	if !ok {
		return status.Errorf(codes.Unimplemented, "broker: %T does not implement Consume", b.MQ)
	}
	if len(topics) == 0 || slices.Contains(topics, "") || group == "" || h == nil {
		return status.Error(codes.InvalidArgument, "broker: Consume needs topics, a group and a handler")
	}
	return c.Consume(ctx, topics, group, h, opts)
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as one that another attempt will not change, because of the message itself: it cannot be read, for
// example. [Broker.Consume] gives the message up at once. Permanent(nil) is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err was marked with [Permanent].
func IsPermanent(err error) bool {
	_, ok := errors.AsType[*permanentError](err)
	return ok
}

type unavailableError struct{ err error }

func (e *unavailableError) Error() string { return e.err.Error() }
func (e *unavailableError) Unwrap() error { return e.err }

// Unavailable marks err as one that says nothing about the message, because something that the handler needs is away: its
// database, for example. [Broker.Consume] tries again for as long as it takes, whatever [ConsumeOptions.MaxAttempts]
// says. Without the mark an outage gives up one message after the other. Unavailable(nil) is nil.
func Unavailable(err error) error {
	if err == nil {
		return nil
	}
	return &unavailableError{err: err}
}

// IsUnavailable reports whether err was marked with [Unavailable].
func IsUnavailable(err error) bool {
	_, ok := errors.AsType[*unavailableError](err)
	return ok
}

// Deliver gives m to h until it is done with, as opts says. It returns nil when h has succeeded, and when m was given up
// and put away. When ctx ends before that it returns an error, and m belongs to the next reader. It is for the
// implementations of [Consumer]; their ctx ends when the reader stops or loses the partition.
func Deliver(ctx context.Context, m *Message, h MessageHandler, opts ConsumeOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	work, end := opts.work(ctx)
	defer end()

	counted := 0
	for attempt := 1; ; attempt++ {
		m.Attempt = attempt
		err := protect(func() error { return h(work, m) })
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err // it may have failed because it had to stop
		}
		if !IsUnavailable(err) {
			counted++
		}
		if IsPermanent(err) || (opts.MaxAttempts > 0 && counted >= opts.MaxAttempts) {
			return opts.giveUp(ctx, work, m, err)
		}
		pause := opts.pause(attempt)
		about(ctx, m, err).Warn("a message is tried again in %s: %v", pause.Round(time.Millisecond), err)
		if !wait(ctx, pause) {
			return err
		}
	}
}

func (o *ConsumeOptions) giveUp(ctx, work context.Context, m *Message, reason error) error {
	if o.DeadLetter == nil {
		about(ctx, m, reason).Error("a message is given up and passed over: %v", reason)
		return nil
	}
	for attempt := 1; ; attempt++ {
		err := protect(func() error { return o.DeadLetter(work, m, reason) })
		if err == nil {
			about(ctx, m, reason).Error("a message is given up: %v", reason)
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		pause := o.pause(attempt)
		about(ctx, m, err).Error("a message that is given up cannot be put away, next attempt in %s: %v", pause.Round(time.Millisecond), err)
		if !wait(ctx, pause) {
			return err
		}
	}
}

func (o *ConsumeOptions) pause(attempt int) time.Duration {
	if o.Backoff == nil {
		return background.DefaultBackoff(attempt)
	}
	return o.Backoff(attempt)
}

// work returns the context of a handler: it has the values of ctx, and ends Grace after it.
func (o *ConsumeOptions) work(ctx context.Context) (context.Context, func()) {
	grace := o.Grace
	if grace <= 0 {
		grace = DefaultGrace
	}
	work, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		if wait(work, grace) {
			cancel(context.Cause(ctx))
		}
	})
	return work, func() {
		stop()
		cancel(nil)
	}
}

// wait reports whether d has passed; otherwise ctx has ended.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// noRecovery is as in package background: PANIC_RECOVERY=false lets a panic end the process.
var noRecovery = os.Getenv("PANIC_RECOVERY") == "false"

// protect turns a panic of fn into an error: otherwise one message would end one process after the other.
func protect(fn func() error) (err error) {
	if !noRecovery {
		defer func() {
			if r := recover(); r != nil {
				err = &background.PanicError{Value: r, Stack: debug.Stack()}
			}
		}()
	}
	return fn()
}

// about is a logger that names the place of a message, and nothing of what is in it.
func about(ctx context.Context, m *Message, err error) log.StdLogger {
	fields := map[string]any{
		"action": "broker.Consume", "topic": m.Topic, "partition": m.Partition, "offset": m.Offset, "attempt": m.Attempt,
	}
	if p, ok := errors.AsType[*background.PanicError](err); ok {
		fields["stack"] = string(p.Stack)
	}
	return log.Extract(ctx).With(fields)
}

// The headers that a message has in the topic of [Broker.DeadLetters], next to its own.
const (
	HeaderDeadReason    = "dead-letter-reason"
	HeaderDeadAttempts  = "dead-letter-attempts"
	HeaderDeadTopic     = "dead-letter-topic"
	HeaderDeadPartition = "dead-letter-partition"
	HeaderDeadOffset    = "dead-letter-offset"
	HeaderDeadTime      = "dead-letter-time" // when the message was published first, RFC 3339
	HeaderDeadBody      = "dead-letter-body" // "left out", if it was too large
)

// deadPrefix is what the names of these headers begin with.
const deadPrefix = "dead-letter-"

// maxReason keeps a long error from making a message larger than the topic takes.
const maxReason = 1 << 10

// DeadLetters returns a [ConsumeOptions.DeadLetter] that publishes the message to topic, with its key, its headers and its
// body, and says in more headers where it came from, how often it was tried and why it was given up.
//
// The reason is the text of the error, at most 1 KiB of it, and whoever may read the topic can read it. Where the text
// can quote what others must not see, call the returned function with an error of your own.
//
// With these headers a message can be too large, if it was at the limit before (they take up to 2 KiB). Then it goes
// without its body, which can still be read at the place that the headers name.
//
// The way back is [Broker.Redrive].
func (b *Broker) DeadLetters(topic string) func(ctx context.Context, m *Message, reason error) error {
	return func(ctx context.Context, m *Message, reason error) error {
		header := make(map[string]string, len(m.Header)+7)
		maps.Copy(header, m.Header)
		header[HeaderDeadReason] = reasonText(reason)
		header[HeaderDeadAttempts] = strconv.Itoa(m.Attempt)
		header[HeaderDeadTopic] = m.Topic
		header[HeaderDeadPartition] = strconv.Itoa(int(m.Partition))
		header[HeaderDeadOffset] = strconv.FormatInt(m.Offset, 10)
		header[HeaderDeadTime] = m.Time.UTC().Format(time.RFC3339Nano)
		err := b.Publish(ctx, topic, &Message{Key: m.Key, Header: header, Body: m.Body})
		if IsPermanent(err) && len(m.Body) > 0 {
			header[HeaderDeadBody] = "left out" // or the partition would wait for this message for ever
			err = b.Publish(ctx, topic, &Message{Key: m.Key, Header: header})
		}
		return err
	}
}

func reasonText(reason error) string {
	if _, ok := errors.AsType[*background.PanicError](reason); ok {
		return "panic" // its value stays in the log
	}
	text := reason.Error()
	if len(text) > maxReason {
		text = text[:maxReason]
	}
	return strings.ToValidUTF8(text, "")
}
