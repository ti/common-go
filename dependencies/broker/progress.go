package broker

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Progress is how far a group is in one partition of a topic.
type Progress struct {
	Partition int32
	// Next is the offset of the first message that the group has not done. A group that has no place in the partition,
	// or whose place is gone with the messages that were there, has that of the oldest message.
	Next int64
	// End is the offset that the next message will get.
	End int64
}

// Lag is how many messages of the partition the group has not done yet.
func (p Progress) Lag() int64 { return p.End - p.Next }

// Tracker is what an [MQ] has on top of its interface when [Broker.Progress] works with it.
type Tracker interface {
	Progress(ctx context.Context, topic, group string) ([]Progress, error)
}

// Progress returns how far a group is in each partition of a topic: to measure what waits, or to see when all is done
// that was published until now. What [Broker.Consume] has handled counts when it is committed, within a second.
//
// It asks the brokers each time, so do not call it for every message. A topic that is not there is a NotFound error.
func (b *Broker) Progress(ctx context.Context, topic, group string) ([]Progress, error) {
	t, ok := b.MQ.(Tracker)
	if !ok {
		return nil, status.Errorf(codes.Unimplemented, "broker: %T does not implement Progress", b.MQ)
	}
	if topic == "" || group == "" {
		return nil, status.Error(codes.InvalidArgument, "broker: Progress needs a topic and a group")
	}
	return t.Progress(ctx, topic, group)
}
