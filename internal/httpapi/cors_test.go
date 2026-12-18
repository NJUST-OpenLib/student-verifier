package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newCORSTestEngine(origins []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(corsMiddleware(origins))
	engine.GET("/probe", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	engine.POST("/probe", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	return engine
}

func serveCORS(engine *gin.Engine, method, origin string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/probe", nil)
	if origin != "" {
		request.Header.Set("Origin", origin)
		request.Header.Set("Access-Control-Request-Method", "POST")
		request.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestCORSAllowsWhitelistedOrigin(t *testing.T) {
	engine := newCORSTestEngine([]string{
		"https://verify.njust.store",
		"https://course.njust.store",
	})

	recorder := serveCORS(engine, http.MethodGet, "https://course.njust.store")
	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "https://course.njust.store" {
		t.Fatalf("Access-Control-Allow-Origin = %q", got)
	}
	if got := recorder.Header().Get("Vary"); got != "Origin" {
		t.Fatalf("Vary = %q，期望 Origin", got)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Access-Control-Allow-Credentials = %q", got)
	}
}

func TestCORSRejectsUnknownOrigin(t *testing.T) {
	engine := newCORSTestEngine([]string{"https://course.njust.store"})

	recorder := serveCORS(engine, http.MethodGet, "https://evil.example.com")
	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未授权来源不应拿到 Access-Control-Allow-Origin，实际 %q", got)
	}
	// 即使没放行，也要声明响应随 Origin 变化，避免缓存把结果错给别的来源。
	if got := recorder.Header().Get("Vary"); got != "Origin" {
		t.Fatalf("Vary = %q，期望 Origin", got)
	}
}

func TestCORSPreflightForWhitelistedOrigin(t *testing.T) {
	engine := newCORSTestEngine([]string{"https://course.njust.store"})

	recorder := serveCORS(engine, http.MethodOptions, "https://course.njust.store")
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("预检状态码 = %d，期望 204", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "https://course.njust.store" {
		t.Fatalf("预检 Access-Control-Allow-Origin = %q", got)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Headers"); got == "" {
		t.Fatal("预检缺少 Access-Control-Allow-Headers")
	} else {
		// 客户端在校园直登时跨域携带官方访问令牌，允许列表必须覆盖该请求头。
		lowered := strings.ToLower(got)
		for _, required := range []string{"authorization", "content-type", "x-usercenter-token"} {
			if !strings.Contains(lowered, required) {
				t.Fatalf("Access-Control-Allow-Headers 缺少 %s: %q", required, got)
			}
		}
	}
	if got := recorder.Header().Get("Access-Control-Allow-Methods"); got == "" {
		t.Fatal("预检缺少 Access-Control-Allow-Methods")
	}
}

func TestCORSPreflightForUnknownOriginHasNoAllowHeaders(t *testing.T) {
	engine := newCORSTestEngine([]string{"https://course.njust.store"})

	recorder := serveCORS(engine, http.MethodOptions, "https://evil.example.com")
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("预检状态码 = %d，期望 204", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未授权来源的预检不应带 Access-Control-Allow-Origin，实际 %q", got)
	}
}

func TestCORSWithoutOriginHeader(t *testing.T) {
	engine := newCORSTestEngine([]string{"https://course.njust.store"})

	recorder := serveCORS(engine, http.MethodGet, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("没有 Origin 请求头时不应回显 Allow-Origin，实际 %q", got)
	}
}
