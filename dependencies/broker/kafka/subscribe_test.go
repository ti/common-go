package kafka

import (
	"context"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/IBM/sarama"

	"github.com/ti/common-go/dependencies/broker"
)

// play returns a mock of a broker with a topic "events", whose one partition has the messages "0", "1", ..., and a group
// "readers", which has handled those before committed; -1: it has no place yet. other has answers in place of the usual
// ones. No Kafka is needed for that.
func play(t *testing.T, messages int, committed int64, other map[string]sarama.MockResponse) *sarama.MockBroker {
	t.Helper()
	server := sarama.NewMockBrokerAddr(t, 1, "127.0.0.1:0")
	t.Cleanup(server.Close)
	server.SetLatency(5 * time.Millisecond) // it has no fetch that waits for a message

	var apis []sarama.ApiVersionsResponseKey
	for _, key := range []int16{0, 1, 2, 3, 8, 9, 10, 11, 12, 13, 14, 18} {
		apis = append(apis, sarama.ApiVersionsResponseKey{ApiKey: key, MaxVersion: 20})
	}
	fetch := sarama.NewMockFetchResponse(t, 1).SetHighWaterMark("events", 0, int64(messages))
	for i := range messages {
		fetch.SetMessage("events", 0, int64(i), sarama.StringEncoder(strconv.Itoa(i)))
	}
	answers := map[string]sarama.MockResponse{
		"ApiVersionsRequest": sarama.NewMockApiVersionsResponse(t).SetApiKeys(apis),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).SetBroker(server.Addr(), 1).SetController(1).
			SetLeader("events", 0, 1),
		"FindCoordinatorRequest": sarama.NewMockFindCoordinatorResponse(t).
			SetCoordinator(sarama.CoordinatorGroup, "readers", server),
		"JoinGroupRequest": sarama.NewMockJoinGroupResponse(t).SetGroupProtocol(sarama.RangeBalanceStrategyName).
			SetMemberId("reader-1"),
		"SyncGroupRequest": sarama.NewMockSyncGroupResponse(t).SetMemberAssignment(
			&sarama.ConsumerGroupMemberAssignment{Topics: map[string][]int32{"events": {0}}}),
		"HeartbeatRequest":  sarama.NewMockHeartbeatResponse(t),
		"LeaveGroupRequest": sarama.NewMockLeaveGroupResponse(t),
		"OffsetFetchRequest": sarama.NewMockOffsetFetchResponse(t).
			SetOffset("readers", "events", 0, committed, "", sarama.ErrNoError).SetError(sarama.ErrNoError),
		"OffsetCommitRequest": sarama.NewMockOffsetCommitResponse(t),
		"OffsetRequest": sarama.NewMockOffsetResponse(t).SetOffset("events", 0, sarama.OffsetOldest, 0).
			SetOffset("events", 0, sarama.OffsetNewest, int64(messages)),
		"FetchRequest": fetch,
	}
	maps.Copy(answers, other)
	server.SetHandlerByMap(answers)
	return server
}

// left returns the goroutines that the package has started and that are still there.
func left() []string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	return slices.DeleteFunc(strings.Split(string(buf), "\n\n"), func(stack string) bool {
		return !strings.Contains(stack, "created by github.com/ti/common-go/dependencies/broker/kafka.(*")
	})
}

// commits returns what the group has committed, in order, with -1 for the request that leaves the group.
func commits(server *sarama.MockBroker) []int64 {
	var all []int64
	for _, r := range server.History() {
		switch request := r.Request.(type) {
		case *sarama.OffsetCommitRequest:
			if offset, _, err := request.Offset("events", 0); err == nil {
				all = append(all, offset)
			}
		case *sarama.LeaveGroupRequest:
			all = append(all, -1)
		}
	}
	return all
}

func eventually(t *testing.T, what string, within time.Duration, is func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !is(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within %s: %s", within, what)
		}
	}
}

func receive[T any](t *testing.T, from <-chan T) T {
	t.Helper()
	select {
	case v := <-from:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
	}
}

// A subscription that has ended is gone, and has left its group: another reader need not wait until the brokers miss it.
func TestSubscribeEnds(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, b *broker.Broker, cancel context.CancelFunc){
		"its context": func(_ *testing.T, _ *broker.Broker, cancel context.CancelFunc) { cancel() },
		"Unsubscribe": func(t *testing.T, b *broker.Broker, _ context.CancelFunc) {
			if err := b.Unsubscribe(t.Context(), []string{"events"}); err != nil {
				t.Error(err)
			}
		},
		"Close": func(t *testing.T, b *broker.Broker, _ context.CancelFunc) {
			if err := b.Close(t.Context()); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := play(t, 3, 0, nil)
			b, err := broker.New(t.Context(), "kafka://"+server.Addr())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			bodies := make(chan string, 10)
			if err := b.Subscribe(ctx, []string{"events"}, "readers", func(p broker.Publication) error {
				bodies <- string(p.Message().Body)
				return nil
			}, true); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"0", "1", "2"} {
				if got := receive(t, bodies); got != want {
					t.Errorf("received %s, want %s", got, want)
				}
			}

			end(t, b, cancel)
			eventually(t, "it is gone", 5*time.Second, func() bool { return len(left()) == 0 })
			if done := commits(server); !slices.Equal(done, []int64{3, -1}) {
				t.Errorf("committed %v, want all three messages, and then it leaves the group", done)
			}
			_ = b.Close(t.Context())
		})
	}
}
