package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func newTestIssuer(t *testing.T) *Issuer {
	t.Helper()
	issuer, err := NewIssuer(testSecret, "student-verifier")
	if err != nil {
		t.Fatalf("创建签发器失败: %v", err)
	}
	return issuer
}

func TestIssueAndParse(t *testing.T) {
	issuer := newTestIssuer(t)

	token, expiresAt, err := issuer.Issue("2026000001", RoleStudent, time.Hour)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if token == "" || time.Until(expiresAt) <= 0 {
		t.Fatal("签发结果异常")
	}

	claims, err := issuer.Parse(token)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.StudentID != "2026000001" || claims.Role != RoleStudent {
		t.Fatalf("声明内容错误: %+v", claims)
	}
	if claims.ID == "" {
		t.Fatal("缺少令牌标识")
	}
}

func TestIssueRejectsInvalidInput(t *testing.T) {
	issuer := newTestIssuer(t)

	if _, _, err := issuer.Issue("", RoleStudent, time.Hour); err == nil {
		t.Fatal("空学号应当被拒绝")
	}
	if _, _, err := issuer.Issue("2026000001", RoleStudent, 0); err == nil {
		t.Fatal("零有效期应当被拒绝")
	}
}

func TestParseRejectsExpiredToken(t *testing.T) {
	issuer := newTestIssuer(t)

	claims := Claims{
		StudentID: "2026000001",
		Role:      RoleStudent,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "student-verifier",
			Subject:   "2026000001",
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-2 * time.Hour)),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
		},
	}
	expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("构造过期令牌失败: %v", err)
	}
	if _, err := issuer.Parse(expired); err == nil {
		t.Fatal("过期令牌应当解析失败")
	}
}

func TestParseRejectsTamperedToken(t *testing.T) {
	issuer := newTestIssuer(t)
	token, _, err := issuer.Issue("2026000001", RoleStudent, time.Hour)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("令牌格式异常")
	}
	tampered := parts[0] + "." + parts[1] + "." + strings.Repeat("a", len(parts[2]))
	if _, err := issuer.Parse(tampered); err == nil {
		t.Fatal("被篡改的令牌应当解析失败")
	}
}

func TestParseRejectsWrongIssuer(t *testing.T) {
	other, err := NewIssuer(testSecret, "another-service")
	if err != nil {
		t.Fatalf("创建签发器失败: %v", err)
	}
	token, _, err := other.Issue("2026000001", RoleStudent, time.Hour)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}

	if _, err := newTestIssuer(t).Parse(token); err == nil {
		t.Fatal("签发者不匹配的令牌应当解析失败")
	}
}

func TestNewIssuerRejectsShortSecret(t *testing.T) {
	if _, err := NewIssuer("short", "student-verifier"); err == nil {
		t.Fatal("过短的密钥应当被拒绝")
	}
}

func TestIssuePendingSessionUsesBindOnlyScopeAndUID(t *testing.T) {
	issuer := newTestIssuer(t)

	token, _, err := issuer.IssueSession(Session{
		UID:         "uid-wechat_abc",
		CasdoorUser: "wechat_abc",
		Role:        RolePending,
	}, time.Hour)
	if err != nil {
		t.Fatalf("签发待补认证令牌失败: %v", err)
	}
	claims, err := issuer.Parse(token)
	if err != nil {
		t.Fatalf("解析待补认证令牌失败: %v", err)
	}
	if claims.Scope != ScopeBindOnly || claims.UID != "uid-wechat_abc" || claims.Subject != "uid-wechat_abc" {
		t.Fatalf("待补认证令牌声明错误: %+v", claims)
	}

	if _, _, err := issuer.IssueSession(Session{
		UID:         "uid-wechat_abc",
		CasdoorUser: "wechat_abc",
		Role:        RolePending,
		Scope:       ScopeFull,
	}, time.Hour); err == nil {
		t.Fatal("待补认证会话不允许使用 full 作用域")
	}
}

func TestIssueBoundSessionUsesFullScopeAndSubjectIsUID(t *testing.T) {
	issuer := newTestIssuer(t)

	token, _, err := issuer.IssueSession(Session{
		UID:         "uid-2026000001",
		StudentID:   "2026000001",
		CasdoorUser: "2026000001",
		Role:        RoleStudent,
	}, time.Hour)
	if err != nil {
		t.Fatalf("签发正式令牌失败: %v", err)
	}
	claims, err := issuer.Parse(token)
	if err != nil {
		t.Fatalf("解析正式令牌失败: %v", err)
	}
	if claims.Scope != ScopeFull || claims.UID != "uid-2026000001" || claims.Subject != "uid-2026000001" {
		t.Fatalf("正式令牌声明错误: %+v", claims)
	}
	if claims.StudentID != "2026000001" {
		t.Fatalf("正式令牌学号错误: %+v", claims)
	}
}

func TestParseRejectsScopeRoleMismatch(t *testing.T) {
	issuer := newTestIssuer(t)

	claims := Claims{
		StudentID: "2026000001",
		UID:       "uid-2026000001",
		Role:      RoleStudent,
		Scope:     ScopeBindOnly,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "student-verifier",
			Subject:   "uid-2026000001",
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	forged, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("构造令牌失败: %v", err)
	}
	if _, err := issuer.Parse(forged); err == nil {
		t.Fatal("正式角色携带 bind_only 作用域应当被拒绝")
	}
}
