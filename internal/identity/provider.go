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
	// EnsureStudent 确保账号存在，返回是否本次新建。
	EnsureStudent(ctx context.Context, student Student) (created bool, err error)
	// SetPassword 免旧密码设置站内密码。
	SetPassword(ctx context.Context, studentID, newPassword string) error
	// Exists 判断账号是否已存在。
	Exists(ctx context.Context, studentID string) (bool, error)
}
