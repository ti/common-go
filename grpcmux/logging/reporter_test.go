package logging

import (
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// lines is a logger that keeps of each line the level, the message and every
// body it is given: "INFO finished call request="one" response="a"".
type lines struct {
	mu   sync.Mutex
	kept []string
}

func (l *lines) Log(_ context.Context, level logging.Level, msg string, fields ...any) {
	levels := map[logging.Level]string{logging.LevelInfo: "INFO", logging.LevelWarn: "WARN", logging.LevelError: "ERROR"}
	line := []string{levels[level], msg}
	for pair := range slices.Chunk(fields, 2) {
		if pair[0] == keyRequest || pair[0] == keyResponse {
			line = append(line, fmt.Sprintf("%v=%v", pair...))
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept = append(l.kept, strings.Join(line, " "))
}

// Whatever a call sends and receives, its line has the last message of each
// direction, once. A message that did not get through is none, and neither is
// the end of a stream. A call begins once.
func TestLinesOfACall(t *testing.T) {
	type step struct {
		sends bool
		text  string
		err   error
	}
	sends := func(text string) step { return step{sends: true, text: text} }
	gets := func(text string) step { return step{text: text} }
	getsNoMore := step{err: io.EOF}
	const (
		server = false
		client = true
	)

	for _, tt := range []struct {
		name     string
		isClient bool
		typ      interceptors.GRPCType
		steps    []step
		end      error
		want     []string
	}{
		{"server, unary", server, interceptors.Unary, []step{gets("one"), sends("a")}, nil,
			[]string{`INFO finished call request="one" response="a"`}},
		{"server, client stream", server, interceptors.ClientStream, []step{gets("one"), gets("two"), gets("three"), getsNoMore, sends("a")}, nil,
			[]string{`INFO started call request="one"`, `INFO finished call request="three" response="a"`}},
		{"server, client stream without a message", server, interceptors.ClientStream, []step{getsNoMore, sends("a")}, nil,
			[]string{`INFO started call`, `INFO finished call response="a"`}},
		{"server, client stream that breaks off", server, interceptors.ClientStream,
			[]step{gets("one"), gets("two"), {err: status.FromContextError(context.Canceled).Err()}}, context.Canceled,
			[]string{`INFO started call request="one"`, `INFO finished call request="two"`}},
		{"server, client stream that cannot be read", server, interceptors.ClientStream,
			[]step{{err: status.Error(codes.Internal, "unreadable")}}, status.Error(codes.Internal, "unreadable"),
			[]string{`ERROR started call`, `ERROR finished call`}},
		{"server, server stream", server, interceptors.ServerStream, []step{gets("one"), sends("a"), sends("b"), sends("c")}, nil,
			[]string{`INFO started call request="one"`, `INFO finished call request="one" response="c"`}},
		{"server, bidi stream", server, interceptors.BidiStream, []step{gets("one"), sends("a"), gets("two"), sends("b"), getsNoMore}, nil,
			[]string{`INFO finished call request="two" response="b"`}},
		{"client, unary", client, interceptors.Unary, []step{sends("one"), gets("a")}, nil,
			[]string{`INFO finished call request="one" response="a"`}},
		{"client, client stream", client, interceptors.ClientStream, []step{sends("one"), sends("two"), sends("three"), gets("a")}, nil,
			[]string{`INFO started call`, `INFO finished call request="three" response="a"`}},
		{"client, client stream that the server ends early", client, interceptors.ClientStream,
			[]step{sends("one"), {sends: true, text: "two", err: io.EOF}, gets("a")}, nil,
			[]string{`INFO started call`, `INFO finished call request="one" response="a"`}},
		{"client, client stream that nobody takes", client, interceptors.ClientStream,
			[]step{{sends: true, text: "one", err: io.EOF}, {err: status.Error(codes.Unavailable, "away")}}, status.Error(codes.Unavailable, "away"),
			[]string{`INFO started call`, `WARN finished call`}},
		{"client, server stream", client, interceptors.ServerStream, []step{sends("one"), gets("a"), gets("b"), gets("c"), getsNoMore}, nil,
			[]string{`INFO started call`, `INFO finished call request="one" response="c"`}},
		{"client, bidi stream", client, interceptors.BidiStream, []step{sends("one"), gets("a"), sends("two"), gets("b"), getsNoMore}, nil,
			[]string{`INFO finished call request="two" response="b"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logger := &lines{}
			call, _ := reportable(logger, evaluateOpt([]Option{WithDecider(DefaultLoggingBodyDecider)}))(t.Context(),
				interceptors.CallMeta{Service: "a.v1.A", Method: "B", IsClient: tt.isClient, Typ: tt.typ})
			// One message for all of a direction, as in a loop that uses it again.
			var sent, received wrapperspb.StringValue
			for _, s := range tt.steps {
				if s.sends {
					sent.Value = s.text
					call.PostMsgSend(&sent, s.err, 0)
				} else {
					received.Value = s.text
					call.PostMsgReceive(&received, s.err, 0)
				}
			}
			sent.Value, received.Value = "later", "later"
			call.PostCall(tt.end, 0)
			if !slices.Equal(logger.kept, tt.want) {
				t.Errorf("the log has\n%s\nwant\n%s", strings.Join(logger.kept, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// A stream is sent to by one goroutine while another one receives from it, and
// one of them may still wait when the handler has returned.
func TestBothDirectionsAtOnce(t *testing.T) {
	const many = 1000
	logger := &lines{}
	ctx := peer.NewContext(t.Context(), &peer.Peer{Addr: &net.TCPAddr{}})
	call, _ := reportable(logger, evaluateOpt([]Option{WithDecider(DefaultLoggingBodyDecider)}))(ctx,
		interceptors.CallMeta{Service: "a.v1.A", Method: "B", Typ: interceptors.ClientStream})
	var both sync.WaitGroup
	both.Go(func() {
		for i := range many {
			call.PostMsgReceive(wrapperspb.Int32(int32(i)), nil, 0)
		}
	})
	both.Go(func() {
		for i := range many {
			call.PostMsgSend(wrapperspb.Int32(int32(-i)), nil, 0)
		}
	})
	call.PostCall(nil, 0)
	both.Wait()
	call.PostCall(nil, 0)
	if last, want := logger.kept[len(logger.kept)-1], `INFO finished call request=999 response=-999`; last != want {
		t.Errorf("the last line is %.200q, want %q", last, want)
	}
}
