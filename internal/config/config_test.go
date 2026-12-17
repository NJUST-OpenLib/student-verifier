package config

import (
	"reflect"
	"testing"
)

func TestNormalizeOrigin(t *testing.T) {
	valid := map[string]string{
		"https://course.njust.store":     "https://course.njust.store",
		"https://course.njust.store/":    "https://course.njust.store",
		"  https://Course.NJust.Store  ": "https://course.njust.store",
		"http://localhost:18080":         "http://localhost:18080",
		"https://verify.njust.store":     "https://verify.njust.store",
		"http://127.0.0.1:8080/":         "http://127.0.0.1:8080",
	}
	for raw, want := range valid {
		got, err := normalizeOrigin(raw)
		if err != nil {
			t.Fatalf("normalizeOrigin(%q) 返回错误: %v", raw, err)
		}
		if got != want {
			t.Fatalf("normalizeOrigin(%q) = %q，期望 %q", raw, got, want)
		}
	}

	invalid := []string{
		"",
		"*",
		"https://*.njust.store",
		"course.njust.store",
		"ftp://course.njust.store",
		"https://course.njust.store/app",
		"https://course.njust.store?x=1",
		"https://course.njust.store#frag",
		"https://user:pass@course.njust.store",
	}
	for _, raw := range invalid {
		if _, err := normalizeOrigin(raw); err == nil {
			t.Fatalf("normalizeOrigin(%q) 应当报错", raw)
		}
	}
}

func TestNormalizeOriginsAddsPublicBaseURL(t *testing.T) {
	cfg := &Config{
		PublicBaseURL:  "https://verify.njust.store/",
		AllowedOrigins: []string{"https://course.njust.store/", "https://course.njust.store"},
	}

	if err := cfg.normalizeOrigins(); err != nil {
		t.Fatalf("normalizeOrigins 返回错误: %v", err)
	}

	want := []string{"https://course.njust.store", "https://verify.njust.store"}
	if !reflect.DeepEqual(cfg.AllowedOrigins, want) {
		t.Fatalf("AllowedOrigins = %v，期望 %v", cfg.AllowedOrigins, want)
	}
}

func TestNormalizeOriginsDefaultsToPublicBaseURL(t *testing.T) {
	cfg := &Config{PublicBaseURL: "http://localhost:8080"}
	if err := cfg.normalizeOrigins(); err != nil {
		t.Fatalf("normalizeOrigins 返回错误: %v", err)
	}
	want := []string{"http://localhost:8080"}
	if !reflect.DeepEqual(cfg.AllowedOrigins, want) {
		t.Fatalf("AllowedOrigins = %v，期望 %v", cfg.AllowedOrigins, want)
	}
}

func TestNormalizeOriginsRejectsBadEntry(t *testing.T) {
	cfg := &Config{
		PublicBaseURL:  "https://verify.njust.store",
		AllowedOrigins: []string{"https://course.njust.store/api"},
	}
	if err := cfg.normalizeOrigins(); err == nil {
		t.Fatal("带路径的来源应当被拒绝")
	}
}

func TestCORSAllowedOriginsFallback(t *testing.T) {
	cfg := &Config{PublicBaseURL: "https://verify.njust.store/"}
	got := cfg.CORSAllowedOrigins()
	want := []string{"https://verify.njust.store"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CORSAllowedOrigins = %v，期望 %v", got, want)
	}
}

func TestListenAddrDefaultsToLoopback(t *testing.T) {
	if got := (&Config{Port: 5505}).ListenAddr(); got != "127.0.0.1:5505" {
		t.Fatalf("未配置 LISTEN_HOST 时应监听回环地址，实际 %q", got)
	}
	if got := (&Config{Port: 8080, ListenHost: "0.0.0.0"}).ListenAddr(); got != "0.0.0.0:8080" {
		t.Fatalf("显式配置 LISTEN_HOST 未生效，实际 %q", got)
	}
}
