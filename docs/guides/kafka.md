# Kafka

Package `dependencies/broker` publishes and receives messages, and `dependencies/broker/kafka` does it with Kafka.

```go
import (
	"github.com/ti/common-go/dependencies/broker"
	_ "github.com/ti/common-go/dependencies/broker/kafka"
)

type Dependencies struct {
	dependencies.Dependency
	Events *broker.Broker // events: kafka://kafka-0:9092,kafka-1:9092?v=4.2.0&idempotent=true&timeout=5s
}
```

| You need | Use |
|---|---|
| Handle every message, in order, and lose none | [`Consume`](#consume) |
| Give what a handler could not do another chance, once it can | [`Redrive`](#another-chance) |
| Measure what waits, or see when all is done | [`Progress`](#how-far-a-group-is) |
| Hear of something while the process runs, where a message may be lost (a cache) | [`Subscribe`](#subscribe) |
| Topics that have their settings before the first message | [`kafka.EnsureTopics`](#topics) |
| Something else that Kafka has: transactions, a position of your own | [A client of your own](dependencies.md#a-kafka-client-of-your-own) |

## The URL

`kafka://user:password@b1:9092,b2:9092/default-topic?v=4.2.0&tls=true`

| Parameter | What it says | Without it |
|---|---|---|
| `v=4.2.0` | The version of the brokers | `2.0.0` |
| `tls=true`, `ca=/path/ca.crt` | The connection is encrypted; the authorities that may have signed the certificates of the brokers | In clear; those of the system |
| `acks=all` | Who has a message before it counts as published: `all` replicas that are in step, the leader (`1`), or nobody (`0`) | `1`: a message is lost when the leader dies before the others have it |
| `idempotent=true` | A message that the client sends twice, because an answer was lost, is written once, and the order is kept. It includes `acks=all` | It can be there twice |
| `maxMessageBytes=3145728` | The largest message, with its key and headers. The [limit of the topic](#topics) must not be lower: messages that are sent together are refused together | `1048576` |
| `timeout=5s` | How long a broker may take to answer, and how long `Publish` waits | 30 s for each answer, and `Publish` waits as long as its context |
| `lazy=true` | The service starts while Kafka is away, and connects when it needs to | It does not start |

## Publish

```go
err := s.Events.Publish(ctx, "orders", &broker.Message{
	Key:    order.ID, // what belongs together stays in order
	Header: map[string]string{"kind": "created", "id": eventID},
	Body:   body,
})
```

- Messages with the same `Key` are in one partition, and are received in the order in which they were published. Without a key a message goes to any partition.
- An error does not say that the message will not arrive: the answer can be what was lost. Publish it again, and give it an ID by which the receiver knows it.
- `broker.IsPermanent(err)`: the message is too large, and will be the next time. After any other error try again later. When Kafka was away, `Publish` fails for up to ten seconds more, at once.
- While Kafka is away a call waits for up to `timeout`. A server that publishes for its callers should limit how many wait at the same time.

## Consume

```go
background.Loop("billing.orders", func(ctx context.Context) error {
	return s.Events.Consume(ctx, []string{"orders"}, "billing", s.onOrder, broker.ConsumeOptions{
		FromOldest:  true,
		MaxAttempts: 8,
		DeadLetter:  s.Events.DeadLetters("orders.dead"),
	})
})

func (s *Service) onOrder(ctx context.Context, m *broker.Message) error {
	var order Order
	if err := json.Unmarshal(m.Body, &order); err != nil {
		return broker.Permanent(err) // another attempt will not change that
	}
	return s.bill(ctx, m.Header["id"], &order)
}
```

The readers of a group, `billing` here, share the partitions of the topic. A partition has one reader at a time, which handles one message after the other; different partitions are handled at the same time. So a service scales with replicas up to the number of partitions.

| The handler | What happens |
|---|---|
| returns nil | The message is done, and the next one comes |
| returns an error, or panics | It gets the same message again after 1s, 2s, 4s ... one minute (`Backoff`). What comes after it in the partition waits. After `MaxAttempts` the message is given up; without `MaxAttempts` never |
| returns `broker.Unavailable(err)` | As above, but the attempt does not count. For what says nothing about the message: the database is away. Without it an outage gives up one message after the other |
| returns `broker.Permanent(err)` | The message is given up at once |

**A message can come twice.** What was handled is committed every second, when readers come or go, and at the end; a process that dies has not committed the last second. The handler has to have the effect of once: write the ID of the message in the transaction that does the work, and leave when it is there already.

**`FromOldest`** has a new group begin at the oldest message. Without it, it begins at what is published after it was given its first message, and that is rarely what a service wants that must not miss one.

**The name of a group** is one for all topics of the cluster. Readers of different topics that share a name stop each other whenever one of them starts or ends: give each `Consume` a name of its own.

**At shutdown** the handler that is at work has `Grace` (10 s) to finish; then its context ends. What it has done is committed, and the other readers have the partitions at once.

### What was given up

`DeadLetter` gets the message and the error, and is called again until it succeeds: until then the message keeps its place. `DeadLetters(topic)` publishes it there, as it was, with more headers:

| Header | |
|---|---|
| `dead-letter-reason` | The text of the error, at most 1 KiB; `panic` for a panic, whose value is in the log only |
| `dead-letter-attempts` | How often it was tried |
| `dead-letter-topic`, `dead-letter-partition`, `dead-letter-offset`, `dead-letter-time` | Where it was, and when it was published |
| `dead-letter-body` | `left out`, if the message was too large with these headers. Its body can still be read where it was |

Whoever reads the topic reads the reason. An error of a database can quote what others must not see, so say it in words of your own where that matters:

```go
put := s.Events.DeadLetters("orders.dead")
opts.DeadLetter = func(ctx context.Context, m *broker.Message, reason error) error {
	return put(ctx, m, errors.New(kindOf(reason)))
}
```

Nobody reads such a topic by itself: watch how many messages it has. Each one is an `ERROR` in the log too (`action: broker.Consume`), with its topic, partition and offset and nothing of what is in it.

### Another chance

When the reason is gone, because the handler was repaired for example, `Redrive` publishes the messages to the topic that they came from, as they were. It belongs into a command of the service that somebody runs:

```go
n, err := s.Events.Redrive(ctx, "orders.dead", "billing.redrive")
log.Info("%d messages were put back", n)
```

- It ends with the last message that was there when it began. One that is given up again is in `orders.dead` once more, for the next call: nothing goes round and round.
- The group remembers what went. Give it a name of its own, and the same one each time.
- A message comes behind those that were published with its key in the meantime. A handler that must not go back to an older state has to look at what it has.
- A message can go twice when `Redrive` is interrupted. It has the header by which the handler knows it, so the second time has no effect.
- What was put away without its body, or by something else than `DeadLetters`, cannot go. It is an `ERROR` in the log and stays where it is.

## How far a group is

```go
places, err := s.Events.Progress(ctx, "orders", "billing")
for _, p := range places {
	waits += p.Lag() // messages of this partition that are not done yet
}
```

What is handled counts when it is committed, within a second. To see when all is done that was published until now, keep `End` of each partition and ask again until `Next` has reached it. With the topic and the group of `Redrive` it says how many messages wait for another chance. Each call asks the brokers: that is right for a metric that is read every few seconds, and too much for every message.

## Topics

```go
err := kafka.EnsureTopics(ctx, s.Events.URI(),
	kafka.Topic{Name: "orders", Partitions: 12, Replicas: 3, Retention: 7 * 24 * time.Hour, MaxMessageBytes: 3 << 20,
		Config: map[string]string{"min.insync.replicas": "2"}},
	kafka.Topic{Name: "orders.dead", Partitions: 1, Replicas: 3, Retention: 30 * 24 * time.Hour, MaxMessageBytes: 3 << 20},
)
```

It makes what is missing and changes the settings that differ; the number of replicas is for a new topic only. Several replicas of a service can call it each time they start, before the first message is published or read: a cluster that makes topics on their first use makes them with settings of its own. When it returns, the leader of each partition that it has made takes messages, so the first one can go at once.

- **Partitions** can grow and never shrink. When they grow, some keys go to another partition, and what comes there can be handled before what is still in the old one.
- **Retention.** Kafka deletes whole files, never single messages, and begins a new file after a week or a gigabyte. A topic with few messages would keep them for a week longer than asked for. `Retention` sets the age of a file too (`segment.ms`), so it is an eighth and some minutes longer at most.
- **`acks=all`** means the replicas that are in step, and that can be one. With `min.insync.replicas` of 2 and three replicas a message is on two machines before it counts, and one of them can be away.

## When Kafka is away

`Consume` and `Subscribe` go on when it is back; nobody has to do anything. Until then the log has an `ERROR` for each attempt (`nothing is read, next attempt in ...`), after 1s, 2s, 4s and then about every 8 seconds.

A handler that is at work is not disturbed. When it needs longer than the brokers wait for a reader that they do not hear of (10 s), another one may get the same message.

## Subscribe

`Subscribe` returns at once and hands each message to the handler as it comes. A message whose handler fails is logged and passed over, and a new group begins at the newest message. It ends with its context, with `Unsubscribe` and with `Close`; these wait for a handler that is at work.

## Tests

`broker.Deliver` has the rules for attempts, pauses and giving up, and needs no Kafka: test a handler with it and `testing/synctest`. The tests of the package itself run against a Kafka when `TEST_KAFKA_URI=kafka://127.0.0.1:9092` is set.
