package log

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
)

var (
	std *sLogger
)

const actionKey = "action"

func init() {
	lvl := new(slog.LevelVar)
	lvl.Set(slog.LevelDebug)
	output.w.Store(&writerBox{w: os.Stdout})
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: lvl}))
	slog.SetDefault(logger)
	std = &sLogger{
		logger: logger,
		level:  lvl,
	}
}

// output is where every logger of this package writes.
var output swapWriter

type writerBox struct{ w io.Writer }

// swapWriter is an io.Writer whose destination can be replaced atomically.
type swapWriter struct {
	w atomic.Pointer[writerBox]
}

func (s *swapWriter) Write(p []byte) (int, error) {
	return s.w.Load().w.Write(p)
}

// SetOutput makes this package's loggers (and slog's default) write their
// JSON lines to w instead of os.Stdout. It applies to loggers that already
// exist, too, and is safe to call while other goroutines log. Use it at
// startup, or in tests that assert on log output.
func SetOutput(w io.Writer) {
	output.w.Store(&writerBox{w: w})
}

type sLogger struct {
	logger *slog.Logger
	level  *slog.LevelVar

	// mu guards fields. The logger of a call is in its context, so whatever the
	// call has started may log with it while the call adds fields to its line.
	mu     sync.Mutex
	fields []any
}

// formatMessage renders the final log message from a message-or-format string
// and its optional arguments.
//
// It deliberately takes args as a non-variadic []any (rather than ...any) so
// that the go vet printf analyzer does not classify the exported Debug/Info/
// Warn/Error/Fatal methods as printf-style wrappers. This lets callers pass a
// dynamic, non-constant message (e.g. logger.Info(method)) without triggering
// "non-constant format string in call" vet warnings.
func formatMessage(msgOrFormat string, args []any) string {
	if len(args) == 0 {
		return msgOrFormat
	}
	return fmt.Sprintf(msgOrFormat, args...)
}

// Debug logs a message at DebugLevel. The message includes any fields passed
// at the log site, as well as any fields accumulated on the logger.
func (l *sLogger) Debug(msgOrFormat string, args ...any) {
	l.logger.Debug(formatMessage(msgOrFormat, args))
}

// Info logs a message at InfoLevel. The message includes any fields passed
// at the log site, as well as any fields accumulated on the logger.
func (l *sLogger) Info(msgOrFormat string, args ...any) {
	l.logger.Info(formatMessage(msgOrFormat, args))
}

// Warn logs a message at WarnLevel. The message includes any fields passed
// at the log site, as well as any fields accumulated on the logger.
func (l *sLogger) Warn(msgOrFormat string, args ...any) {
	l.logger.Warn(formatMessage(msgOrFormat, args))
}

// Error logs a message at ErrorLevel. The message includes any fields passed
// at the log site, as well as any fields accumulated on the logger.
func (l *sLogger) Error(msgOrFormat string, args ...any) {
	l.logger.Error(formatMessage(msgOrFormat, args))
}

// Fatal logs a message at FatalLevel. The message includes any fields passed
// at the log site, as well as any fields accumulated on the logger.
//
// It is written at error level as a structured line (with the logger's
// fields, unlike the standard library's log.Fatal), then the process exits
// with status 1.
func (l *sLogger) Fatal(msgOrFormat string, args ...any) {
	l.logger.Error(formatMessage(msgOrFormat, args), slog.Bool("fatal", true))
	os.Exit(1)
}

// Action logger with just an action key.
func (l *sLogger) Action(action string) StdLogger {
	return l.with(slog.String(actionKey, action))
}

// With add custom maps for logger
func (l *sLogger) With(m map[string]any) StdLogger {
	return l.with(tagsToFields(m)...)
}

// with returns a logger that has the fields injected so far, and then more.
func (l *sLogger) with(more ...any) StdLogger {
	l.mu.Lock()
	fields := slices.Clone(l.fields)
	l.mu.Unlock()
	return &sLogger{
		logger: l.logger.With(put(fields, more)...),
		level:  l.level,
	}
}

// put adds fields to those that a line has. One that has the name of an earlier
// one takes its place: slog would write both, and with a name that comes twice
// some readers refuse the line, and the others take one of the two.
func put(fields, more []any) []any {
	for _, field := range more {
		i := slices.IndexFunc(fields, func(f any) bool { return f.(slog.Attr).Key == field.(slog.Attr).Key })
		if i < 0 {
			fields = append(fields, field)
		} else {
			fields[i] = field
		}
	}
	return fields
}

func tagsToFields(m map[string]any) []any {
	lenMap := len(m)
	if lenMap == 0 {
		return nil
	}
	fields := make([]any, lenMap)
	for i, key := range slices.Sorted(maps.Keys(m)) {
		value := m[key]
		switch v := value.(type) {
		case string:
			fields[i] = slog.String(key, v)
		case int:
			fields[i] = slog.Int(key, v)
		case int32:
			fields[i] = slog.Int(key, int(v))
		case int64:
			fields[i] = slog.Int64(key, v)
		case bool:
			fields[i] = slog.Bool(key, v)
		case float32:
			fields[i] = slog.Float64(key, float64(v))
		case float64:
			fields[i] = slog.Float64(key, v)
		default:
			fields[i] = slog.Any(key, v)
		}
	}
	return fields
}

// newWithTags new logger with tags
func (l *sLogger) newWithTags(m map[string]any) Logger {
	return &sLogger{
		logger: l.logger,
		level:  l.level,
		fields: tagsToFields(m),
	}
}

// Inject adds fields to every line that is written with the logger from now on.
// One that has the name of an injected field takes its place.
func (l *sLogger) Inject(m map[string]any) {
	fields := tagsToFields(m)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fields = put(l.fields, fields)
}
