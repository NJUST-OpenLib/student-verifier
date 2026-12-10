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

// Account 是账号中心返回的账号身份快照。
type Account struct {
	Name        string
	DisplayName string
	Email       string
	Tag         string
	Properties  map[string]string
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
