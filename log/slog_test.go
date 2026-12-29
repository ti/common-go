package log

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
)

// The logger of a call is in its context, so several goroutines have it. Each may
// log with it while another one adds fields, and no field is lost.
func TestLoggerOfACallInSeveralGoroutines(t *testing.T) {
	const goroutines, each = 8, 25
	key := func(i, j int) string { return fmt.Sprintf("field_%d_%d", i, j) }

	SetOutput(io.Discard)
	defer SetOutput(os.Stdout)
	ctx := NewContext(t.Context(), map[string]any{"request_id": "r-1"})

	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			for j := range each {
				Inject(ctx, map[string]any{key(i, j): j})
				Extract(ctx).Action("Work").Info("at it")
				Extract(ctx).With(map[string]any{"step": j}).Info("at it")
			}
		})
	}
	wg.Wait()

	var line bytes.Buffer
	SetOutput(&line)
	Extract(ctx).Action("Done").Info("done")

	var fields map[string]any
	if err := json.Unmarshal(line.Bytes(), &fields); err != nil {
		t.Fatalf("%v: %s", err, line.String())
	}
	if fields["request_id"] != "r-1" || fields["action"] != "Done" {
		t.Errorf("request_id %v, action %v", fields["request_id"], fields["action"])
	}
	for i := range goroutines {
		for j := range each {
			if fields[key(i, j)] != float64(j) {
				t.Errorf("%s = %v, want %d", key(i, j), fields[key(i, j)], j)
			}
		}
	}
}

// A field that is injected again and again is on the line once, as it was last.
func TestFieldThatIsInjectedAgain(t *testing.T) {
	var line bytes.Buffer
	SetOutput(&line)
	defer SetOutput(os.Stdout)
	ctx := NewContext(t.Context(), nil)
	Inject(ctx, map[string]any{"step": 1, "user_id": "u-1"})
	Inject(ctx, map[string]any{"step": 2})
	Inject(ctx, map[string]any{"step": 3})
	Extract(ctx).Action("Done").Info("done")

	var fields map[string]any
	if err := jsonv2.Unmarshal(line.Bytes(), &fields); err != nil { // refuses a name that comes twice
		t.Fatalf("%v: %s", err, line.String())
	}
	if fields["step"] != 3.0 || fields["user_id"] != "u-1" {
		t.Errorf("step %v, user_id %v", fields["step"], fields["user_id"])
	}
}
