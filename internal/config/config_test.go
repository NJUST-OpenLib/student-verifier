package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadSSOParsesClients(t *testing.T) {
	sso, err := loadSSO(
		"canteen|0123456789abcdef|食堂评价|https://canteen.example/?ticket={ticket}#/",
		"0123456789abcdef0123456789abcdef",
		60,
	)
	if err != nil {
		t.Fatalf("解析 SSO_CLIENTS 失败: %v", err)
	}
	if len(sso.Clients) != 1 {
		t.Fatalf("客户端数量错误: %d", len(sso.Clients))
	}
	client := sso.Clients["canteen"]
	if client.Name != "食堂评价" || !strings.Contains(client.RedirectURL, "{ticket}") {
		t.Fatalf("客户端字段错误: %+v", client)
	}
	if sso.TicketTTL != time.Minute {
		t.Fatalf("TTL 错误: %v", sso.TicketTTL)
	}
	if sso.UserIDSecret == "" {
		t.Fatal("UserIDSecret 不应为空")
	}
}

func TestLoadSSORejectsInvalid(t *testing.T) {
	cases := []string{
		"canteen",       // 缺 secret
		"canteen|short", // secret 太短
		"canteen|0123456789abcdef|name|https://x/",          // 缺 {ticket}
		"canteen|0123456789abcdef,canteen|0123456789abcdef", // 重复 id
	}
	for _, raw := range cases {
		if _, err := loadSSO(raw, "0123456789abcdef0123456789abcdef", 60); err == nil {
			t.Fatalf("应拒绝非法配置: %q", raw)
		}
	}
}

func TestLoadSSORejectsBadTTL(t *testing.T) {
	if _, err := loadSSO("", "0123456789abcdef0123456789abcdef", 10); err == nil {
		t.Fatal("TTL 过短应报错")
	}
	if _, err := loadSSO("", "0123456789abcdef0123456789abcdef", 301); err == nil {
		t.Fatal("TTL 过长应报错")
	}
}
