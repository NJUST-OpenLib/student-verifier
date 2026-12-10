package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/casdoor/casdoor-go-sdk/casdoorsdk"
	"github.com/njust-store/student-verifier/internal/config"
)

// CasdoorProvider 通过 Casdoor OpenAPI 管理学生账号。
type CasdoorProvider struct {
	client *casdoorsdk.Client
	org    string
	logger *slog.Logger
}

// NewCasdoor 构造 Casdoor 客户端。
func NewCasdoor(cfg config.Casdoor, logger *slog.Logger) *CasdoorProvider {
	client := casdoorsdk.NewClient(
		cfg.Endpoint,
		cfg.ClientID,
		cfg.ClientSecret,
		cfg.Certificate,
		cfg.Organization,
		cfg.Application,
	)
	return &CasdoorProvider{client: client, org: cfg.Organization, logger: logger}
}

// EnsureStudent 在 Casdoor 中确保该学号账号存在。
// 首次创建时写入姓名占位、教育邮箱、核验标签与学号属性，并设置随机初始密码，
// 避免账号处于无密码状态被直接登录。新建时返回该随机密码，仅用于本次换取令牌。
func (p *CasdoorProvider) EnsureStudent(ctx context.Context, student Student) (bool, string, error) {
	if err := validateStudent(student); err != nil {
		return false, "", err
	}

	client := p.client.WithContext(ctx)

	if existing, err := client.GetUser(student.StudentID); err == nil && existing != nil && existing.Name != "" {
		return false, "", nil
	}

	initialPassword, err := randomPassword()
	if err != nil {
		return false, "", err
	}

	displayName := strings.TrimSpace(student.DisplayName)
	if displayName == "" {
		displayName = student.StudentID
	}

	user := &casdoorsdk.User{
		Owner:         p.org,
		Name:          student.StudentID,
		DisplayName:   displayName,
		Email:         student.Email,
		EmailVerified: true,
		IsVerified:    true,
		Tag:           VerifiedTag,
		Password:      initialPassword,
		Properties: map[string]string{
			"student_id":  student.StudentID,
			"verified_by": "campus_cas",
		},
	}

	affected, err := client.AddUser(user)
	if err != nil {
		return false, "", fmt.Errorf("创建学校账号失败: %w", err)
	}
	if !affected {
		return false, "", errors.New("创建学校账号失败: 上游未返回成功状态")
	}

	if p.logger != nil {
		p.logger.Info("已创建学生账号", slog.String("student_id", student.StudentID))
	}
	return true, initialPassword, nil
}

// PasswordGrant 使用密码模式向 Casdoor 换取标准 OAuth2 访问令牌。
// 仅在首次建号时可用，失败不影响主流程，由调用方决定是否忽略。
func (p *CasdoorProvider) PasswordGrant(ctx context.Context, username, password string) (*ExternalToken, error) {
	if username == "" || password == "" {
		return nil, errors.New("换取令牌缺少账号或密码")
	}

	token, err := p.client.WithContext(ctx).GetOAuthTokenByPassword(username, password)
	if err != nil {
		return nil, fmt.Errorf("换取身份中心令牌失败: %w", err)
	}
	if token == nil || token.AccessToken == "" {
		return nil, errors.New("换取身份中心令牌失败: 响应缺少 access_token")
	}

	expiresIn := int64(0)
	if !token.Expiry.IsZero() {
		expiresIn = int64(time.Until(token.Expiry).Seconds())
		if expiresIn < 0 {
			expiresIn = 0
		}
	}

	return &ExternalToken{
		AccessToken:  token.AccessToken,
		TokenType:    token.Type(),
		RefreshToken: token.RefreshToken,
		ExpiresIn:    expiresIn,
	}, nil
}

// SetPassword 免旧密码设置站内密码，调用方需持有应用级凭证。
func (p *CasdoorProvider) SetPassword(ctx context.Context, studentID, newPassword string) error {
	if studentID == "" {
		return errors.New("学号不能为空")
	}
	ok, err := p.client.WithContext(ctx).SetPassword(p.org, studentID, "", newPassword)
	if err != nil {
		return fmt.Errorf("设置密码失败: %w", err)
	}
	if !ok {
		return errors.New("设置密码失败: 上游未返回成功状态")
	}
	return nil
}

// Exists 判断账号是否已存在。
func (p *CasdoorProvider) Exists(ctx context.Context, studentID string) (bool, error) {
	if studentID == "" {
		return false, errors.New("学号不能为空")
	}
	user, err := p.client.WithContext(ctx).GetUser(studentID)
	if err != nil {
		return false, nil
	}
	return user != nil && user.Name != "", nil
}

func validateStudent(student Student) error {
	if strings.TrimSpace(student.StudentID) == "" {
		return errors.New("学号不能为空")
	}
	if len(student.StudentID) > 64 {
		return errors.New("学号长度超出限制")
	}
	if student.Email == "" {
		return errors.New("邮箱不能为空")
	}
	return nil
}

func randomPassword() (string, error) {
	buffer := make([]byte, 24)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("生成初始密码失败: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
