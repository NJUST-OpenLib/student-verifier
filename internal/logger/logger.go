package logger

import (
	"log/slog"
	"os"
	"strings"
)

// New 创建结构化日志器，输出为单行 JSON，便于后续采集。
func New(level string) *slog.Logger {
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLevel(level),
	})
	return slog.New(handler)
}

func parseLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Mask 对密钥类字符串做脱敏，仅保留首尾各 4 个字符，用于日志。
func Mask(value string) string {
	if value == "" {
		return ""
	}
	if len(value) <= 8 {
		return "****"
	}
	return value[:4] + "****" + value[len(value)-4:]
}

// MaskEmail 对邮箱做脱敏，保留首字符与域名。
func MaskEmail(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return Mask(email)
	}
	return email[:1] + "***" + email[at:]
}
