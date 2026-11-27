// Package log provides the leveled stderr logger. Output format is one event
// per line on stderr: "timestamp level msg key=value ..." (slog TextHandler),
// as required by docs/requirements.md §Logging.
package log

import (
	"log/slog"
	"os"
)

// New returns a logger writing to stderr at the given level
// (debug, info, warn, error). Unknown levels fall back to info.
func New(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}
