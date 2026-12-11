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
	client         *casdoorsdk.Client
	org            string
	masterPassword string
	logger         *slog.Logger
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
	return &CasdoorProvider{
		client:         client,
		org:            cfg.Organization,
		masterPassword: strings.TrimSpace(cfg.MasterPassword),
		logger:         logger,
	}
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
		// 老账号也必须回写认证标签与学号属性，避免历史账号或人工修改后状态漂移。
		if existing.Properties == nil {
			existing.Properties = map[string]string{}
		}
		changed := false
		if existing.Tag != VerifiedTag {
			existing.Tag = VerifiedTag
			changed = true
		}
		if !existing.IsVerified {
			existing.IsVerified = true
			changed = true
		}
		if existing.Properties["student_id"] != student.StudentID {
			existing.Properties["student_id"] = student.StudentID
			changed = true
		}
		if existing.Properties["verified_by"] != "school_auth" {
			existing.Properties["verified_by"] = "school_auth"
			changed = true
		}
		if changed {
			if _, err := client.UpdateUserForColumns(existing, []string{"tag", "isVerified", "properties"}); err != nil {
				return false, "", fmt.Errorf("更新学校账号认证信息失败: %w", err)
			}
		}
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
			"verified_by": "school_auth",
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

// UserCenterToken 为已存在账号换取梨课程用户中心官方令牌。
//
// 使用 Casdoor 组织级 master password 做 impersonation；该密码只在服务端环境变量中，
// 绝不下发客户端。生产环境必须配置 CASDOOR_MASTER_PASSWORD。
func (p *CasdoorProvider) UserCenterToken(ctx context.Context, username string) (*ExternalToken, error) {
	if strings.TrimSpace(username) == "" {
		return nil, errors.New("换取令牌缺少账号")
	}
	if p.masterPassword == "" {
		return nil, errors.New("未配置 CASDOOR_MASTER_PASSWORD，无法为已有账号换取用户中心令牌")
	}

	token, err := p.client.WithContext(ctx).ImpersonateUser(username, p.masterPassword)
	if err != nil {
		return nil, fmt.Errorf("换取用户中心官方令牌失败: %w", err)
	}
	if token == nil || token.AccessToken == "" {
		return nil, errors.New("换取用户中心官方令牌失败: 响应缺少 access_token")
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

// ExchangeCode 用 OAuth2 授权码换取账号中心账号。
//
// 授权码换回的 access_token 是账号中心签发的 JWT，本服务用内置证书在本地验签并解析，
// 直接取得账号名，不调用任何以“当前登录用户”为前提的管理接口。该接口在启用了
// Casbin 逐请求授权的部署中会拒绝应用凭证，而本地验签只依赖证书，不受授权策略影响。
func (p *CasdoorProvider) ExchangeCode(ctx context.Context, code string) (*Account, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("授权码不能为空")
	}

	token, err := p.client.WithContext(ctx).GetOAuthToken(code, "")
	if err != nil {
		return nil, fmt.Errorf("用授权码换取令牌失败: %w", err)
	}
	if token == nil || token.AccessToken == "" {
		return nil, errors.New("用授权码换取令牌失败: 响应缺少 access_token")
	}

	claims, err := p.client.ParseJwtToken(token.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("校验账号中心令牌失败: %w", err)
	}
	if claims.Name == "" {
		return nil, errors.New("校验账号中心令牌失败: 令牌缺少账号名")
	}

	account := &Account{
		Name:        claims.Name,
		DisplayName: claims.DisplayName,
		AvatarURL:   claims.Avatar,
		Email:       claims.Email,
		Tag:         claims.Tag,
		Properties:  claims.Properties,
	}

	// 令牌内只包含部分字段，再用管理接口补全头像与属性。
	// 补全失败不影响登录：账号名已经由验签通过的令牌确认。
	user, err := p.client.WithContext(ctx).GetUser(claims.Name)
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("读取账号资料失败，改用令牌内的基础信息",
				slog.String("casdoor_user", claims.Name),
				slog.String("error", err.Error()),
			)
		}
		return account, nil
	}
	if user == nil || user.Name == "" {
		return account, nil
	}

	account.DisplayName = user.DisplayName
	account.AvatarURL = user.Avatar
	account.Email = user.Email
	account.Tag = user.Tag
	account.Properties = user.Properties
	return account, nil
}

// Profile 读取账号资料快照，用于用户中心展示昵称与头像。
func (p *CasdoorProvider) Profile(ctx context.Context, casdoorUser string) (*Account, error) {
	if strings.TrimSpace(casdoorUser) == "" {
		return nil, errors.New("读取账号资料缺少账号")
	}

	user, err := p.client.WithContext(ctx).GetUser(casdoorUser)
	if err != nil {
		return nil, fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return nil, errors.New("读取账号中心账号失败: 账号不存在")
	}

	return &Account{
		Name:        user.Name,
		DisplayName: user.DisplayName,
		AvatarURL:   user.Avatar,
		Email:       user.Email,
		Tag:         user.Tag,
		Properties:  user.Properties,
	}, nil
}

// UpdateDisplayName 修改昵称并写回账号中心。
// 昵称以账号中心为唯一数据源，本服务不保存副本。
func (p *CasdoorProvider) UpdateDisplayName(ctx context.Context, casdoorUser, displayName string) error {
	if strings.TrimSpace(casdoorUser) == "" {
		return errors.New("修改昵称缺少账号")
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return errors.New("昵称不能为空")
	}

	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		return fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return errors.New("读取账号中心账号失败: 账号不存在")
	}

	user.DisplayName = displayName
	ok, err := client.UpdateUser(user)
	if err != nil {
		return fmt.Errorf("写回昵称失败: %w", err)
	}
	if !ok {
		return errors.New("写回昵称失败: 上游未返回成功状态")
	}
	if p.logger != nil {
		p.logger.Info("已更新账号昵称", slog.String("casdoor_user", casdoorUser))
	}
	return nil
}

// MarkCustomPassword 标记学生已自行设置过密码。
// 首次静默建号写入的是随机密码，该标记让下游应用知道可以走密码登录。
func (p *CasdoorProvider) MarkCustomPassword(ctx context.Context, casdoorUser string) error {
	if strings.TrimSpace(casdoorUser) == "" {
		return errors.New("标记密码状态缺少账号")
	}

	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		return fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return errors.New("读取账号中心账号失败: 账号不存在")
	}

	if user.Properties == nil {
		user.Properties = make(map[string]string, 2)
	}
	if user.Properties["has_custom_password"] == "true" {
		return nil
	}
	user.Properties["has_custom_password"] = "true"

	ok, err := client.UpdateUser(user)
	if err != nil {
		return fmt.Errorf("写回密码状态失败: %w", err)
	}
	if !ok {
		return errors.New("写回密码状态失败: 上游未返回成功状态")
	}
	if p.logger != nil {
		p.logger.Info("已标记自定义密码", slog.String("casdoor_user", casdoorUser))
	}
	return nil
}

// MarkVerified 把核验标签与学号属性回写到账号中心账号。
func (p *CasdoorProvider) MarkVerified(ctx context.Context, casdoorUser, studentID string) error {
	if strings.TrimSpace(casdoorUser) == "" || strings.TrimSpace(studentID) == "" {
		return errors.New("回写核验状态缺少账号或学号")
	}

	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		return fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return errors.New("读取账号中心账号失败: 账号不存在")
	}

	user.Tag = VerifiedTag
	user.IsVerified = true
	if user.Properties == nil {
		user.Properties = make(map[string]string, 2)
	}
	user.Properties["student_id"] = studentID
	user.Properties["verified_by"] = "student_verifier"

	ok, err := client.UpdateUser(user)
	if err != nil {
		return fmt.Errorf("回写账号中心账号失败: %w", err)
	}
	if !ok {
		return errors.New("回写账号中心账号失败: 上游未返回成功状态")
	}
	if p.logger != nil {
		p.logger.Info("已回写核验状态",
			slog.String("casdoor_user", casdoorUser),
			slog.String("student_id", studentID),
		)
	}
	return nil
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
