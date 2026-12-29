package broker

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// redriveLooks is how often [Broker.Redrive] looks how far it is.
const redriveLooks = 500 * time.Millisecond

// Redrive gives another chance to what [Broker.DeadLetters] has put into topic: it publishes each message to the topic
// that it came from, as it was, and returns how many went. Call it when the reason is gone, for example in a command of
// the service.
//
//   - It ends with the last message that was there when it began. One that is given up again comes back to topic, and is
//     for the next call.
//   - group remembers what went, so each call takes what has come since the last one. Give it a name of its own.
//   - A message comes behind those that were published with its key in the meantime.
//   - A message can go twice when Redrive is interrupted. Its handler has to have the effect of once anyway
//     ([Broker.Consume]).
//   - One that was put away without its body, or by something else than DeadLetters, cannot go. It is logged and passed
//     over.
//
// While the broker is away it waits, for as long as ctx allows. What has become of the messages is for their readers to
// say: [Broker.Progress] tells when they are through.
func (b *Broker) Redrive(ctx context.Context, topic, group string) (int, error) {
	places, err := b.Progress(ctx, topic, group)
	if err != nil {
		return 0, err
	}
	ends := make(map[int32]int64, len(places))
	for _, p := range places {
		ends[p.Partition] = p.End
	}
	isOver := func(places []Progress) bool {
		return !slices.ContainsFunc(places, func(p Progress) bool { return p.Next < ends[p.Partition] })
	}
	if isOver(places) {
		return 0, nil
	}

	reading, stop := context.WithCancel(ctx)
	defer stop()
	var went atomic.Int64
	ended := make(chan error, 1)
	go func() {
		ended <- b.Consume(reading, []string{topic}, group, func(ctx context.Context, m *Message) error {
			if m.Offset >= ends[m.Partition] {
				<-reading.Done() // it keeps its place for the next call
				return reading.Err()
			}
			if err := b.sendBack(ctx, m); err != nil {
				return err
			}
			went.Add(1)
			return nil
		}, ConsumeOptions{FromOldest: true})
	}()

	look := time.NewTicker(redriveLooks)
	defer look.Stop()
	for {
		select {
		case err := <-ended:
			return int(went.Load()), cmp.Or(errors.Join(err, ctx.Err()), errors.New("broker: it was closed before all messages went"))
		case <-look.C:
		}
		// An error is no reason to end: Consume waits for the broker too.
		if places, err := b.Progress(ctx, topic, group); err == nil && isOver(places) {
			stop()
			return int(went.Load()), <-ended
		}
	}
}

// sendBack publishes a message of [Broker.DeadLetters] to the topic that it came from.
func (b *Broker) sendBack(ctx context.Context, m *Message) error {
	switch {
	case m.Header[HeaderDeadTopic] == "":
		return Permanent(errors.New("it does not say which topic it came from"))
	case m.Header[HeaderDeadBody] != "":
		return Permanent(errors.New("it was put away without its body"))
	}
	header := maps.Clone(m.Header)
	maps.DeleteFunc(header, func(name, _ string) bool { return strings.HasPrefix(name, deadPrefix) })
	return b.Publish(ctx, m.Header[HeaderDeadTopic], &Message{Key: m.Key, Header: header, Body: m.Body})
}
