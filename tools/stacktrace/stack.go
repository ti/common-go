package stacktrace

import (
	"fmt"
	"runtime"
	"strings"
)

// Callers returns a string representation of the current stacktrace.
func Callers(skip int) (result string) {
	var pcs []uintptr
	const size = 32
	pcs = make([]uintptr, size)
	n := runtime.Callers(skip+1, pcs)
	if n == 0 {
		return
	}
	pcs = pcs[:n]
	frames := runtime.CallersFrames(pcs)
	frame, _ := frames.Next()
	return place(frame)
}

// PanicSite returns the place of the panic that is being recovered, in the form
// of [Callers]. It is for the deferred function that has recovered it and for
// whatever that calls, at any depth.
//
// A panic that the runtime raises, for a nil pointer or an index out of range,
// has the place of the code that did it, not the one in the runtime.
func PanicSite() string {
	const size = 32
	pcs := make([]uintptr, size)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for panicked := false; ; {
		frame, more := frames.Next()
		switch {
		case frame.Function == "runtime.gopanic":
			panicked = true
		case panicked && !inRuntime(frame.Function):
			return place(frame)
		}
		if !more {
			return ""
		}
	}
}

func inRuntime(function string) bool {
	return strings.HasPrefix(function, "runtime.") || strings.HasPrefix(function, "internal/runtime/")
}

func place(frame runtime.Frame) string {
	return fmt.Sprintf("%s:%d %s", getLastNPathElements(frame.File, 3), frame.Line, getLastNPathElements(frame.Function, 1))
}

func getLastNPathElements(path string, n int) string {
	var subPath string
	// Use a loop to get the last n sub-path elements
	for i := range n {
		if len(path) < 2 {
			return subPath
		}
		index := strings.LastIndex(path[:len(path)-1], "/")
		if index == -1 {
			if i == 0 {
				return path
			}
			return path[index+1:] + "/" + subPath
		}
		if subPath == "" {
			subPath = path[index+1:]
		} else {
			subPath = path[index+1:] + "/" + subPath
		}
		path = path[:index]
	}
	return subPath
}
