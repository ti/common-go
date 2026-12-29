package kafka

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/IBM/sarama"
)

// The brokers name a new partition before its leader takes messages for it. EnsureTopics waits for the leader.
func TestEnsureTopicsWaitsForTheLeaders(t *testing.T) {
	server := play(t, 0, 0, nil)
	var apis []sarama.ApiVersionsResponseKey
	for _, key := range []int16{2, 3, 18, 37} { // for the offsets, the topics, the versions and new partitions
		apis = append(apis, sarama.ApiVersionsResponseKey{ApiKey: key, MaxVersion: 5})
	}
	// is has the brokers name so many partitions of "events", and the leader of the last one answer or not.
	is := func(partitions int32, answers bool) {
		topics := sarama.NewMockMetadataResponse(t).SetBroker(server.Addr(), 1).SetController(1)
		ends := &sarama.OffsetResponse{Version: 5}
		for p := range partitions {
			topics.SetLeader("events", p, 1)
			ends.AddTopicPartition("events", p, 0)
		}
		if !answers {
			ends.Blocks["events"][partitions-1].Err = sarama.ErrNotLeaderForPartition
		}
		server.SetHandlerByMap(map[string]sarama.MockResponse{
			"ApiVersionsRequest":      sarama.NewMockApiVersionsResponse(t).SetApiKeys(apis),
			"MetadataRequest":         topics,
			"CreatePartitionsRequest": sarama.NewMockCreatePartitionsResponse(t),
			"OffsetRequest":           sarama.NewMockWrapper(ends),
		})
	}
	asked := func(what func(any) bool) (n int) {
		for _, r := range server.History() {
			if what(r.Request) {
				n++
			}
		}
		return n
	}
	begin := func(ctx context.Context) chan error {
		done := make(chan error, 1)
		go func() {
			done <- EnsureTopics(ctx, parse(t, "kafka://"+server.Addr()+"?v=2.4.0"), Topic{Name: "events", Partitions: 2})
		}()
		return done
	}

	is(1, true)
	done := begin(t.Context())
	eventually(t, "it asks for one more partition", 5*time.Second, func() bool {
		return asked(func(r any) bool { _, ok := r.(*sarama.CreatePartitionsRequest); return ok }) == 1
	})
	is(2, false)
	eventually(t, "it asks the leaders again and again", 5*time.Second, func() bool {
		return asked(func(r any) bool { _, ok := r.(*sarama.OffsetRequest); return ok }) > 2
	})
	select {
	case err := <-done:
		t.Fatalf("it has returned before the leader of the new partition takes messages: %v", err)
	default:
	}
	is(2, true)
	if err := receive(t, done); err != nil {
		t.Error(err)
	}

	// A leader that does not come is an error that says so.
	is(1, true)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := receive(t, begin(ctx)); err == nil {
		t.Error("a partition that never comes, and no error")
	} else if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "events: it cannot be used yet") {
		t.Errorf("a partition that never comes: %v", err)
	}
}
