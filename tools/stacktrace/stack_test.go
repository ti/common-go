package stacktrace

import (
	"fmt"
	"strings"
	"testing"
)

// site panics with f and returns what the recovery says of the place, at a depth.
func site(f func()) (place string) {
	recovered := func() string { return PanicSite() }
	defer func() {
		if recover() != nil {
			place = recovered()
		}
	}()
	f()
	return "no panic"
}

// The place of a panic is the line that caused it, also when it is the runtime
// that panics.
func TestPanicSite(t *testing.T) {
	var (
		list    []int
		table   map[string]int
		pointer *struct{ n int }
		value   any = "text"
		zero    int
		closed  = make(chan int)
	)
	close(closed)
	for name, f := range map[string]func(){
		"a panic":             func() { panic("boom") },
		"an error":            func() { panic(fmt.Errorf("boom")) },
		"an index":            func() { _ = list[zero] },
		"a slice":             func() { _ = list[zero+1:] },
		"a nil map":           func() { table["a"] = 1 },
		"a nil pointer":       func() { pointer.n = 1 },
		"a division":          func() { _ = 1 / zero },
		"a type assertion":    func() { _ = value.(int) },
		"a closed channel":    func() { close(closed) },
		"a nil function":      func() { var f func(); f() },
		"a panic of another":  func() { _ = strings.Repeat("a", zero-1) },
		"a recovered one too": func() { _ = site(func() { panic("another") }); panic("boom") },
	} {
		want := "tools/stacktrace/stack_test.go:"
		if name == "a panic of another" {
			want = "strings/strings.go:" // who has panicked
		}
		if got := site(f); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if got := PanicSite(); got != "" {
		t.Errorf("without a panic: %s", got)
	}
}
