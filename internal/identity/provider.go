package identity

import "context"

// Student 是本服务维护的学生身份快照。
type Student struct {
	StudentID   string
	Email       string
	DisplayName string
	Tag         string
}

// VerifiedTag 标记已完成学生身份核验的账号。
const VerifiedTag = "verified_student"

// Provider 抽象身份中心操作，便于测试替换。
type Provider interface {
	// EnsureStudent 确保账号存在，返回是否本次新建，以及新建时生成的初始随机密码。
	// 账号已存在时初始密码为空字符串。
	EnsureStudent(ctx context.Context, student Student) (created bool, initialPassword string, err error)
	// SetPassword 免旧密码设置站内密码。
	SetPassword(ctx context.Context, studentID, newPassword string) error
	// Exists 判断账号是否已存在。
	Exists(ctx context.Context, studentID string) (bool, error)
}

// ExternalToken 是身份中心签发的访问令牌，用于可选的直接调用 Casdoor 接口。
type ExternalToken struct {
	AccessToken  string
	TokenType    string
	RefreshToken string
	ExpiresIn    int64
}

// PasswordTokenProvider 是用密码模式换取身份中心令牌的可选能力。
// 只有首次静默建号时手里存在刚生成的随机密码，才具备调用条件。
type PasswordTokenProvider interface {
	PasswordGrant(ctx context.Context, username, password string) (*ExternalToken, error)
}

// UserCenterTokenProvider 为已存在账号换取梨课程用户中心官方令牌。
//
// 实现必须只在服务端使用高权限凭据（例如 Casdoor 组织 master password），
// 不能把该凭据下发给客户端。
type UserCenterTokenProvider interface {
	UserCenterToken(ctx context.Context, username string) (*ExternalToken, error)
}

// Account 是账号中心返回的账号身份快照。
type Account struct {
	Name        string
	DisplayName string
	AvatarURL   string
	Email       string
	Tag         string
	Properties  map[string]string
}

// HasCustomPassword 判断账号是否已经设置过自定义密码。
// 首次静默建号写入的是随机密码，学生并不知晓，需要据此提示用户设置。
func (a *Account) HasCustomPassword() bool {
	if a == nil || a.Properties == nil {
		return false
	}
	return a.Properties["has_custom_password"] == "true"
}

// OAuthProvider 用授权码换取账号中心账号，供微信与 QQ 登录使用。
type OAuthProvider interface {
	ExchangeCode(ctx context.Context, code string) (*Account, error)
}

// VerifiedMarker 把核验结果回写到账号中心账号。
// 回写失败不影响本地绑定，由调用方决定是否提示。
type VerifiedMarker interface {
	MarkVerified(ctx context.Context, casdoorUser, studentID string) error
}

// ProfileEditor 维护账号中心账号的展示资料与密码状态。
// 账号中心是昵称与头像的唯一数据源，本服务只做读写，不留本地副本。
type ProfileEditor interface {
	// Profile 读取账号资料快照。
	Profile(ctx context.Context, casdoorUser string) (*Account, error)
	// UpdateDisplayName 修改昵称，写回账号中心。
	UpdateDisplayName(ctx context.Context, casdoorUser, displayName string) error
	// MarkCustomPassword 在密码写入成功后标记 has_custom_password，
	// 供下游应用判断该账号是否已具备可用的密码登录方式。
	MarkCustomPassword(ctx context.Context, casdoorUser string) error
}
