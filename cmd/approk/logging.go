package main

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// newLogger builds the logger from APPROK_LOG_LEVEL (debug, info, warn or
// error; default info) and APPROK_LOG_FORMAT (text or json; default text).
// An empty variable means the default. A value that is neither is an error:
// the logger is still usable (info, text) so the caller can report it.
func newLogger(w io.Writer, getenv func(string) string) (*slog.Logger, error) {
	var level slog.Level
	var errs []string
	switch v := strings.ToLower(strings.TrimSpace(getenv("APPROK_LOG_LEVEL"))); v {
	case "", "info":
		level = slog.LevelInfo
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		errs = append(errs, fmt.Sprintf("APPROK_LOG_LEVEL=%q is not one of debug, info, warn, error", getenv("APPROK_LOG_LEVEL")))
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(w, opts)
	switch v := strings.ToLower(strings.TrimSpace(getenv("APPROK_LOG_FORMAT"))); v {
	case "", "text":
	case "json":
		h = slog.NewJSONHandler(w, opts)
	default:
		errs = append(errs, fmt.Sprintf("APPROK_LOG_FORMAT=%q is not one of text, json", getenv("APPROK_LOG_FORMAT")))
	}
	if len(errs) > 0 {
		return slog.New(h), fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return slog.New(h), nil
}
