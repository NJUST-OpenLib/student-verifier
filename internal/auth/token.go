package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 角色常量。
const (
	RoleStudent = "student"
	RoleAdmin   = "admin"
)

// Claims 是本服务签发的会话声明。
type Claims struct {
	StudentID string `json:"sid"`
	Role      string `json:"role"`
	jwt.RegisteredClaims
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
	if studentID == "" {
		return "", time.Time{}, errors.New("学号不能为空")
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

	claims := Claims{
		StudentID: studentID,
		Role:      role,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.issuer,
			Subject:   studentID,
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
	if claims.StudentID == "" {
		return nil, errors.New("令牌缺少学号声明")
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
