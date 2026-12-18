package store

import (
	"context"
	"errors"
	"testing"
)

func TestBindProfileCreatesProfileWithUID(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	profile, created, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:     "2026000001",
		UID:           "uid-wechat_abc",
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
	if profile.UID != "uid-wechat_abc" || profile.CasdoorUser != "wechat_abc" {
		t.Fatalf("绑定账号错误: %+v", profile)
	}
	if !profile.EmailVerified || !profile.IsPrimary || profile.Status != "active" || profile.Stage != "undergraduate" {
		t.Fatalf("档案默认状态错误: %+v", profile)
	}
	if profile.VerifiedAt == "" || profile.LoginCount != 1 {
		t.Fatalf("核验时间或登录计数错误: %+v", profile)
	}
}

func TestBindProfileRejectsStudentOwnedByOtherUID(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "2026000001",
		UID:         "uid-wechat_abc",
		CasdoorUser: "wechat_abc",
	}); err != nil {
		t.Fatalf("首次绑定失败: %v", err)
	}

	_, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "2026000001",
		UID:         "uid-qq_def",
		CasdoorUser: "qq_def",
	})
	if !errors.Is(err, ErrStudentIDBound) {
		t.Fatalf("学号已被其他 uid 占用应当拒绝，实际: %v", err)
	}
}

func TestBindProfileRejectsAccountWithOtherPrimary(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "2026000001",
		UID:         "uid-wechat_abc",
		CasdoorUser: "wechat_abc",
	}); err != nil {
		t.Fatalf("首次绑定失败: %v", err)
	}

	_, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "2026000002",
		UID:         "uid-wechat_abc",
		CasdoorUser: "wechat_abc",
	})
	if !errors.Is(err, ErrAccountHasPrimary) {
		t.Fatalf("同一 uid 绑定第二个主学号应当拒绝，实际: %v", err)
	}
}

func TestBindProfileUpgradesLegacyRow(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.UpsertProfile(ctx, "2026000001", "2026000001", "2026000001@njust.edu.cn", "wechat_abc"); err != nil {
		t.Fatalf("写入存量档案失败: %v", err)
	}

	profile, created, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:     "2026000001",
		UID:           "uid-wechat_abc",
		CasdoorUser:   "wechat_abc",
		SchoolAccount: "2026000001",
		EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("存量档案绑定失败: %v", err)
	}
	if created {
		t.Fatal("存量档案不应标记为新建")
	}
	if profile.UID != "uid-wechat_abc" || !profile.IsPrimary {
		t.Fatalf("存量档案 uid 未写入: %+v", profile)
	}
	if profile.LoginCount != 2 {
		t.Fatalf("登录计数错误: %d", profile.LoginCount)
	}
}

func TestBindProfileRejectsEmptyInput(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{StudentID: "2026000001"}); err == nil {
		t.Fatal("缺少 uid 时应当报错")
	}
	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{UID: "uid-wechat_abc"}); err == nil {
		t.Fatal("缺少学号时应当报错")
	}
}

func TestFindProfileByCasdoorUser(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, err := dataStore.FindProfileByCasdoorUser(ctx, "wechat_abc"); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("未绑定账号应当返回 ErrProfileNotFound，实际: %v", err)
	}

	if _, err := dataStore.EnsureUserWithStatus(ctx, "uid-wechat_abc", "wechat_abc", UserStatusActive); err != nil {
		t.Fatalf("写入账号记录失败: %v", err)
	}
	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "2026000001",
		UID:         "uid-wechat_abc",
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

func TestUsersUniqueCasdoorName(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, err := dataStore.EnsurePendingUser(ctx, "uid-a", "wechat_abc"); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	if _, err := dataStore.EnsurePendingUser(ctx, "uid-b", "wechat_abc"); err != nil {
		t.Fatalf("同名账号应返回既有记录: %v", err)
	}
	user, err := dataStore.GetUserByCasdoorUser(ctx, "wechat_abc")
	if err != nil || user.UID != "uid-a" {
		t.Fatalf("同一账号名不应映射到两个 uid: %v %+v", err, user)
	}
	if count, err := dataStore.CountUsersByStatus(ctx, UserStatusPendingVerify); err != nil || count != 1 {
		t.Fatalf("账户记录数量错误: %v %d", err, count)
	}
}

func TestPendingUserLifecycleAndCleanup(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	user, err := dataStore.EnsurePendingUser(ctx, "uid-pending", "wechat_new")
	if err != nil {
		t.Fatalf("创建待核验账号失败: %v", err)
	}
	if user.Status != UserStatusPendingVerify {
		t.Fatalf("初始状态错误: %s", user.Status)
	}
	if err := dataStore.AddIdentity(ctx, "uid-pending", ProviderWeChat, "openid-1"); err != nil {
		t.Fatalf("登记登录方式失败: %v", err)
	}

	expired, err := dataStore.ListExpiredPendingUsers(ctx, "9999-01-01T00:00:00Z", 10)
	if err != nil || len(expired) != 1 || expired[0].UID != "uid-pending" {
		t.Fatalf("应列出超期待核验账号: %v %+v", err, expired)
	}
	notExpired, err := dataStore.ListExpiredPendingUsers(ctx, "2000-01-01T00:00:00Z", 10)
	if err != nil || len(notExpired) != 0 {
		t.Fatalf("未到期不应被列出: %v %+v", err, notExpired)
	}

	removed, err := dataStore.PurgePendingUser(ctx, "uid-pending")
	if err != nil || !removed {
		t.Fatalf("清理失败: %v %v", err, removed)
	}
	if _, err := dataStore.GetUser(ctx, "uid-pending"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("清理后账号应不存在: %v", err)
	}
	identities, err := dataStore.ListIdentities(ctx, "uid-pending")
	if err != nil || len(identities) != 0 {
		t.Fatalf("清理后登录方式应清空: %v %+v", err, identities)
	}
}

func TestPurgePendingUserSkipsActiveAccount(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, err := dataStore.EnsureUserWithStatus(ctx, "uid-active", "active_user", UserStatusActive); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	removed, err := dataStore.PurgePendingUser(ctx, "uid-active")
	if err != nil || removed {
		t.Fatalf("active 账号不应被清理: %v %v", err, removed)
	}
	if _, err := dataStore.GetUser(ctx, "uid-active"); err != nil {
		t.Fatalf("active 账号应保留: %v", err)
	}
}

func TestMoveIdentitiesAndConflicts(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if err := dataStore.AddIdentity(ctx, "uid-temp", ProviderWeChat, "openid-b"); err != nil {
		t.Fatalf("登记临时账号登录方式失败: %v", err)
	}
	if err := dataStore.AddIdentity(ctx, "uid-temp", ProviderQQ, "qq-b"); err != nil {
		t.Fatalf("登记临时账号 QQ 失败: %v", err)
	}
	if err := dataStore.AddIdentity(ctx, "uid-target", ProviderWeChat, "openid-shared"); err != nil {
		t.Fatalf("登记目标账号登录方式失败: %v", err)
	}
	if err := dataStore.MoveIdentities(ctx, "uid-temp", "uid-target"); err != nil {
		t.Fatalf("迁移登录方式失败: %v", err)
	}
	moved, err := dataStore.ListIdentities(ctx, "uid-target")
	if err != nil || len(moved) != 3 {
		t.Fatalf("目标账号应有 3 条登录方式: %v %+v", err, moved)
	}
	left, err := dataStore.ListIdentities(ctx, "uid-temp")
	if err != nil || len(left) != 0 {
		t.Fatalf("来源账号登录方式应清空: %v %+v", err, left)
	}

	if err := dataStore.AddIdentity(ctx, "uid-temp", ProviderWeChat, "openid-shared"); !errors.Is(err, ErrIdentityBound) {
		t.Fatalf("已归属他人的登录方式应拒绝登记，实际: %v", err)
	}
	bound, err := dataStore.HasIdentityProvider(ctx, "uid-target", ProviderWeChat)
	if err != nil || !bound {
		t.Fatalf("应能查到已绑定的微信: %v %v", err, bound)
	}
	bound, err = dataStore.HasIdentityProvider(ctx, "uid-target", ProviderEduEmail)
	if err != nil || bound {
		t.Fatalf("未绑定的登录方式不应命中: %v %v", err, bound)
	}
}

func TestUpgradePrimaryProfile(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if _, err := dataStore.EnsureUserWithStatus(ctx, "uid-1", "wechat_abc", UserStatusActive); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{
		StudentID:   "B001",
		UID:         "uid-1",
		CasdoorUser: "wechat_abc",
		Email:       "B001@njust.edu.cn",
	}); err != nil {
		t.Fatalf("预置学籍失败: %v", err)
	}

	newProfile, oldProfile, err := dataStore.UpgradePrimaryProfile(ctx, "uid-1", "M002", "M002@njust.edu.cn", "master", "wechat_abc")
	if err != nil {
		t.Fatalf("升级失败: %v", err)
	}
	if newProfile.StudentID != "M002" || !newProfile.IsPrimary || newProfile.Status != "active" || newProfile.Stage != "master" || newProfile.UID != "uid-1" {
		t.Fatalf("新学籍档案错误: %+v", newProfile)
	}
	if oldProfile.StudentID != "B001" || oldProfile.IsPrimary || oldProfile.Status != "graduated" {
		t.Fatalf("旧学籍档案应归档: %+v", oldProfile)
	}
	profiles, err := dataStore.ListProfilesByUID(ctx, "uid-1")
	if err != nil || len(profiles) != 2 || profiles[0].StudentID != "M002" {
		t.Fatalf("账号应保留两条学籍档案且主档案在前: %v %+v", err, profiles)
	}

	if _, _, err := dataStore.UpgradePrimaryProfile(ctx, "uid-1", "M002", "M002@njust.edu.cn", "master", "wechat_abc"); err != nil {
		t.Fatalf("升级到同一学号应幂等: %v", err)
	}

	if _, err := dataStore.EnsureUserWithStatus(ctx, "uid-2", "other", UserStatusActive); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	if _, _, err := dataStore.BindProfile(ctx, ProfileBinding{StudentID: "P003", UID: "uid-2", CasdoorUser: "other"}); err != nil {
		t.Fatalf("预置其他学籍失败: %v", err)
	}
	if _, _, err := dataStore.UpgradePrimaryProfile(ctx, "uid-1", "P003", "P003@njust.edu.cn", "phd", "wechat_abc"); !errors.Is(err, ErrStudentIDBound) {
		t.Fatalf("占用他人学号应拒绝，实际: %v", err)
	}
}

func TestIdentityAuditBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	entry := IdentityAudit{
		Action:     IdentityActionMerge,
		FromUID:    "uid-temp",
		ToUID:      "uid-target",
		Provider:   ProviderWeChat,
		Identifier: "2026000001",
		StudentID:  "2026000001",
		DetailJSON: `{"wechat":"openid-b"}`,
	}
	if err := dataStore.AppendIdentityAudit(ctx, entry); err != nil {
		t.Fatalf("写入审计失败: %v", err)
	}
	entries, err := dataStore.IdentityAuditsByStudent(ctx, "2026000001", 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("读取审计失败: %v %+v", err, entries)
	}
	got := entries[0]
	if got.Action != IdentityActionMerge || got.FromUID != "uid-temp" || got.ToUID != "uid-target" || got.DetailJSON != entry.DetailJSON {
		t.Fatalf("审计内容错误: %+v", got)
	}
}
