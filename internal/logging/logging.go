// Package logging は Cloud Logging 互換の slog JSON ハンドラを提供する。
package logging

import (
	"log/slog"
	"os"
)

// NewHandler は Cloud Logging が severity として解釈できる JSON ログハンドラを返す。
func NewHandler() slog.Handler {
	return slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.LevelKey:
				a.Key = "severity"
				if level, ok := a.Value.Any().(slog.Level); ok {
					a.Value = slog.StringValue(severity(level))
				}
			case slog.MessageKey:
				a.Key = "message"
			}
			return a
		},
	})
}

func severity(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "ERROR"
	case level >= slog.LevelWarn:
		return "WARNING"
	case level >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}
