package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSSOIssueAndExchange(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodPost, "/api/auth/sso/ticket", map[string]string{
		"clientId": "canteen",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("签发 ticket 失败: %d %+v", status, response.Error)
	}
	var issued map[string]any
	if err := json.Unmarshal(response.Data, &issued); err != nil {
		t.Fatalf("解析 ticket 响应失败: %v", err)
	}
	ticket, _ := issued["ticket"].(string)
	if ticket == "" {
		t.Fatal("响应缺少 ticket")
	}
	if redirect, _ := issued["redirectUrl"].(string); !strings.Contains(redirect, "ticket=") {
		t.Fatalf("redirectUrl 未带入 ticket: %q", redirect)
	}

	// 模拟 canteen-review 的 server-to-server 核验契约（snake_case）。
	status, response = call(t, env.router, http.MethodPost, "/api/auth/sso/exchange", map[string]string{
		"ticket":        ticket,
		"client_id":     "canteen",
		"client_secret": "canteen-secret-at-least-16",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("核验 ticket 失败: %d %+v", status, response.Error)
	}
	var identity map[string]any
	if err := json.Unmarshal(response.Data, &identity); err != nil {
		t.Fatalf("解析身份响应失败: %v", err)
	}
	if identity["student_id"] != "2026000001" {
		t.Fatalf("student_id 错误: %v", identity["student_id"])
	}
	if identity["user_id"] == "" || identity["user_id"] == "2026000001" {
		t.Fatalf("user_id 必须是稳定的非学号标识: %v", identity["user_id"])
	}
	if identity["verified"] != true {
		t.Fatalf("verified 应为 true: %v", identity["verified"])
	}

	// 同一张票第二次核验必须失败。
	status, _ = call(t, env.router, http.MethodPost, "/api/auth/sso/exchange", map[string]string{
		"ticket":        ticket,
		"client_id":     "canteen",
		"client_secret": "canteen-secret-at-least-16",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("重放 ticket 应返回 401，实际 %d", status)
	}
}

func TestSSORejectsBadClientAndMissingAuth(t *testing.T) {
	env := newTestEnv(t)

	status, _ := call(t, env.router, http.MethodPost, "/api/auth/sso/ticket", map[string]string{
		"clientId": "canteen",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("未登录申请 ticket 应 401，实际 %d", status)
	}

	token, _ := login(t, env.router, "ST-good")
	status, _ = call(t, env.router, http.MethodPost, "/api/auth/sso/ticket", map[string]string{
		"clientId": "unknown",
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("未知 client 应 400，实际 %d", status)
	}

	status, response := call(t, env.router, http.MethodPost, "/api/auth/sso/ticket", map[string]string{
		"clientId": "canteen",
	}, token)
	if status != http.StatusOK {
		t.Fatalf("签发 ticket 失败: %d", status)
	}
	var issued map[string]any
	_ = json.Unmarshal(response.Data, &issued)
	ticket, _ := issued["ticket"].(string)

	status, _ = call(t, env.router, http.MethodPost, "/api/auth/sso/exchange", map[string]string{
		"ticket":        ticket,
		"client_id":     "canteen",
		"client_secret": "wrong-secret-wrong-secret",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("错误 client_secret 应 401，实际 %d", status)
	}
}

func TestSSOClientsHidesSecrets(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodGet, "/api/auth/sso/clients", nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("读取客户端列表失败: %d", status)
	}
	var data struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析客户端列表失败: %v", err)
	}
	if len(data.Items) != 1 || data.Items[0]["id"] != "canteen" {
		t.Fatalf("客户端列表错误: %+v", data.Items)
	}
	if _, leaked := data.Items[0]["secret"]; leaked {
		t.Fatal("客户端列表不应返回 secret")
	}
}
