package identity

import "context"

// Student 是本服务维护的学生身份快照。
type Student struct {
	StudentID   string
	Email       string
	DisplayName string
	Tag         string
	// CasdoorUser 指定要回写的账号中心账号名。留空表示按学号查找或新建。
	// 学生此前通过微信或 QQ 注册并用教育邮箱绑定学号时，这里必须是既有账号名，
	// 否则会在账号中心按学号再建一个账号，造成同人双账号。
	CasdoorUser string
}

// VerifiedTag 标记已完成学生身份核验的账号。
const VerifiedTag = "verified_student"

// 核验来源，写入账号属性 Properties["verified_by"]，只允许这两个取值。
const (
	// VerifiedBySchoolAuth 表示经学校统一身份认证票据核验。
	VerifiedBySchoolAuth = "school_auth"
	// VerifiedByEduEmail 表示经教育邮箱验证码核验。
	VerifiedByEduEmail = "edu_email"
)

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

// Account 是账号中心返回的账号身份快照。
type Account struct {
	Name        string
	DisplayName string
	AvatarURL   string
	Email       string
	Tag         string
	Properties  map[string]string
	// WeChat 与 QQ 记录账号中心侧的社交绑定标识，为空表示未绑定。
	WeChat string
	QQ     string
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
	// MarkVerified 的 verifiedBy 只能取 VerifiedBySchoolAuth 或 VerifiedByEduEmail。
	MarkVerified(ctx context.Context, casdoorUser, studentID, verifiedBy string) error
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
