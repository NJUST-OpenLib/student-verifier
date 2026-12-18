package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 角色常量。
const (
	RoleStudent = "student"
	RoleAdmin   = "admin"
	// RolePending 表示已通过账号中心登录但尚未绑定学号，只能访问补认证接口。
	RolePending = "pending"
)

// 令牌作用域。bind_only 只能访问档案与补认证接口，业务接口一律 403。
const (
	ScopeFull     = "full"
	ScopeBindOnly = "bind_only"
)

// Claims 是本服务签发的会话声明。
type Claims struct {
	StudentID string `json:"sid"`
	// UID 是账号中心用户 Id（OIDC 令牌 sub），本地不可变主键。
	// 兼容旧令牌，允许为空；新签发的令牌都会带上。
	UID  string `json:"uid,omitempty"`
	Role string `json:"role"`
	// Scope 为 bind_only 时禁止访问业务接口。
	Scope string `json:"scope,omitempty"`
	// CasdoorUser 是账号中心账号名，仅补认证流程与账号回写需要。
	CasdoorUser string `json:"cau,omitempty"`
	jwt.RegisteredClaims
}

// Session 描述一次登录态。
// StudentID 为空的会话必然是 RolePending，凭 CasdoorUser 识别身份。
type Session struct {
	StudentID   string
	UID         string
	CasdoorUser string
	Role        string
	Scope       string
}

// Issuer 负责签发与校验会话令牌。
type Issuer struct {
	secret []byte
	issuer string
}

// NewIssuer 创建令牌签发器，secret 长度由配置层保证。
func NewIssuer(secret, issuer string) (*Issuer, error) {
	if len(secret) < 32 {
		return nil, errors.New("会话密钥长度不足 32 字节")
	}
	if issuer == "" {
		return nil, errors.New("签发者标识不能为空")
	}
	return &Issuer{secret: []byte(secret), issuer: issuer}, nil
}

// Issue 签发访问令牌，返回令牌文本与过期时间。
func (i *Issuer) Issue(studentID, role string, ttl time.Duration) (string, time.Time, error) {
	return i.IssueSession(Session{StudentID: studentID, Role: role}, ttl)
}

// IssueSession 按会话描述签发令牌。
func (i *Issuer) IssueSession(session Session, ttl time.Duration) (string, time.Time, error) {
	role := session.Role
	if role == "" {
		role = RoleStudent
	}
	if role != RoleStudent && role != RoleAdmin && role != RolePending {
		return "", time.Time{}, errors.New("角色取值非法")
	}
	scope := session.Scope
	if role == RolePending {
		if session.CasdoorUser == "" {
			return "", time.Time{}, errors.New("待补认证会话缺少账号中心账号")
		}
		if scope == "" {
			scope = ScopeBindOnly
		}
		if scope != ScopeBindOnly {
			return "", time.Time{}, errors.New("待补认证会话只能使用 bind_only 作用域")
		}
	} else {
		if session.StudentID == "" {
			return "", time.Time{}, errors.New("学号不能为空")
		}
		if scope == "" {
			scope = ScopeFull
		}
		if scope != ScopeFull {
			return "", time.Time{}, errors.New("正式会话作用域非法")
		}
	}
	if ttl <= 0 {
		return "", time.Time{}, errors.New("有效期必须大于 0")
	}

	now := time.Now().UTC()
	expiresAt := now.Add(ttl)
	tokenID, err := randomTokenID()
	if err != nil {
		return "", time.Time{}, err
	}

	subject := strings.TrimSpace(session.UID)
	if subject == "" {
		subject = session.StudentID
	}
	if subject == "" {
		subject = session.CasdoorUser
	}

	claims := Claims{
		StudentID:   session.StudentID,
		UID:         strings.TrimSpace(session.UID),
		Role:        role,
		Scope:       scope,
		CasdoorUser: session.CasdoorUser,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.issuer,
			Subject:   subject,
			ID:        tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
	}

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("签发令牌失败: %w", err)
	}
	return signed, expiresAt, nil
}

// Parse 校验令牌签名与声明，只接受 HS256。
func (i *Issuer) Parse(raw string) (*Claims, error) {
	if raw == "" {
		return nil, errors.New("令牌为空")
	}
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(
		raw,
		claims,
		func(token *jwt.Token) (any, error) {
			if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("不支持的签名算法: %s", token.Header["alg"])
			}
			return i.secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(i.issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, errors.New("令牌无效")
	}
	switch claims.Role {
	case RoleStudent, RoleAdmin:
		if claims.StudentID == "" {
			return nil, errors.New("令牌缺少学号声明")
		}
		// 旧令牌没有 scope 字段，按正式会话处理。
		if claims.Scope == "" {
			claims.Scope = ScopeFull
		}
		if claims.Scope != ScopeFull {
			return nil, errors.New("令牌作用域与角色不匹配")
		}
	case RolePending:
		if claims.CasdoorUser == "" {
			return nil, errors.New("令牌缺少账号中心账号声明")
		}
		if claims.Scope == "" {
			claims.Scope = ScopeBindOnly
		}
		if claims.Scope != ScopeBindOnly {
			return nil, errors.New("待补认证令牌作用域非法")
		}
	default:
		return nil, errors.New("令牌角色取值非法")
	}
	return claims, nil
}

func randomTokenID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("生成令牌标识失败: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
