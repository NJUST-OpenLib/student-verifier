package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// profileData 是档案接口响应的测试视图。
type profileData struct {
	Pending bool `json:"pending"`
	Student any  `json:"student"`
	Account struct {
		CenterURL         string `json:"centerUrl"`
		CasdoorUser       string `json:"casdoorUser"`
		Nickname          string `json:"nickname"`
		AvatarURL         string `json:"avatarUrl"`
		HasCustomPassword bool   `json:"hasCustomPassword"`
	} `json:"account"`
	Bindings map[string]bool `json:"bindings"`
}

func loadProfile(t *testing.T, env *testEnv, token string) profileData {
	t.Helper()

	status, response := call(t, env.router, http.MethodGet, "/api/user/profile", nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("读取档案失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var data profileData
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析档案失败: %v", err)
	}
	return data
}

func TestProfileReturnsAccountCenterFields(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	env.identity.displayNames["2026000002"] = "张同学"
	data := loadProfile(t, env, token)

	if data.Account.Nickname != "张同学" {
		t.Fatalf("昵称错误: %q", data.Account.Nickname)
	}
	if data.Account.AvatarURL != "https://cdn.example.com/2026000002.png" {
		t.Fatalf("头像地址错误: %q", data.Account.AvatarURL)
	}
	if data.Account.HasCustomPassword {
		t.Fatal("未设密账号不应标记为已设置密码")
	}
	if data.Account.CenterURL != "https://auth2.example.com/account" {
		t.Fatalf("账号中心外链错误: %q", data.Account.CenterURL)
	}
}

func TestProfileDegradesWhenAccountCenterUnavailable(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")
	env.identity.profileErr = errors.New("casdoor unreachable")

	data := loadProfile(t, env, token)

	if data.Account.Nickname != "" || data.Account.AvatarURL != "" {
		t.Fatalf("账号中心不可用时不应返回昵称与头像: %+v", data.Account)
	}
	if data.Account.CenterURL == "" {
		t.Fatal("账号中心不可用时仍应返回外链")
	}
	if data.Student == nil {
		t.Fatal("账号中心不可用不应影响档案本身")
	}
}

func TestUpdateNicknameWritesBackToAccountCenter(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	status, response := call(t, env.router, http.MethodPost, "/api/user/nickname",
		map[string]string{"nickname": "  张同学  "}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("修改昵称失败，状态码 %d，错误 %+v", status, response.Error)
	}

	var data struct {
		Nickname string `json:"nickname"`
		Synced   bool   `json:"synced"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if data.Nickname != "张同学" {
		t.Fatalf("昵称应去除首尾空格，实际 %q", data.Nickname)
	}
	if !data.Synced {
		t.Fatal("昵称应标记为已同步")
	}
	if got := env.identity.nicknameOf("2026000002"); got != "张同学" {
		t.Fatalf("昵称未写回账号中心，实际 %q", got)
	}

	// 写回成功后缓存应失效，再次读取拿到新昵称。
	if profile := loadProfile(t, env, token); profile.Account.Nickname != "张同学" {
		t.Fatalf("缓存未失效，读到旧昵称 %q", profile.Account.Nickname)
	}
}

func TestUpdateNicknameRejectsInvalidInput(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	cases := map[string]string{
		"空值":   "   ",
		"超长":   strings.Repeat("张", maxNicknameRunes+1),
		"控制字符": "张\u0001同学",
	}
	for name, nickname := range cases {
		status, response := call(t, env.router, http.MethodPost, "/api/user/nickname",
			map[string]string{"nickname": nickname}, token)
		if status != http.StatusBadRequest {
			t.Fatalf("%s 应返回 400，实际 %d", name, status)
		}
		if response.Error == nil || response.Error.Code != codeInvalidRequest {
			t.Fatalf("%s 错误码错误: %+v", name, response.Error)
		}
	}
	if got := env.identity.nicknameOf("2026000002"); got != "" {
		t.Fatalf("非法昵称不应写回，实际 %q", got)
	}
}

func TestUpdateNicknameReportsUpstreamFailure(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")
	env.identity.fail = true

	status, response := call(t, env.router, http.MethodPost, "/api/user/nickname",
		map[string]string{"nickname": "张同学"}, token)
	if status != http.StatusBadGateway {
		t.Fatalf("上游不可用应返回 502，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeUpstreamFailed {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestUpdateNicknameRequiresToken(t *testing.T) {
	env := newTestEnv(t)

	status, _ := call(t, env.router, http.MethodPost, "/api/user/nickname",
		map[string]string{"nickname": "张同学"}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("缺少令牌应返回 401，实际 %d", status)
	}
}

func TestSetPasswordMarksCustomPassword(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	status, response := call(t, env.router, http.MethodPost, "/api/user/set-password", map[string]string{
		"password":        "Nj2026pass",
		"confirmPassword": "Nj2026pass",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("设置密码失败，状态码 %d，错误 %+v", status, response.Error)
	}
	if !env.identity.hasCustomPassword("2026000002") {
		t.Fatal("设密成功后应写入 has_custom_password 标记")
	}

	// 标记写入后缓存应失效，档案接口读到最新密码状态。
	if profile := loadProfile(t, env, token); !profile.Account.HasCustomPassword {
		t.Fatal("档案接口未反映最新密码状态")
	}
}

func TestSetPasswordToleratesMarkFailure(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")
	env.identity.profileErr = errors.New("casdoor unreachable")

	status, response := call(t, env.router, http.MethodPost, "/api/user/set-password", map[string]string{
		"password":        "Nj2026pass",
		"confirmPassword": "Nj2026pass",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("标记失败不应阻断设密，状态码 %d，错误 %+v", status, response.Error)
	}
	if env.identity.passwords["2026000002"] != "Nj2026pass" {
		t.Fatal("密码未写入账号中心")
	}
}

func TestLoginHistoryListsRecentEvents(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	status, response := call(t, env.router, http.MethodGet, "/api/user/login-history", nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("读取登录记录失败，状态码 %d，错误 %+v", status, response.Error)
	}

	var data struct {
		Items []loginRecord `json:"items"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析登录记录失败: %v", err)
	}
	if len(data.Items) == 0 {
		t.Fatal("登录后应至少有一条记录")
	}
	if data.Items[0].Event != "campus_login" {
		t.Fatalf("最新记录应为校园登录，实际 %q", data.Items[0].Event)
	}
	if data.Items[0].Method != "校园认证" {
		t.Fatalf("登录方式映射错误: %q", data.Items[0].Method)
	}
	if data.Items[0].CreatedAt == "" {
		t.Fatal("登录记录缺少时间")
	}
}

func TestLoginHistoryRequiresToken(t *testing.T) {
	env := newTestEnv(t)

	status, _ := call(t, env.router, http.MethodGet, "/api/user/login-history", nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("缺少令牌应返回 401，实际 %d", status)
	}
}

func TestLoginMethodMapping(t *testing.T) {
	cases := map[string]string{
		"campus_login":        "校园认证",
		"cas_ticket_bound":    "校园认证",
		"oauth_login":         "账号中心",
		"oauth_login_pending": "账号中心",
		"unknown_event":       "unknown_event",
	}
	for event, want := range cases {
		if got := loginMethodOf(event); got != want {
			t.Fatalf("事件 %q 映射错误: 期望 %q，实际 %q", event, want, got)
		}
	}
}

func TestNormalizeNickname(t *testing.T) {
	if _, err := normalizeNickname(strings.Repeat("张", maxNicknameRunes)); err != nil {
		t.Fatalf("边界长度应通过: %v", err)
	}
	if got, err := normalizeNickname("  张同学 "); err != nil || got != "张同学" {
		t.Fatalf("去空格失败: %q %v", got, err)
	}
	if _, err := normalizeNickname(""); err == nil {
		t.Fatal("空昵称应被拒绝")
	}
	if _, err := normalizeNickname("张\u007f同学"); err == nil {
		t.Fatal("删除字符应被拒绝")
	}
}
