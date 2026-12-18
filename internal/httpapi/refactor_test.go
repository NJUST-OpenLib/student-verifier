package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/store"
)

// 验收 2：先网页后 App。网页待补认证绑定学号后，App 用同一学号密码登录，
// 必须复用同一个 uid 与账号，不产生第二个账号。
func TestWebBindThenAppLoginKeepsSingleAccount(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	pendingToken := pendingSession(t, env, "wechat_abc")
	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-student",
	}, pendingToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("网页待补认证绑定失败: %d %+v", status, response.Error)
	}
	webData := decodeData(t, response)
	webClaims, err := env.issuer.Parse(webData["token"].(string))
	if err != nil {
		t.Fatalf("解析网页绑定令牌失败: %v", err)
	}
	if webClaims.UID != "uid-wechat_abc" {
		t.Fatalf("网页绑定后 uid 错误: %q", webClaims.UID)
	}

	appToken, appData := login(t, env.router, "ST-student-second")
	if created, _ := appData["isNewUser"].(bool); created {
		t.Fatal("复用既有账号的 App 登录不应标记为新用户")
	}
	appClaims, err := env.issuer.Parse(appToken)
	if err != nil {
		t.Fatalf("解析 App 令牌失败: %v", err)
	}
	if appClaims.UID != "uid-wechat_abc" || appClaims.StudentID != "2026000002" {
		t.Fatalf("App 登录应落到同一个 uid: uid=%q sid=%q", appClaims.UID, appClaims.StudentID)
	}
	if _, exists := env.identity.users["2026000002"]; exists {
		t.Fatal("App 登录按学号另建了账号中心账号")
	}
	if len(env.identity.users) != 1 {
		t.Fatalf("账号中心账号应只有 1 个，实际 %d: %v", len(env.identity.users), env.identity.users)
	}
	active, err := env.store.CountUsersByStatus(ctx, store.UserStatusActive)
	if err != nil || active != 1 {
		t.Fatalf("本地应只有 1 个 active 账号: %v %d", err, active)
	}
	if pending, _ := env.store.CountUsersByStatus(ctx, store.UserStatusPendingVerify); pending != 0 {
		t.Fatalf("不应残留 pending_verify 账号: %d", pending)
	}
	profile, err := env.store.GetProfile(ctx, "2026000002")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.UID != "uid-wechat_abc" || profile.CasdoorUser != "wechat_abc" || !profile.IsPrimary {
		t.Fatalf("档案应保留原账号绑定: %+v", profile)
	}
}

// 验收 3：先 App 后微信。App 学号密码建号后，微信新账号验证同一学号，
// 必须合并到原 uid，临时账号标记 merged 并被清理，不得出现双账号带核验标签。
func TestAppAccountThenWeChatMergesIntoSingleUID(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	loginToken, _ := login(t, env.router, "ST-good")
	baseClaims, err := env.issuer.Parse(loginToken)
	if err != nil {
		t.Fatalf("解析 App 登录令牌失败: %v", err)
	}
	if baseClaims.UID != "uid-2026000001" {
		t.Fatalf("App 建号 uid 错误: %q", baseClaims.UID)
	}

	env.identity.wechat["wechat_new"] = "openid-new"
	pendingToken := pendingSession(t, env, "wechat_new")
	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-good-verify",
	}, pendingToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("微信账号验证学号失败: %d %+v", status, response.Error)
	}
	data := decodeData(t, response)
	claims, err := env.issuer.Parse(data["token"].(string))
	if err != nil {
		t.Fatalf("解析合并后令牌失败: %v", err)
	}
	if claims.UID != "uid-2026000001" || claims.StudentID != "2026000001" {
		t.Fatalf("合并后令牌应回到原 uid: uid=%q sid=%q", claims.UID, claims.StudentID)
	}

	tempUser, err := env.store.GetUser(ctx, "uid-wechat_new")
	if err != nil {
		t.Fatalf("临时账号记录应保留审计: %v", err)
	}
	if tempUser.Status != store.UserStatusMerged || tempUser.MergedInto != "uid-2026000001" {
		t.Fatalf("临时账号应标记 merged 指向原 uid: %+v", tempUser)
	}
	if tempUser.CasdoorUser != "" {
		t.Fatalf("合并后应释放临时账号名，实际 %q", tempUser.CasdoorUser)
	}
	if !env.identity.deleted["wechat_new"] {
		t.Fatal("临时 Casdoor 账号应被删除")
	}
	if env.identity.markOf("wechat_new") != "" || env.identity.wechat["wechat_new"] != "" {
		t.Fatal("临时账号的核验标记与社交绑定应清空")
	}
	if env.identity.markOf("2026000001") != "2026000001" {
		t.Fatalf("原账号应持有核验标记，实际 %q", env.identity.markOf("2026000001"))
	}
	if env.identity.wechat["2026000001"] != "openid-new" {
		t.Fatalf("微信绑定应迁移到原账号，实际 %q", env.identity.wechat["2026000001"])
	}
	if len(env.identity.users) != 1 {
		t.Fatalf("账号中心只应保留原账号，实际 %v", env.identity.users)
	}

	active, _ := env.store.CountUsersByStatus(ctx, store.UserStatusActive)
	merged, _ := env.store.CountUsersByStatus(ctx, store.UserStatusMerged)
	if active != 1 || merged != 1 {
		t.Fatalf("账号状态统计错误: active=%d merged=%d", active, merged)
	}
	audits, err := env.store.IdentityAuditsByStudent(ctx, "2026000001", 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("应写入合并审计: %v %+v", err, audits)
	}
	mergeAudit := audits[0]
	if mergeAudit.Action != store.IdentityActionMerge || mergeAudit.FromUID != "uid-wechat_new" || mergeAudit.ToUID != "uid-2026000001" {
		t.Fatalf("合并审计字段错误: %+v", mergeAudit)
	}
	if !strings.Contains(mergeAudit.DetailJSON, "wechat_new") || !strings.Contains(mergeAudit.DetailJSON, "openid-new") {
		t.Fatalf("合并审计应备份迁移前凭证: %s", mergeAudit.DetailJSON)
	}
	identities, err := env.store.ListIdentities(ctx, "uid-2026000001")
	if err != nil {
		t.Fatalf("读取原账号登录方式失败: %v", err)
	}
	foundWeChat := false
	for _, item := range identities {
		if item.Provider == store.ProviderWeChat && item.Identifier == "openid-new" {
			foundWeChat = true
		}
	}
	if !foundWeChat {
		t.Fatalf("微信登录方式未迁移到原 uid: %+v", identities)
	}
}

// 验收 4：防抢绑。原账号已绑微信 A 时，微信 B 验证同一学号必须被拦截。
func TestSameProviderRebindIsBlocked(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	seedBinding(t, env, "2026000002", "wx_owner")
	if err := env.store.AddIdentity(ctx, "uid-wx_owner", store.ProviderWeChat, "openid-A"); err != nil {
		t.Fatalf("预置微信登录方式失败: %v", err)
	}
	env.identity.wechat["wx_owner"] = "openid-A"
	env.identity.wechat["wx_intruder"] = "openid-B"

	pendingToken := pendingSession(t, env, "wx_intruder")
	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-student",
	}, pendingToken)
	if status != http.StatusConflict {
		t.Fatalf("同类型社交绑定冲突应返回 409，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeStudentIDAlreadyBound {
		t.Fatalf("错误码应为 STUDENT_ID_ALREADY_BOUND: %+v", response.Error)
	}

	profile, err := env.store.GetProfile(ctx, "2026000002")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.UID != "uid-wx_owner" || profile.CasdoorUser != "wx_owner" {
		t.Fatalf("原绑定被改写: %+v", profile)
	}
	if env.identity.wechat["wx_owner"] != "openid-A" {
		t.Fatalf("原账号微信绑定被覆盖: %q", env.identity.wechat["wx_owner"])
	}
	if env.identity.deleted["wx_owner"] {
		t.Fatal("原账号不应被删除")
	}
	audits, err := env.store.IdentityAuditsByStudent(ctx, "2026000002", 10)
	if err != nil {
		t.Fatalf("读取审计失败: %v", err)
	}
	for _, item := range audits {
		if item.Action == store.IdentityActionMerge {
			t.Fatalf("被拦截的绑定不应产生合并审计: %+v", item)
		}
	}
}

// 验收 5：bind_only 会话访问业务接口返回 403 NEED_BIND_STUDENT_ID。
func TestPendingTokenBlockedFromBusinessAPIs(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "wechat_abc")

	status, _ := call(t, env.router, http.MethodGet, "/api/user/profile", nil, token)
	if status != http.StatusOK {
		t.Fatalf("待补认证会话应可读取档案状态，实际 %d", status)
	}

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/user/nickname", map[string]string{"nickname": "新昵称"}},
		{http.MethodGet, "/api/user/login-history", nil},
		{http.MethodPost, "/api/user/set-password", map[string]string{"password": "abc12345", "confirmPassword": "abc12345"}},
		{http.MethodGet, "/api/user/devices", nil},
	}
	for _, testCase := range cases {
		status, response := call(t, env.router, testCase.method, testCase.path, testCase.body, token)
		if status != http.StatusForbidden {
			t.Fatalf("%s %s 应返回 403，实际 %d", testCase.method, testCase.path, status)
		}
		if response.Error == nil || response.Error.Code != codeNeedBindStudentID {
			t.Fatalf("%s %s 错误码应为 NEED_BIND_STUDENT_ID: %+v", testCase.method, testCase.path, response.Error)
		}
	}
}

// 验收补充：48 小时未绑定的 pending_verify 账号被清理，active 与未到期账号保留。
func TestCleanupPendingUsersRemovesOnlyExpired(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	if _, err := env.store.EnsurePendingUser(ctx, "uid-old", "old_nick"); err != nil {
		t.Fatalf("写入超期账号失败: %v", err)
	}
	if err := env.store.AddIdentity(ctx, "uid-old", store.ProviderWeChat, "openid-old"); err != nil {
		t.Fatalf("写入超期账号登录方式失败: %v", err)
	}
	if _, err := env.store.EnsurePendingUser(ctx, "uid-new", "new_nick"); err != nil {
		t.Fatalf("写入新账号失败: %v", err)
	}
	if _, err := env.store.EnsureUserWithStatus(ctx, "uid-active-old", "active_old", store.UserStatusActive); err != nil {
		t.Fatalf("写入有效账号失败: %v", err)
	}
	oldTime := time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339)
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE users SET created_at = ? WHERE uid IN ('uid-old', 'uid-active-old')`, oldTime); err != nil {
		t.Fatalf("回填创建时间失败: %v", err)
	}

	removed := CleanupPendingUsers(ctx, log, env.store, env.identity, time.Now)
	if removed != 1 {
		t.Fatalf("应清理 1 个超期待核验账号，实际 %d", removed)
	}
	if !env.identity.deleted["old_nick"] {
		t.Fatal("应删除超期待核验账号对应的临时 Casdoor 账号")
	}
	if _, err := env.store.GetUser(ctx, "uid-old"); err == nil {
		t.Fatal("超期账号本地记录应删除")
	}
	if u, err := env.store.GetUser(ctx, "uid-new"); err != nil || u.Status != store.UserStatusPendingVerify {
		t.Fatalf("新账号不应被清理: %v %+v", err, u)
	}
	if _, err := env.store.GetUser(ctx, "uid-active-old"); err != nil {
		t.Fatalf("active 账号不应被清理: %v", err)
	}
	if env.identity.deleted["active_old"] || env.identity.deleted["new_nick"] {
		t.Fatal("不应删除未到期或已激活账号")
	}
	var cleanAudits int
	if err := env.store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM identity_audit_logs WHERE action = ? AND from_uid = ?`,
		store.IdentityActionCleanup, "uid-old",
	).Scan(&cleanAudits); err != nil || cleanAudits != 1 {
		t.Fatalf("应写入一条清理审计: %v %d", err, cleanAudits)
	}
}

// 令牌声明携带 uid 与 scope，bind_only 只属于待补认证角色。
func TestSessionTokenCarriesUIDAndScope(t *testing.T) {
	env := newTestEnv(t)

	pendingToken := pendingSession(t, env, "wechat_abc")
	claims, err := env.issuer.Parse(pendingToken)
	if err != nil {
		t.Fatalf("解析待补认证令牌失败: %v", err)
	}
	if claims.Scope != auth.ScopeBindOnly || claims.UID != "uid-wechat_abc" {
		t.Fatalf("待补认证令牌应带 uid 与 bind_only: %+v", claims)
	}

	loginToken, _ := login(t, env.router, "ST-good")
	fullClaims, err := env.issuer.Parse(loginToken)
	if err != nil {
		t.Fatalf("解析正式令牌失败: %v", err)
	}
	if fullClaims.Scope != auth.ScopeFull || fullClaims.UID == "" {
		t.Fatalf("正式令牌应带 uid 与 full 作用域: %+v", fullClaims)
	}
	if fullClaims.Subject != fullClaims.UID {
		t.Fatalf("sub 应等于 uid: sub=%q uid=%q", fullClaims.Subject, fullClaims.UID)
	}
}

const serviceURL = "https://bkjw.njust.edu.cn/index"

// 携带 X-UserCenter-Token 的校园直登：学号空闲时绑定到官方令牌对应的账号，
// 不得再按学号新建账号。
func TestCampusLoginUserCenterTokenBindsFreshStudent(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.identity.wechat["wechat_abc"] = "openid-new"
	env.identity.userCenterTokens["uc-wechat-abc"] = &identity.Account{
		ID: "uid-wechat_abc", Name: "wechat_abc", WeChat: "openid-new",
	}

	status, response := callWithHeaders(t, env.router, http.MethodPost, "/api/auth/campus-login",
		map[string]string{"ticket": "ST-student", "service": serviceURL},
		map[string]string{"X-UserCenter-Token": "uc-wechat-abc"})
	if status != http.StatusOK || !response.OK {
		t.Fatalf("携带官方令牌的校园直登应成功: %d %+v", status, response.Error)
	}
	data := decodeData(t, response)
	token, _ := data["token"].(string)
	claims, err := env.issuer.Parse(token)
	if err != nil {
		t.Fatalf("解析登录令牌失败: %v", err)
	}
	if claims.UID != "uid-wechat_abc" || claims.StudentID != "2026000002" {
		t.Fatalf("应绑定到官方令牌账号 uid: uid=%q sid=%q", claims.UID, claims.StudentID)
	}
	if _, exists := env.identity.users["2026000002"]; exists {
		t.Fatal("按学号新建了第二个账号")
	}
	if len(env.identity.users) != 1 {
		t.Fatalf("账号中心应只有 1 个账号，实际 %v", env.identity.users)
	}
	profile, err := env.store.GetProfile(ctx, "2026000002")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.UID != "uid-wechat_abc" || profile.CasdoorUser != "wechat_abc" || !profile.IsPrimary {
		t.Fatalf("档案未绑定到官方令牌账号: %+v", profile)
	}
	active, _ := env.store.CountUsersByStatus(ctx, store.UserStatusActive)
	if active != 1 {
		t.Fatalf("应有 1 个 active 账号，实际 %d", active)
	}
}

// 携带 X-UserCenter-Token 的校园直登：学号属于已有账号时，把官方令牌账号并入原 uid。
func TestCampusLoginUserCenterTokenMergesIntoExistingStudent(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	login(t, env.router, "ST-good")
	env.identity.wechat["wechat_new"] = "openid-new"
	env.identity.userCenterTokens["uc-wechat-new"] = &identity.Account{
		ID: "uid-wechat_new", Name: "wechat_new", WeChat: "openid-new",
	}

	status, response := callWithHeaders(t, env.router, http.MethodPost, "/api/auth/campus-login",
		map[string]string{"ticket": "ST-good-verify", "service": serviceURL},
		map[string]string{"X-UserCenter-Token": "uc-wechat-new"})
	if status != http.StatusOK || !response.OK {
		t.Fatalf("携带官方令牌的归并登录失败: %d %+v", status, response.Error)
	}
	data := decodeData(t, response)
	claims, err := env.issuer.Parse(data["token"].(string))
	if err != nil {
		t.Fatalf("解析合并后的令牌失败: %v", err)
	}
	if claims.UID != "uid-2026000001" || claims.StudentID != "2026000001" {
		t.Fatalf("应合并回原 uid: uid=%q sid=%q", claims.UID, claims.StudentID)
	}
	tempUser, err := env.store.GetUser(ctx, "uid-wechat_new")
	if err != nil {
		t.Fatalf("临时账号记录应保留: %v", err)
	}
	if tempUser.Status != store.UserStatusMerged || tempUser.MergedInto != "uid-2026000001" {
		t.Fatalf("临时账号应标 merged: %+v", tempUser)
	}
	if !env.identity.deleted["wechat_new"] || env.identity.wechat["wechat_new"] != "" {
		t.Fatal("临时账号及其社交绑定应清理")
	}
	if env.identity.wechat["2026000001"] != "openid-new" {
		t.Fatalf("微信绑定应并入原账号: %q", env.identity.wechat["2026000001"])
	}
	if env.identity.markOf("2026000001") != "2026000001" {
		t.Fatalf("原账号应刷新核验标记: %q", env.identity.markOf("2026000001"))
	}
	audits, err := env.store.IdentityAuditsByStudent(ctx, "2026000001", 10)
	if err != nil || len(audits) == 0 || audits[0].Action != store.IdentityActionMerge {
		t.Fatalf("应写入合并审计: %v %+v", err, audits)
	}
	active, _ := env.store.CountUsersByStatus(ctx, store.UserStatusActive)
	merged, _ := env.store.CountUsersByStatus(ctx, store.UserStatusMerged)
	if active != 1 || merged != 1 {
		t.Fatalf("账号状态统计错误: active=%d merged=%d", active, merged)
	}
}

// 同时带本地待补认证令牌与官方令牌时，以本地令牌为准。
func TestCampusLoginPrefersPendingBearerOverUserCenterToken(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	pendingToken := pendingSession(t, env, "wechat_abc")
	env.identity.wechat["other_user"] = "openid-other"
	env.identity.userCenterTokens["uc-other"] = &identity.Account{
		ID: "uid-other_user", Name: "other_user", WeChat: "openid-other",
	}

	status, response := callWithHeaders(t, env.router, http.MethodPost, "/api/auth/campus-login",
		map[string]string{"ticket": "ST-student", "service": serviceURL},
		map[string]string{
			"Authorization":      "Bearer " + pendingToken,
			"X-UserCenter-Token": "uc-other",
		})
	if status != http.StatusOK || !response.OK {
		t.Fatalf("同时携带两种令牌的登录失败: %d %+v", status, response.Error)
	}
	profile, err := env.store.GetProfile(ctx, "2026000002")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.UID != "uid-wechat_abc" || profile.CasdoorUser != "wechat_abc" {
		t.Fatalf("应以本地待补令牌账号为准，实际: %+v", profile)
	}
	if env.identity.deleted["other_user"] {
		t.Fatal("官方令牌对应的账号不应被合并或删除")
	}
	if _, err := env.store.GetUser(ctx, "uid-other_user"); err == nil {
		t.Fatal("官方令牌对应的账号不应在本库建档")
	}
}

// 官方令牌无效时返回 401，不创建任何账号或档案。
func TestCampusLoginRejectsInvalidUserCenterToken(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	status, response := callWithHeaders(t, env.router, http.MethodPost, "/api/auth/campus-login",
		map[string]string{"ticket": "ST-good", "service": serviceURL},
		map[string]string{"X-UserCenter-Token": "bad-token"})
	if status != http.StatusUnauthorized {
		t.Fatalf("无效官方令牌应返回 401，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeUnauthorized {
		t.Fatalf("错误码应为 unauthorized: %+v", response.Error)
	}
	if _, err := env.store.GetProfile(ctx, "2026000001"); err == nil {
		t.Fatal("无效官方令牌不应创建档案")
	}
	if count, _ := env.store.CountUsersByStatus(ctx, store.UserStatusActive); count != 0 {
		t.Fatalf("无效官方令牌不应创建账号: %d", count)
	}
}
