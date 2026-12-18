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
	"github.com/golang-jwt/jwt/v4"
	"github.com/njust-store/student-verifier/internal/config"
)

// CasdoorProvider 通过 Casdoor OpenAPI 管理学生账号。
type CasdoorProvider struct {
	client      *casdoorsdk.Client
	org         string
	certificate string
	endpoint    string
	logger      *slog.Logger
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
		client:      client,
		org:         cfg.Organization,
		certificate: cfg.Certificate,
		endpoint:    strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"),
		logger:      logger,
	}
}

// VerifyUserCenterToken 校验梨课程用户中心签发的官方 access_token。
//
// 只接受 RS256 签名，要求带 exp 并校验过期时间，iss 必须与配置的账号中心地址一致。
// 返回的 Account 以令牌内的用户 Id（id）与账号名（name）为准，本方法不查账号中心。
func (p *CasdoorProvider) VerifyUserCenterToken(_ context.Context, rawToken string) (*Account, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, errors.New("用户中心令牌不能为空")
	}
	if strings.TrimSpace(p.certificate) == "" {
		return nil, errors.New("未配置用户中心验签证书")
	}

	claims := &casdoorsdk.Claims{}
	token, err := jwt.ParseWithClaims(rawToken, claims, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("不支持的用户中心令牌签名算法: %s", t.Method.Alg())
		}
		return jwt.ParseRSAPublicKeyFromPEM([]byte(p.certificate))
	})
	if err != nil || token == nil || !token.Valid {
		return nil, fmt.Errorf("用户中心令牌验签失败: %w", err)
	}
	if claims.ExpiresAt == nil || time.Now().After(claims.ExpiresAt.Time.Add(30*time.Second)) {
		return nil, errors.New("用户中心令牌缺少有效期或已过期")
	}
	if !sameUserCenterIssuer(claims.Issuer, p.endpoint) {
		return nil, fmt.Errorf("用户中心令牌签发者不匹配: %s", claims.Issuer)
	}
	if claims.IsRefreshToken() {
		return nil, errors.New("只接受用户中心访问令牌")
	}
	uid := strings.TrimSpace(claims.Id)
	name := strings.TrimSpace(claims.Name)
	if uid == "" || name == "" {
		return nil, errors.New("用户中心令牌缺少账号标识")
	}
	return &Account{
		ID:          uid,
		Name:        name,
		DisplayName: claims.DisplayName,
		Email:       claims.Email,
		Tag:         claims.Tag,
		Properties:  claims.Properties,
		WeChat:      claims.WeChat,
		QQ:          claims.QQ,
	}, nil
}

// sameUserCenterIssuer 比较令牌 iss 与配置的账号中心地址，忽略末尾斜杠与大小写。
func sameUserCenterIssuer(issuer, endpoint string) bool {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if issuer == "" || endpoint == "" {
		return false
	}
	return strings.EqualFold(issuer, endpoint)
}

// EnsureStudent 在 Casdoor 中确保该学号账号存在。
// 首次创建时写入姓名占位、教育邮箱、核验标签与学号属性，并设置随机初始密码，
// 避免账号处于无密码状态被直接登录。新建时返回该随机密码，仅用于本次换取令牌。
func (p *CasdoorProvider) EnsureStudent(ctx context.Context, student Student) (bool, string, error) {
	if err := validateStudent(student); err != nil {
		return false, "", err
	}

	client := p.client.WithContext(ctx)

	// 已绑定学号的账号优先：账号中心里这个学生的账号可能叫 user_qs38p7（微信注册后
	// 用教育邮箱补绑），此时按学号查找必然落空，直接 AddUser 会造出第二个账号。
	accountName := strings.TrimSpace(student.CasdoorUser)
	if accountName == "" {
		accountName = student.StudentID
	}

	existing, lookupErr := client.GetUser(accountName)
	if lookupErr == nil && existing != nil && existing.Name != "" {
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
		if existing.Properties["current_student_id"] != student.StudentID {
			existing.Properties["current_student_id"] = student.StudentID
			changed = true
		}
		if existing.Id != "" && existing.Properties["uid"] != existing.Id {
			existing.Properties["uid"] = existing.Id
			changed = true
		}
		if existing.Properties["verified_by"] != VerifiedBySchoolAuth {
			existing.Properties["verified_by"] = VerifiedBySchoolAuth
			changed = true
		}
		if changed {
			if _, err := client.UpdateUserForColumns(existing, []string{"tag", "isVerified", "properties"}); err != nil {
				return false, "", fmt.Errorf("更新学校账号认证信息失败: %w", err)
			}
		}
		return false, "", nil
	}

	// 本地已绑定账号中心账号，但用户中心查不到它：属于数据不一致，
	// 此处按学号新建只会让同一学生出现两个账号，因此直接失败等待人工处理。
	if accountName != student.StudentID {
		return false, "", fmt.Errorf("账号中心账号 %s 不存在，无法复用既有绑定", accountName)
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
			"verified_by": VerifiedBySchoolAuth,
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
		ID:          claims.Id,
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

	account.ID = user.Id
	account.DisplayName = user.DisplayName
	account.AvatarURL = user.Avatar
	account.Email = user.Email
	account.Tag = user.Tag
	account.Properties = user.Properties
	account.WeChat = user.WeChat
	account.QQ = user.QQ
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
		ID:          user.Id,
		Name:        user.Name,
		DisplayName: user.DisplayName,
		AvatarURL:   user.Avatar,
		Email:       user.Email,
		Tag:         user.Tag,
		Properties:  user.Properties,
		WeChat:      user.WeChat,
		QQ:          user.QQ,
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
// verifiedBy 区分本次核验来自学校票据还是教育邮箱，写入 Properties["verified_by"]。
func (p *CasdoorProvider) MarkVerified(ctx context.Context, casdoorUser, studentID, verifiedBy string) error {
	if strings.TrimSpace(casdoorUser) == "" || strings.TrimSpace(studentID) == "" {
		return errors.New("回写核验状态缺少账号或学号")
	}
	if verifiedBy != VerifiedBySchoolAuth && verifiedBy != VerifiedByEduEmail {
		return fmt.Errorf("核验来源取值非法: %s", verifiedBy)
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
	user.Properties["current_student_id"] = studentID
	if user.Id != "" {
		user.Properties["uid"] = user.Id
	}
	user.Properties["verified_by"] = verifiedBy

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

// DetachForMerge 撤销临时账号的核验标记与学号属性，并清空微信、QQ 绑定。
// 账号本身保留，由调用方决定是否调用 DeleteAccount。
func (p *CasdoorProvider) DetachForMerge(ctx context.Context, casdoorUser string) error {
	if strings.TrimSpace(casdoorUser) == "" {
		return errors.New("撤销核验状态缺少账号")
	}
	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		return fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return errors.New("读取账号中心账号失败: 账号不存在")
	}

	user.Tag = ""
	user.IsVerified = false
	user.WeChat = ""
	user.QQ = ""
	properties := make(map[string]string, len(user.Properties))
	for key, value := range user.Properties {
		switch key {
		case "student_id", "current_student_id", "verified_by", "uid", "history_student_ids":
			continue
		}
		properties[key] = value
	}
	user.Properties = properties

	ok, err := client.UpdateUserForColumns(user, []string{"tag", "isVerified", "properties", "wechat", "qq"})
	if err != nil {
		return fmt.Errorf("撤销临时账号核验状态失败: %w", err)
	}
	if !ok {
		return errors.New("撤销临时账号核验状态失败: 上游未返回成功状态")
	}
	return nil
}

// AttachSocial 把微信或 QQ 绑定写到目标账号，空字符串表示保持原值。
func (p *CasdoorProvider) AttachSocial(ctx context.Context, casdoorUser, wechat, qq string) error {
	if strings.TrimSpace(casdoorUser) == "" {
		return errors.New("写入社交绑定缺少账号")
	}
	wechat = strings.TrimSpace(wechat)
	qq = strings.TrimSpace(qq)
	if wechat == "" && qq == "" {
		return nil
	}
	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		return fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if user == nil || user.Name == "" {
		return errors.New("读取账号中心账号失败: 账号不存在")
	}
	columns := make([]string, 0, 2)
	if wechat != "" {
		user.WeChat = wechat
		columns = append(columns, "wechat")
	}
	if qq != "" {
		user.QQ = qq
		columns = append(columns, "qq")
	}
	ok, err := client.UpdateUserForColumns(user, columns)
	if err != nil {
		return fmt.Errorf("写入社交绑定失败: %w", err)
	}
	if !ok {
		return errors.New("写入社交绑定失败: 上游未返回成功状态")
	}
	return nil
}

// DeleteAccount 删除临时账号。账号不存在视为已清理。
func (p *CasdoorProvider) DeleteAccount(ctx context.Context, casdoorUser string) error {
	if strings.TrimSpace(casdoorUser) == "" {
		return errors.New("删除账号缺少账号名")
	}
	client := p.client.WithContext(ctx)
	user, err := client.GetUser(casdoorUser)
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("删除前读取账号失败，视为不存在",
				slog.String("casdoor_user", casdoorUser),
				slog.String("error", err.Error()),
			)
		}
		return nil
	}
	if user == nil || user.Name == "" {
		return nil
	}
	ok, err := client.DeleteUser(user)
	if err != nil {
		return fmt.Errorf("删除账号失败: %w", err)
	}
	if !ok {
		return errors.New("删除账号失败: 上游未返回成功状态")
	}
	return nil
}

// RecordStudentUpgrade 把账号属性的当前学号切到新学号，并追加历史学号。
func (p *CasdoorProvider) RecordStudentUpgrade(ctx context.Context, casdoorUser, newStudentID, oldStudentID string) error {
	if strings.TrimSpace(casdoorUser) == "" || strings.TrimSpace(newStudentID) == "" {
		return errors.New("同步升学属性缺少账号或学号")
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
		user.Properties = make(map[string]string, 4)
	}
	user.Properties["student_id"] = newStudentID
	user.Properties["current_student_id"] = newStudentID
	if user.Id != "" {
		user.Properties["uid"] = user.Id
	}

	history := make([]string, 0, 2)
	seen := make(map[string]struct{}, 2)
	for _, item := range strings.Split(user.Properties["history_student_ids"], ",") {
		item = strings.TrimSpace(item)
		if item == "" || item == newStudentID {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		history = append(history, item)
	}
	if old := strings.TrimSpace(oldStudentID); old != "" && old != newStudentID {
		if _, ok := seen[old]; !ok {
			history = append(history, old)
		}
	}
	user.Properties["history_student_ids"] = strings.Join(history, ",")

	ok, err := client.UpdateUserForColumns(user, []string{"properties"})
	if err != nil {
		return fmt.Errorf("同步升学属性失败: %w", err)
	}
	if !ok {
		return errors.New("同步升学属性失败: 上游未返回成功状态")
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
