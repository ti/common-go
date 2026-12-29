package kafka

import (
	"context"
	"errors"
	"fmt"

	"github.com/IBM/sarama"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/broker"
)

// Progress implements [broker.Tracker].
func (k *kafkaBroker) Progress(ctx context.Context, topic, group string) ([]broker.Progress, error) {
	p, done, err := k.use(ctx)
	if err != nil {
		return nil, err
	}
	type answer struct {
		places []broker.Progress
		err    error
	}
	answers := make(chan answer, 1)
	go func() { // the client does not know of ctx
		defer done()
		places, err := progress(p.client, topic, group)
		answers <- answer{places, err}
	}()
	select {
	case a := <-answers:
		return a.places, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func progress(client sarama.Client, topic, group string) ([]broker.Progress, error) {
	admin, err := sarama.NewClusterAdminFromClient(client) // it is not closed: that would close the client
	if err != nil {
		return nil, err
	}
	count, err := partitionsOf(admin, topic)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, status.Errorf(codes.NotFound, "kafka: there is no topic %s", topic)
	}
	partitions := make([]int32, count)
	for p := range count {
		partitions[p] = p
	}

	// The newest are asked for last: or a group could be further than the topic.
	committed, err := admin.ListConsumerGroupOffsets(group, map[string][]int32{topic: partitions})
	if err != nil {
		return nil, err
	}
	oldest, err := offsets(client, admin, topic, count, sarama.OffsetOldest)
	if err != nil {
		return nil, err
	}
	newest, err := offsets(client, admin, topic, count, sarama.OffsetNewest)
	if err != nil {
		return nil, err
	}

	places := make([]broker.Progress, count)
	for p := range count {
		block := committed.GetBlock(topic, p)
		if block == nil {
			return nil, sarama.ErrIncompleteResponse
		}
		if !errors.Is(block.Err, sarama.ErrNoError) {
			return nil, block.Err
		}
		next := block.Offset // -1: none
		if next < oldest[p] || next > newest[p] {
			next = oldest[p] // the topic may have been deleted and made anew
		}
		places[p] = broker.Progress{Partition: p, Next: next, End: newest[p]}
	}
	return places, nil
}

// offsets returns the oldest or the newest offset of each partition.
func offsets(client sarama.Client, admin sarama.ClusterAdmin, topic string, partitions int32, which int64) ([]int64, error) {
	asked := make(map[int32]int64, partitions)
	for p := range partitions {
		asked[p] = which
	}
	answer, err := admin.ListOffsets(map[string]map[int32]int64{topic: asked}, nil)
	found := make([]int64, partitions)
	for p := range partitions {
		one := answer[topic][p]
		switch {
		case err != nil:
		case one == nil:
			err = sarama.ErrIncompleteResponse
		case one.Err != nil && !errors.Is(one.Err, sarama.ErrNoError):
			err = fmt.Errorf("kafka: topic %s, partition %d: %w", topic, p, one.Err)
		default:
			found[p] = one.Offset
		}
	}
	if err != nil {
		_ = client.RefreshMetadata(topic) // the partition may have another leader, and the next call has to ask that one
		return nil, err
	}
	return found, nil
}
