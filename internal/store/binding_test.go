package store

import (
	"context"
	"errors"
	"testing"
)

func TestBindStudentIdentityCreatesProfile(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	profile, created, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:     "2026000001",
		CasdoorUser:   "wechat_abc",
		SchoolAccount: "2026000001",
		Email:         "2026000001@njust.edu.cn",
		EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("首次绑定应当成功: %v", err)
	}
	if !created {
		t.Fatal("首次绑定应当标记为新建档案")
	}
	if profile.CasdoorUser != "wechat_abc" {
		t.Fatalf("绑定账号错误: %s", profile.CasdoorUser)
	}
	if !profile.EmailVerified {
		t.Fatal("邮箱验证状态未写入")
	}
	if profile.LoginCount != 1 {
		t.Fatalf("登录计数错误: %d", profile.LoginCount)
	}
}

func TestBindStudentIdentityKeepsExistingProfile(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:   "2026000001",
		CasdoorUser: "wechat_abc",
		Email:       "2026000001@njust.edu.cn",
	}); err != nil {
		t.Fatalf("首次绑定失败: %v", err)
	}

	profile, created, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:     "2026000001",
		CasdoorUser:   "qq_def",
		EmailVerified: false,
	})
	if err != nil {
		t.Fatalf("二次绑定应当成功: %v", err)
	}
	if created {
		t.Fatal("二次绑定不应标记为新建档案")
	}
	if profile.CasdoorUser != "qq_def" {
		t.Fatalf("绑定账号未更新: %s", profile.CasdoorUser)
	}
	if profile.Email != "2026000001@njust.edu.cn" {
		t.Fatalf("邮箱应保留原值，实际: %s", profile.Email)
	}
	if profile.LoginCount != 2 {
		t.Fatalf("登录计数错误: %d", profile.LoginCount)
	}
}

func TestBindStudentIdentityRejectsOccupiedAccount(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:   "2026000001",
		CasdoorUser: "wechat_abc",
	}); err != nil {
		t.Fatalf("首次绑定失败: %v", err)
	}

	_, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:   "2026000002",
		CasdoorUser: "wechat_abc",
	})
	if !errors.Is(err, ErrCasdoorUserBound) {
		t.Fatalf("同一账号绑定第二个学号应当被拒绝，实际: %v", err)
	}

	if _, err := dataStore.GetProfile(ctx, "2026000002"); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("被拒绝的绑定不应留下档案，实际: %v", err)
	}
}

func TestBindStudentIdentityRejectsEmptyInput(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{StudentID: "2026000001"}); err == nil {
		t.Fatal("缺少账号中心账号时应当报错")
	}
	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{CasdoorUser: "wechat_abc"}); err == nil {
		t.Fatal("缺少学号时应当报错")
	}
}

func TestUniqueIndexBlocksDuplicateCasdoorUser(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:   "2026000001",
		CasdoorUser: "wechat_abc",
	}); err != nil {
		t.Fatalf("首次绑定失败: %v", err)
	}

	// 绕过业务层检查，直接写入，验证数据库唯一索引确实生效。
	_, err := dataStore.DB().ExecContext(ctx,
		`INSERT INTO student_profiles
			(student_id, cas_account, email, casdoor_user, email_verified, first_login_at, last_login_at, login_count)
		 VALUES ('2026000002', '', '', 'wechat_abc', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 0)`,
	)
	if err == nil {
		t.Fatal("数据库唯一索引未拦截重复的账号中心账号")
	}
	if !isUniqueViolation(err) {
		t.Fatalf("期望唯一约束错误，实际: %v", err)
	}
}

func TestFindProfileByCasdoorUser(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, err := dataStore.FindProfileByCasdoorUser(ctx, "wechat_abc"); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("未绑定账号应当返回 ErrProfileNotFound，实际: %v", err)
	}

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:   "2026000001",
		CasdoorUser: "wechat_abc",
	}); err != nil {
		t.Fatalf("绑定失败: %v", err)
	}

	profile, err := dataStore.FindProfileByCasdoorUser(ctx, "wechat_abc")
	if err != nil {
		t.Fatalf("按账号查询失败: %v", err)
	}
	if profile.StudentID != "2026000001" {
		t.Fatalf("学号错误: %s", profile.StudentID)
	}

	if _, err := dataStore.FindProfileByCasdoorUser(ctx, "  "); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("空账号应当返回 ErrProfileNotFound，实际: %v", err)
	}
}

func TestUpsertProfileKeepsExistingCasdoorUser(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindStudentIdentity(ctx, BindingInput{
		StudentID:     "2026000001",
		CasdoorUser:   "wechat_abc",
		SchoolAccount: "2026000001",
		Email:         "2026000001@njust.edu.cn",
		EmailVerified: true,
	}); err != nil {
		t.Fatalf("绑定失败: %v", err)
	}

	profile, _, err := dataStore.UpsertProfile(ctx, "2026000001", "2026000001", "2026000001@njust.edu.cn", "2026000001")
	if err != nil {
		t.Fatalf("校园直登写入失败: %v", err)
	}
	if profile.CasdoorUser != "wechat_abc" {
		t.Fatalf("校园直登不应覆盖已绑定的账号，实际: %s", profile.CasdoorUser)
	}
}
