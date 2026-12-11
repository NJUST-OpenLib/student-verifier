package schoolauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateSuccessJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/p3/serviceValidate" {
			t.Errorf("请求路径错误: %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("ticket"); got != "ST-1" {
			t.Errorf("ticket 参数错误: %s", got)
		}
		if got := r.URL.Query().Get("service"); got != "https://bkjw.njust.edu.cn/index" {
			t.Errorf("service 参数错误: %s", got)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"serviceResponse":{"authenticationSuccess":{"user":"2026000001","attributes":{"cn":"张三","type":"student"}}}}`)
	}))
	defer server.Close()

	validator := NewValidator(StaticBaseURL(server.URL), 3*time.Second)
	result, err := validator.Validate(context.Background(), "ST-1", "https://bkjw.njust.edu.cn/index")
	if err != nil {
		t.Fatalf("核销应当成功，实际错误: %v", err)
	}
	if result.StudentID != "2026000001" {
		t.Fatalf("学号解析错误: %s", result.StudentID)
	}
	if result.Attributes["cn"] != "张三" {
		t.Fatalf("属性解析错误: %v", result.Attributes)
	}
}

func TestValidateFailureJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"serviceResponse":{"authenticationFailure":{"code":"INVALID_TICKET","description":"ticket not recognized"}}}`)
	}))
	defer server.Close()

	validator := NewValidator(StaticBaseURL(server.URL), 3*time.Second)
	_, err := validator.Validate(context.Background(), "ST-bad", "https://bkjw.njust.edu.cn/index")
	if !errors.Is(err, ErrInvalidTicket) {
		t.Fatalf("应当返回 ErrInvalidTicket，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "INVALID_TICKET") {
		t.Fatalf("错误信息应包含上游错误码，实际: %v", err)
	}
}

func TestValidateSuccessXML(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<cas:serviceResponse xmlns:cas="http://www.yale.edu/tp/cas">
  <cas:authenticationSuccess>
    <cas:user>2026000002</cas:user>
  </cas:authenticationSuccess>
</cas:serviceResponse>`)
	}))
	defer server.Close()

	validator := NewValidator(StaticBaseURL(server.URL), 3*time.Second)
	result, err := validator.Validate(context.Background(), "ST-xml", "https://ehall2.njust.edu.cn/login")
	if err != nil {
		t.Fatalf("XML 响应应能解析，实际错误: %v", err)
	}
	if result.StudentID != "2026000002" {
		t.Fatalf("学号解析错误: %s", result.StudentID)
	}
}

func TestValidateRejectsMalformedTicket(t *testing.T) {
	validator := NewValidator(StaticBaseURL("http://127.0.0.1:1"), time.Second)
	cases := []string{"", "ST 1", "ST-1;drop", strings.Repeat("A", 600)}
	for _, ticket := range cases {
		if _, err := validator.Validate(context.Background(), ticket, "https://bkjw.njust.edu.cn/index"); err == nil {
			t.Fatalf("畸形票据 %q 应当被拒绝", ticket)
		}
	}
}

func TestValidateServiceURL(t *testing.T) {
	allowed := []string{"bkjw.njust.edu.cn", "ehall2.njust.edu.cn"}

	valid := []string{
		"https://bkjw.njust.edu.cn/index",
		"http://bkjw.njust.edu.cn:8080/path?q=1",
		"https://EHALL2.njust.edu.cn/login",
	}
	for _, raw := range valid {
		if _, err := ValidateServiceURL(raw, allowed); err != nil {
			t.Fatalf("合法地址 %s 被拒绝: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"https://evil.com/index",
		"https://bkjw.njust.edu.cn.evil.com/index",
		"ftp://bkjw.njust.edu.cn/index",
		"https://user:pass@bkjw.njust.edu.cn/index",
		"/relative/path",
	}
	for _, raw := range invalid {
		if _, err := ValidateServiceURL(raw, allowed); err == nil {
			t.Fatalf("非法地址 %s 应当被拒绝", raw)
		}
	}

	if _, err := ValidateServiceURL("https://bkjw.njust.edu.cn/index", nil); err == nil {
		t.Fatal("白名单为空时应当拒绝")
	}
}

func TestValidateHandlesUpstreamFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	validator := NewValidator(StaticBaseURL(server.URL), 3*time.Second)
	_, err := validator.Validate(context.Background(), "ST-1", "https://bkjw.njust.edu.cn/index")
	if err == nil {
		t.Fatal("上游 500 应当返回错误")
	}
	if errors.Is(err, ErrInvalidTicket) {
		t.Fatal("上游故障不应被当作票据无效")
	}
}
