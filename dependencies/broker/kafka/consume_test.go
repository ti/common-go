package kafka

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/IBM/sarama"

	"github.com/ti/common-go/dependencies/broker"
)

// While a message fails, its own place is the last that is committed, and nothing that comes after it is handled.
func TestConsumeKeepsThePlaceOfAMessageThatFails(t *testing.T) {
	server := play(t, 4, 0, nil)
	b, err := broker.New(t.Context(), "kafka://"+server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var handled []string
	err = b.Consume(ctx, []string{"events"}, "readers", func(_ context.Context, m *broker.Message) error {
		handled = append(handled, string(m.Body))
		if m.Offset == 1 && m.Attempt < 4 {
			return errors.New("not yet")
		}
		if m.Offset == 1 {
			if done := commits(server); !slices.Equal(slices.Compact(done), []int64{1}) {
				t.Errorf("committed while message 1 failed: %v", done)
			}
		}
		if m.Offset == 3 {
			cancel()
		}
		return nil
	}, broker.ConsumeOptions{Backoff: func(int) time.Duration { return 700 * time.Millisecond }})
	if err != nil {
		t.Error(err)
	}
	if want := []string{"0", "1", "1", "1", "1", "2", "3"}; !slices.Equal(handled, want) {
		t.Errorf("handled %v, want %v", handled, want)
	}
	// Consume has returned: everything is committed, and then the group was left.
	if done := commits(server); len(done) < 2 || !slices.Equal(done[len(done)-2:], []int64{4, -1}) {
		t.Errorf("committed at the end: %v", done)
	}
	if err := b.Close(t.Context()); err != nil {
		t.Error(err)
	}
	eventually(t, "nothing is left", 5*time.Second, func() bool { return len(left()) == 0 })
}

// A group without a place begins at the newest message. Its first message has to give it one before it is handled: if it
// only fails, the next session would begin at the newest again, and pass over it.
func TestConsumeKeepsTheFirstMessage(t *testing.T) {
	server := play(t, 5, -1, map[string]sarama.MockResponse{
		"OffsetRequest": sarama.NewMockOffsetResponse(t).SetOffset("events", 0, sarama.OffsetOldest, 0).
			SetOffset("events", 0, sarama.OffsetNewest, 3),
	})
	b, err := broker.New(t.Context(), "kafka://"+server.Addr()+"?lazy=true")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = b.Consume(ctx, []string{"events"}, "readers", func(context.Context, *broker.Message) error {
		cancel()
		return errors.New("not yet")
	}, broker.ConsumeOptions{})
	if err != nil {
		t.Error(err)
	}
	if done := commits(server); !slices.Equal(done, []int64{3, -1}) {
		t.Errorf("committed: %v", done)
	}
}

// A partition that cannot be read must not have the reader back at once: all the others in the group stop for it.
func TestConsumePausesForAPartitionThatCannotBeRead(t *testing.T) {
	server := play(t, 1, 0, map[string]sarama.MockResponse{
		"OffsetRequest": sarama.NewMockWrapper(&sarama.OffsetResponse{
			Version: 3,
			Blocks: map[string]map[int32]*sarama.OffsetResponseBlock{
				"events": {0: {Err: sarama.ErrTopicAuthorizationFailed}},
			},
		}),
	})
	b, err := broker.New(t.Context(), "kafka://"+server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := b.Consume(ctx, []string{"events"}, "readers", func(context.Context, *broker.Message) error { return nil },
		broker.ConsumeOptions{}); err != nil {
		t.Error(err)
	}
	joined := 0
	for _, r := range server.History() {
		if _, ok := r.Request.(*sarama.JoinGroupRequest); ok {
			joined++
		}
	}
	if joined != 2 { // at once, after about one second, and the next one is about two later
		t.Errorf("it has joined %d times in 2 seconds", joined)
	}
}
