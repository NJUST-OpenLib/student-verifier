package db

import "time"

func nowText() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// ParseText 解析库内时间字段，兼容 RFC3339 与 SQLite 常见的时间格式。
func ParseText(raw string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed, nil
	}
	if parsed, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return parsed.UTC(), nil
	}
	return time.Parse(time.RFC3339Nano, raw)
}
