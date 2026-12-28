package broker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/background"
)

var errHandler = errors.New("the handler has failed")

func received() *Message {
	return &Message{
		Key: "conversation-1", Header: map[string]string{"kind": "created"}, Body: []byte("body"),
		Topic: "events", Partition: 3, Offset: 42, Time: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC),
	}
}

// doubling is 1s, 2s, 4s, ... without the jitter of the default.
func doubling(attempt int) time.Duration { return time.Second << (attempt - 1) }

func TestDeliverGivesTheSameMessageAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := received()
		began := time.Now()
		var at []time.Duration
		err := Deliver(t.Context(), m, func(_ context.Context, got *Message) error {
			if got != m || got.Attempt != len(at)+1 {
				t.Errorf("attempt %d: %p, attempt %d of it", len(at)+1, got, got.Attempt)
			}
			if at = append(at, time.Since(began)); len(at) < 4 {
				return errHandler
			}
			return nil
		}, ConsumeOptions{Backoff: doubling})
		if err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second}; !slices.Equal(at, want) {
			t.Errorf("attempts at %v, want %v", at, want)
		}
	})
}

// Without any option a message is never given up, and the pauses stay below one that an operator would wait for.
func TestDeliverWithoutOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		last, longest, attempts := time.Now(), time.Duration(0), 0
		err := Deliver(t.Context(), received(), func(context.Context, *Message) error {
			if attempts++; attempts > 1 && time.Since(last) < 500*time.Millisecond {
				t.Errorf("attempt %d after %s", attempts, time.Since(last))
			}
			longest, last = max(longest, time.Since(last)), time.Now()
			if attempts < 100 {
				return errHandler
			}
			return nil
		}, ConsumeOptions{})
		if err != nil || attempts != 100 || longest > 75*time.Second {
			t.Errorf("%d attempts, the longest pause %s: %v", attempts, longest, err)
		}
	})
}

func TestDeliverGivesUp(t *testing.T) {
	for name, test := range map[string]struct {
		opts     ConsumeOptions
		errs     []error // of the attempts; the last one is that of all that follow
		attempts int
	}{
		"after the last attempt": {ConsumeOptions{MaxAttempts: 3}, []error{errHandler}, 3},
		"permanent":              {ConsumeOptions{}, []error{errHandler, fmt.Errorf("decode: %w", Permanent(errHandler))}, 2},
		"an outage does not count": {
			ConsumeOptions{MaxAttempts: 2},
			append(slices.Repeat([]error{fmt.Errorf("save: %w", Unavailable(errHandler))}, 10), errHandler), 12,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := received()
				attempts := 0
				h := func(context.Context, *Message) error {
					attempts++
					return test.errs[min(attempts, len(test.errs))-1]
				}

				// It is put away once that succeeds, and not before.
				var at []time.Duration
				var gaveUp time.Time
				opts := test.opts
				opts.Backoff = doubling
				opts.DeadLetter = func(_ context.Context, got *Message, reason error) error {
					if len(at) == 0 {
						gaveUp = time.Now()
					}
					if got != m || got.Attempt != test.attempts || !errors.Is(reason, errHandler) {
						t.Errorf("put away: %+v, %v", got, reason)
					}
					if at = append(at, time.Since(gaveUp)); len(at) < 3 {
						return errors.New("the other topic is away")
					}
					return nil
				}
				if err := Deliver(t.Context(), m, h, opts); err != nil || attempts != test.attempts {
					t.Errorf("%d attempts, want %d: %v", attempts, test.attempts, err)
				}
				if want := []time.Duration{0, time.Second, 3 * time.Second}; !slices.Equal(at, want) {
					t.Errorf("put away at %v, want %v", at, want)
				}

				// With nowhere to put it, it is passed over.
				attempts, opts.DeadLetter = 0, nil
				if err := Deliver(t.Context(), received(), h, opts); err != nil || attempts != test.attempts {
					t.Errorf("without DeadLetter: %d attempts, want %d: %v", attempts, test.attempts, err)
				}
			})
		})
	}
}

// A message whose reader has to stop is not given up, whatever the handler says: the next reader gets it.
func TestDeliverWhenTheReaderStops(t *testing.T) {
	never := func(context.Context, *Message, error) error {
		t.Error("the message was given up")
		return nil
	}
	opts := ConsumeOptions{MaxAttempts: 1, DeadLetter: never, Grace: 5 * time.Second, Backoff: doubling}

	t.Run("before the first attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := Deliver(ctx, received(), func(context.Context, *Message) error {
			t.Error("the handler was called")
			return nil
		}, opts)
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})

	t.Run("in a pause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			began, attempts := time.Now(), 0
			err := Deliver(ctx, received(), func(context.Context, *Message) error {
				attempts++
				return errHandler
			}, ConsumeOptions{MaxAttempts: 3, DeadLetter: never, Backoff: doubling})
			if !errors.Is(err, errHandler) || attempts != 2 || time.Since(began) != 2*time.Second {
				t.Errorf("%d attempts in %s: %v", attempts, time.Since(began), err)
			}
		})
	})

	t.Run("in the last attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := Deliver(ctx, received(), func(context.Context, *Message) error {
				time.Sleep(3 * time.Second)
				return Permanent(errHandler)
			}, opts)
			if !errors.Is(err, errHandler) {
				t.Error(err)
			}
		})
	})

	t.Run("while it is put away", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := Deliver(ctx, received(), func(context.Context, *Message) error { return errHandler },
				ConsumeOptions{MaxAttempts: 1, DeadLetter: func(context.Context, *Message, error) error { return errors.New("away") }})
			if err == nil || err.Error() != "away" {
				t.Errorf("a message that is nowhere counts as done: %v", err)
			}
		})
	})
}

func TestDeliverGrace(t *testing.T) {
	type key struct{}
	for grace, want := range map[time.Duration]time.Duration{0: DefaultGrace, 3 * time.Second: 3 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "value"), time.Second)
			defer cancel()

			// A handler that finishes in this time has handled the message.
			err := Deliver(ctx, received(), func(ctx context.Context, _ *Message) error {
				time.Sleep(time.Second + want/2)
				if ctx.Value(key{}) != "value" {
					t.Error("the handler does not have the values of the context")
				}
				return ctx.Err()
			}, ConsumeOptions{Grace: grace})
			if err != nil {
				t.Errorf("a handler that needs half of %s: %v", want, err)
			}
		})
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			began := time.Now()
			err := Deliver(ctx, received(), func(ctx context.Context, _ *Message) error {
				<-ctx.Done()
				return ctx.Err()
			}, ConsumeOptions{Grace: grace})
			if !errors.Is(err, context.Canceled) || time.Since(began) != time.Second+want {
				t.Errorf("a handler that does not finish: %s, %v", time.Since(began), err)
			}
		})
	}
}

func TestDeliverPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		var reason error
		err := Deliver(t.Context(), received(), func(context.Context, *Message) error {
			attempts++
			panic("a value that is nobody's business")
		}, ConsumeOptions{MaxAttempts: 2, DeadLetter: func(_ context.Context, _ *Message, err error) error {
			if reason == nil {
				reason = err
				panic("and here too")
			}
			return nil
		}})
		if _, ok := errors.AsType[*background.PanicError](reason); err != nil || attempts != 2 || !ok {
			t.Errorf("%d attempts, given up because of %v: %v", attempts, reason, err)
		}
	})
}

func TestMarks(t *testing.T) {
	if Permanent(nil) != nil || Unavailable(nil) != nil || IsPermanent(nil) || IsUnavailable(nil) {
		t.Error("nil became an error")
	}
	cause := status.Error(codes.InvalidArgument, "no such kind")
	for _, err := range []error{Permanent(cause), Unavailable(cause)} {
		if err.Error() != cause.Error() || !errors.Is(err, cause) || status.Code(err) != codes.InvalidArgument {
			t.Errorf("the mark hides the error: %v", err)
		}
	}
	if !IsPermanent(fmt.Errorf("a: %w", Permanent(cause))) || IsPermanent(Unavailable(cause)) || IsPermanent(cause) ||
		!IsUnavailable(fmt.Errorf("a: %w", Unavailable(cause))) || IsUnavailable(Permanent(cause)) || IsUnavailable(cause) {
		t.Error("the marks are mixed up")
	}
}

// plain is an MQ as others have written them, before Consume.
type plain struct {
	MQ
	publish func(ctx context.Context, topic string, m *Message) error
}

func (p *plain) Publish(ctx context.Context, topic string, m *Message) error {
	return p.publish(ctx, topic, m)
}

type consumer struct {
	plain
	calls int
}

func (c *consumer) Consume(context.Context, []string, string, MessageHandler, ConsumeOptions) error {
	c.calls++
	return nil
}

func TestConsumeArguments(t *testing.T) {
	h := func(context.Context, *Message) error { return nil }
	b := &Broker{MQ: &plain{}}
	if err := b.Consume(t.Context(), []string{"events"}, "readers", h, ConsumeOptions{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("an MQ without Consume: %v", err)
	}

	c := &consumer{}
	b = &Broker{MQ: c}
	for name, err := range map[string]error{
		"no topics":      b.Consume(t.Context(), nil, "readers", h, ConsumeOptions{}),
		"an empty topic": b.Consume(t.Context(), []string{"events", ""}, "readers", h, ConsumeOptions{}),
		"no group":       b.Consume(t.Context(), []string{"events"}, "", h, ConsumeOptions{}),
		"no handler":     b.Consume(t.Context(), []string{"events"}, "readers", nil, ConsumeOptions{}),
	} {
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := b.Consume(t.Context(), []string{"events"}, "readers", h, ConsumeOptions{}); err != nil || c.calls != 1 {
		t.Errorf("%d calls: %v", c.calls, err)
	}
}

func TestDeadLetters(t *testing.T) {
	var topics []string
	var published []*Message
	var refuse func(m *Message) error
	b := &Broker{MQ: &plain{publish: func(_ context.Context, topic string, m *Message) error {
		if refuse != nil {
			if err := refuse(m); err != nil {
				return err
			}
		}
		topics, published = append(topics, topic), append(published, m)
		return nil
	}}}
	put := b.DeadLetters("events.dead")

	m := received()
	m.Attempt = 7
	if err := put(t.Context(), m, fmt.Errorf("decode: %w", errHandler)); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"kind": "created", HeaderDeadReason: "decode: the handler has failed", HeaderDeadAttempts: "7",
		HeaderDeadTopic: "events", HeaderDeadPartition: "3", HeaderDeadOffset: "42",
		HeaderDeadTime: "2026-01-02T03:04:05.000000006Z",
	}
	if dead := published[0]; topics[0] != "events.dead" || dead.Key != m.Key || string(dead.Body) != "body" || !maps.Equal(dead.Header, want) {
		t.Errorf("%s: %+v", topics[0], dead)
	}
	if len(m.Header) != 1 {
		t.Errorf("the message itself has changed: %v", m.Header)
	}

	// A long reason is cut, and not in the middle of a letter.
	if err := put(t.Context(), m, errors.New("x"+strings.Repeat("é", 5000))); err != nil {
		t.Fatal(err)
	}
	if reason := published[1].Header[HeaderDeadReason]; len(reason) > maxReason || len(reason) < maxReason-1 || !utf8.ValidString(reason) {
		t.Errorf("a reason of %d bytes", len(reason))
	}

	// What a panic says stays in the log.
	if err := put(t.Context(), m, fmt.Errorf("handler: %w", &background.PanicError{Value: "secret"})); err != nil {
		t.Fatal(err)
	}
	if reason := published[2].Header[HeaderDeadReason]; reason != "panic" {
		t.Errorf("the reason of a panic: %q", reason)
	}

	// Too large with these headers: it goes without its body, or its partition would wait for ever.
	refuse = func(m *Message) error {
		if len(m.Body) > 0 {
			return Permanent(errors.New("too large"))
		}
		return nil
	}
	if err := put(t.Context(), m, errHandler); err != nil {
		t.Fatal(err)
	}
	if dead := published[3]; len(dead.Body) != 0 || dead.Header[HeaderDeadBody] != "left out" || dead.Header[HeaderDeadOffset] != "42" {
		t.Errorf("a message that is too large: %+v", dead)
	}

	// Any other error is one to try again, with the body.
	refuse = func(*Message) error { return errHandler }
	if err := put(t.Context(), m, errHandler); !errors.Is(err, errHandler) || len(published) != 4 {
		t.Errorf("%d published: %v", len(published), err)
	}
}
