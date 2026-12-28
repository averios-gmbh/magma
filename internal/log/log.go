// Package log is the service logging: a small slog-backed shim with the
// console-log API the codebase calls — the Trace/Debug/Info/Warn families,
// Error(err, msg), the Fatal family, a gin request middleware and
// SetLogging. Every line lands on stdout as
//
//	2006-01-02 15:04:05.000 INF the message key=value
//
// and SetLogging picks the level the rest is held to.
package log

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
)

// levelTrace sits below slog's debug: the shim keeps a trace tier of its own.
const levelTrace = slog.LevelDebug - 4

// disabledLevel silences every record.
const disabledLevel = slog.LevelError + 4

// handler writes one line per record and carries the current level, so
// SetLogging can turn it while the service runs. The zero level is
// slog.LevelInfo — the level the service logs at before SetLogging runs.
type consoleHandler struct {
	w     io.Writer
	level atomic.Int64
}

func (h *consoleHandler) Enabled(_ context.Context, lv slog.Level) bool {
	return lv >= slog.Level(h.level.Load())
}

func (h *consoleHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Time.Format("2006-01-02 15:04:05.000"))
	b.WriteByte(' ')
	b.WriteString(levelLabel(r.Level))
	b.WriteByte(' ')
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteByte(' ')
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(fmt.Sprint(a.Value.Any()))
		return true
	})
	b.WriteByte('\n')
	_, err := io.WriteString(h.w, b.String())
	return err
}

// WithAttrs and WithGroup return the handler itself: the shim logs flat
// lines and nothing in the service derives a logger.
func (h *consoleHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *consoleHandler) WithGroup(string) slog.Handler      { return h }

func levelLabel(l slog.Level) string {
	switch {
	case l <= levelTrace:
		return "TRC"
	case l < slog.LevelInfo:
		return "DBG"
	case l < slog.LevelWarn:
		return "INF"
	case l < slog.LevelError:
		return "WRN"
	default:
		return "ERR"
	}
}

var handler = &consoleHandler{w: os.Stdout}

var logger = slog.New(handler)

// Trace logs a message at the trace level.
func Trace(msg string) {
	logger.Log(context.Background(), levelTrace, msg)
}

// Tracef logs a formatted message at the trace level.
func Tracef(format string, v ...any) {
	logger.Log(context.Background(), levelTrace, fmt.Sprintf(format, v...))
}

// Debug logs a message at the debug level.
func Debug(msg string) {
	logger.Debug(msg)
}

// Debugf logs a formatted message at the debug level.
func Debugf(format string, v ...any) {
	logger.Debug(fmt.Sprintf(format, v...))
}

// Info logs a message at the info level.
func Info(msg string) {
	logger.Info(msg)
}

// Infof logs a formatted message at the info level.
func Infof(format string, v ...any) {
	logger.Info(fmt.Sprintf(format, v...))
}

// Warn logs a message at the warn level.
func Warn(msg string) {
	logger.Warn(msg)
}

// Warnf logs a formatted message at the warn level.
func Warnf(format string, v ...any) {
	logger.Warn(fmt.Sprintf(format, v...))
}

// Error logs err with the message. A first message that carries format
// verbs is formatted with the remaining arguments, the way the log calls
// across the codebase read.
func Error(err error, msg ...any) {
	if len(msg) == 0 {
		return
	}
	text := fmt.Sprintf("%v", msg[0])
	if len(msg) > 1 {
		text = fmt.Sprintf(text, msg[1:]...)
	}
	logger.Error(text, "error", err)
}

// Errorf logs err with a formatted message.
func Errorf(err error, format string, v ...any) {
	Error(err, fmt.Sprintf(format, v...))
}

// Errorln logs a message at the error level.
func Errorln(msg string) {
	logger.Error(msg)
}

// Fatal logs err with the message and exits the process.
func Fatal(err error, msg string) {
	Error(err, msg)
	os.Exit(1)
}

// Fatalln logs a message at the error level and exits the process.
func Fatalln(msg string) {
	Errorln(msg)
	os.Exit(1)
}

// Fatalf logs err with a formatted message and exits the process.
func Fatalf(err error, format string, v ...any) {
	Errorf(err, format, v...)
	os.Exit(1)
}

// LoggerMiddleware logs the method and the request URI of every request.
func LoggerMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		Infof("%s %s", c.Request.Method, c.Request.RequestURI)
		c.Next()
	}
}

// SetLogging sets the level every call is held to: trace, debug, info, warn,
// error or disabled. A value it does not know leaves the level as it is.
func SetLogging(logLevel string) {
	if lv, ok := parseLevel(logLevel); ok {
		handler.level.Store(int64(lv))
		Infof("Logging level set to %s", strings.ToLower(strings.TrimSpace(logLevel)))
	}
	gin.DebugPrintFunc = func(format string, values ...any) {
		Debugf(strings.ReplaceAll(format, "\n", ""), values...)
	}
}

// parseLevel maps a log level name to its slog level.
func parseLevel(logLevel string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(logLevel)) {
	case "trace":
		return levelTrace, true
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	case "disabled":
		return disabledLevel, true
	default:
		return 0, false
	}
}
