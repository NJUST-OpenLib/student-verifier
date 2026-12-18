package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/store"
)

var sixDigits = regexp.MustCompile(`[0-9]{6}`)

// pendingSession 签发一个待补认证会话，模拟账号中心登录但未绑定学号的用户。
func pendingSession(t *testing.T, env *testEnv, casdoorUser string) string {
	t.Helper()
	token, _, err := env.issuer.IssueSession(auth.Session{
		UID:         env.identity.accountID(casdoorUser),
		CasdoorUser: casdoorUser,
		Role:        auth.RolePending,
	}, time.Hour)
	if err != nil {
		t.Fatalf("签发待补认证令牌失败: %v", err)
	}
	return token
}

func decodeData(t *testing.T, response apiResponse) map[string]any {
	t.Helper()
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析响应数据失败: %v", err)
	}
	return data
}

func rawCall(t *testing.T, router *gin.Engine, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
	return recorder
}

func TestCampusLoginAcceptsRawURL(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-good",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("回跳地址登录失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["token"] == "" {
		t.Fatal("登录响应缺少 token")
	}
}

// 档案接口需回报微信与 QQ 的绑定状态，供前端徽标展示。
func TestProfileReportsSocialBindings(t *testing.T) {
	env := newTestEnv(t)
	env.identity.wechat[testAdminID] = "wx-openid"

	token, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodGet, "/api/user/profile", nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("读取档案失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	bindings, _ := data["bindings"].(map[string]any)
	if bindings["wechatBound"] != true {
		t.Fatalf("微信绑定状态错误: %+v", bindings)
	}
	if bindings["qqBound"] != false {
		t.Fatalf("QQ 未绑定时应为 false: %+v", bindings)
	}
}

func TestCampusLoginRejectsForeignHostRawURL(t *testing.T) {
	env := newTestEnv(t)

	status, _ := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"rawUrl": "https://evil.example.com/index?ticket=ST-good",
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("非白名单域名应当被拒绝，实际状态码 %d", status)
	}
}

func TestVerifySchoolTicketBindsPendingSession(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "wechat_abc")

	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-student",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("补认证失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["token"] == "" || data["token"] == token {
		t.Fatal("补认证应当返回新的会话令牌")
	}
	if data["casdoorSynced"] != true {
		t.Fatalf("应当回写账号中心核验状态: %v", data["casdoorSynced"])
	}
	student, _ := data["student"].(map[string]any)
	if student["studentId"] != "2026000002" {
		t.Fatalf("学号错误: %v", student["studentId"])
	}
	if student["role"] != auth.RoleStudent {
		t.Fatalf("角色错误: %v", student["role"])
	}
	if env.identity.markOf("wechat_abc") != "2026000002" {
		t.Fatalf("账号中心回写内容错误: %q", env.identity.markOf("wechat_abc"))
	}
	if source := env.identity.markSourceOf("wechat_abc"); source != identity.VerifiedBySchoolAuth {
		t.Fatalf("核验来源错误: %q", source)
	}
	// 补认证必须复用会话里的账号中心账号，不能按学号另建一个。
	if _, exists := env.identity.users["2026000002"]; exists {
		t.Fatal("补认证按学号新建了账号，同一学生被分裂成两个账号中心账号")
	}

	// 新令牌应当可以访问用户中心，且不再是待补认证状态。
	status, profile := call(t, env.router, http.MethodGet, "/api/user/profile", nil, data["token"].(string))
	if status != http.StatusOK {
		t.Fatalf("新令牌访问档案失败: %d", status)
	}
	profileData := decodeData(t, profile)
	if profileData["pending"] != false {
		t.Fatalf("补认证后不应处于待补认证状态: %v", profileData["pending"])
	}
}

// 已登录用户用新学号票据核验时视为升学：uid 不变，主学号切换，旧学号归档。
func TestVerifySchoolTicketUpgradesStudentID(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-good")
	ctx := context.Background()

	before, err := env.store.GetProfile(ctx, testAdminID)
	if err != nil {
		t.Fatalf("读取原档案失败: %v", err)
	}

	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"ticket":  "ST-student",
		"service": "https://bkjw.njust.edu.cn/index",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("升学换学号应当成功，实际状态码 %d，错误 %+v", status, response.Error)
	}
	data := decodeData(t, response)
	if data["token"] == "" {
		t.Fatal("升学后应返回新会话令牌")
	}
	student, _ := data["student"].(map[string]any)
	if student["studentId"] != "2026000002" {
		t.Fatalf("新学号错误: %v", student["studentId"])
	}

	claims, err := env.issuer.Parse(data["token"].(string))
	if err != nil {
		t.Fatalf("解析新令牌失败: %v", err)
	}
	if claims.UID != before.UID || claims.StudentID != "2026000002" {
		t.Fatalf("升学后 uid 应不变、学号应切换，实际 uid=%q sid=%q", claims.UID, claims.StudentID)
	}

	newProfile, err := env.store.GetProfile(ctx, "2026000002")
	if err != nil {
		t.Fatalf("读取新档案失败: %v", err)
	}
	if newProfile.UID != before.UID || !newProfile.IsPrimary || newProfile.Status != "active" {
		t.Fatalf("新档案状态错误: %+v", newProfile)
	}
	oldProfile, err := env.store.GetProfile(ctx, testAdminID)
	if err != nil {
		t.Fatalf("读取旧档案失败: %v", err)
	}
	if oldProfile.IsPrimary || oldProfile.Status != "graduated" {
		t.Fatalf("旧学号应归档为 graduated，实际: %+v", oldProfile)
	}
	audits, err := env.store.IdentityAuditsByStudent(ctx, "2026000002", 10)
	if err != nil || len(audits) == 0 || audits[0].Action != store.IdentityActionUpgradeSID {
		t.Fatalf("应写入 upgrade_sid 审计，实际: %v %+v", err, audits)
	}
	if len(env.identity.upgrades) != 1 {
		t.Fatalf("应同步一次升学属性，实际 %v", env.identity.upgrades)
	}
}

// 新学号已被其他账号占用时，升学必须被拒绝。
func TestVerifySchoolTicketUpgradeRejectsOccupiedStudentID(t *testing.T) {
	env := newTestEnv(t)
	seedBinding(t, env, "2026000002", "other_user")
	token, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"ticket":  "ST-student",
		"service": "https://bkjw.njust.edu.cn/index",
	}, token)
	if status != http.StatusConflict {
		t.Fatalf("新学号被占用应返回 409，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeStudentIDAlreadyBound {
		t.Fatalf("错误码应为 STUDENT_ID_ALREADY_BOUND: %+v", response.Error)
	}
}

func TestVerifySchoolTicketRejectsReusedTicket(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "wechat_abc")

	body := map[string]string{"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-student"}
	if status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", body, token); status != http.StatusOK {
		t.Fatalf("首次补认证失败: %d %+v", status, response.Error)
	}

	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", body, token)
	if status != http.StatusConflict {
		t.Fatalf("重复提交应当返回 409，实际状态码 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeConflict {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestVerifySchoolTicketRejectsOccupiedCasdoorAccount(t *testing.T) {
	env := newTestEnv(t)
	seedBinding(t, env, "2026000001", "wechat_abc")

	token := pendingSession(t, env, "wechat_abc")
	status, response := call(t, env.router, http.MethodPost, "/api/verify/school/ticket", map[string]string{
		"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-student",
	}, token)
	if status != http.StatusConflict {
		t.Fatalf("账号已占用应当返回 409，实际状态码 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeConflict {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestPendingSessionCannotSetPassword(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "wechat_abc")

	status, response := call(t, env.router, http.MethodPost, "/api/user/set-password", map[string]string{
		"password":        "abc12345",
		"confirmPassword": "abc12345",
	}, token)
	if status != http.StatusForbidden {
		t.Fatalf("待补认证会话应当被拒绝，实际状态码 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeNeedBindStudentID {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestPendingProfileReportsPendingState(t *testing.T) {
	env := newTestEnv(t)
	env.identity.wechat["wechat_abc"] = "wx-openid"
	token := pendingSession(t, env, "wechat_abc")

	status, response := call(t, env.router, http.MethodGet, "/api/user/profile", nil, token)
	if status != http.StatusOK {
		t.Fatalf("读取档案失败: %d", status)
	}
	data := decodeData(t, response)
	if data["pending"] != true {
		t.Fatalf("应当返回待补认证状态: %v", data["pending"])
	}
	if data["student"] != nil {
		t.Fatalf("待补认证会话不应返回学生档案: %v", data["student"])
	}
	if data["casdoorUser"] != "wechat_abc" {
		t.Fatalf("账号中心账号错误: %v", data["casdoorUser"])
	}
	// 待补认证会话同样要带齐四个绑定键，徽标才能如实展示已绑定的社交账号。
	bindings, _ := data["bindings"].(map[string]any)
	for _, key := range []string{"schoolBound", "emailBound", "wechatBound", "qqBound"} {
		if _, ok := bindings[key]; !ok {
			t.Fatalf("待补认证档案缺少 %s: %+v", key, bindings)
		}
	}
	if bindings["wechatBound"] != true || bindings["qqBound"] != false {
		t.Fatalf("社交绑定状态错误: %+v", bindings)
	}
}

func TestEmailBindingUpgradesPendingSession(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "qq_def")

	status, response := call(t, env.router, http.MethodPost, "/api/verify/email/send", map[string]string{
		"studentId": "2026000003",
	}, token)
	if status != http.StatusOK {
		t.Fatalf("发送验证码失败: %d %+v", status, response.Error)
	}

	body := env.mailer.lastMessage().Body
	code := sixDigits.FindString(body)
	if code == "" {
		t.Fatalf("邮件正文未包含验证码: %s", body)
	}

	status, response = call(t, env.router, http.MethodPost, "/api/verify/email/confirm", map[string]string{
		"studentId": "2026000003",
		"code":      code,
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("确认验证码失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["emailVerified"] != true {
		t.Fatal("应当标记邮箱已验证")
	}
	newToken, _ := data["token"].(string)
	if newToken == "" {
		t.Fatal("补认证成功后应当返回新令牌")
	}
	if env.identity.markOf("qq_def") != "2026000003" {
		t.Fatalf("账号中心回写内容错误: %q", env.identity.markOf("qq_def"))
	}
	if source := env.identity.markSourceOf("qq_def"); source != identity.VerifiedByEduEmail {
		t.Fatalf("核验来源错误: %q", source)
	}
	if _, exists := env.identity.users["2026000003"]; exists {
		t.Fatal("邮箱绑定按学号新建了账号，同一学生被分裂成两个账号中心账号")
	}

	status, profile := call(t, env.router, http.MethodGet, "/api/user/profile", nil, newToken)
	if status != http.StatusOK {
		t.Fatalf("新令牌访问档案失败: %d", status)
	}
	profileData := decodeData(t, profile)
	if profileData["pending"] != false {
		t.Fatal("邮箱补认证后不应处于待补认证状态")
	}
}

func TestEmailSendRejectsForeignEmail(t *testing.T) {
	env := newTestEnv(t)
	token := pendingSession(t, env, "qq_def")

	status, _ := call(t, env.router, http.MethodPost, "/api/verify/email/send", map[string]string{
		"studentId": "2026000003",
		"email":     "someone@example.com",
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("非教育邮箱应当被拒绝，实际状态码 %d", status)
	}
}

func TestOAuthLoginURLReturnsAuthorizeURL(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodGet, "/api/auth/login-url", nil, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("获取授权地址失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	authorizeURL, _ := data["authorizeUrl"].(string)
	for _, fragment := range []string{
		"https://auth2.example.com/login/oauth/authorize",
		"client_id=client-id",
		"redirect_uri=http%3A%2F%2Flocalhost%3A8080%2Fapi%2Fauth%2Fcallback",
		"state=",
	} {
		if !strings.Contains(authorizeURL, fragment) {
			t.Fatalf("授权地址缺少片段 %q: %s", fragment, authorizeURL)
		}
	}
	if data["expiresIn"].(float64) <= 0 {
		t.Fatalf("有效期错误: %v", data["expiresIn"])
	}
}

func TestOAuthCallbackRejectsUnknownState(t *testing.T) {
	env := newTestEnv(t)

	recorder := rawCall(t, env.router, http.MethodGet, "/api/auth/callback?code=abc&state=unknown")
	if recorder.Code != http.StatusFound {
		t.Fatalf("应当重定向，实际状态码 %d", recorder.Code)
	}
	location := recorder.Header().Get("Location")
	if !strings.Contains(location, "oauthError=") {
		t.Fatalf("重定向地址应当带错误信息: %s", location)
	}
}

func TestOAuthExchangeRejectsUnknownCode(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", map[string]string{
		"code": "not-exist",
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("未知换取码应当被拒绝，实际状态码 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeInvalidRequest {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestOAuthExchangeIssuesBoundSession(t *testing.T) {
	env := newTestEnv(t)
	seedBinding(t, env, "2026000001", "wechat_abc")
	env.handlers.cache.Set(codeCachePrefix+"code-bound", oauthLogin{Name: "wechat_abc", ID: env.identity.accountID("wechat_abc")}, time.Minute)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", map[string]string{
		"code": "code-bound",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("换取登录态失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["pending"] != false {
		t.Fatalf("已绑定账号应当返回正式会话: %v", data["pending"])
	}
	student, _ := data["student"].(map[string]any)
	if student["studentId"] != "2026000001" {
		t.Fatalf("学号错误: %v", student["studentId"])
	}
}

func TestOAuthExchangeIssuesPendingSession(t *testing.T) {
	env := newTestEnv(t)
	env.handlers.cache.Set(codeCachePrefix+"code-pending", "wechat_abc", time.Minute)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", map[string]string{
		"code": "code-pending",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("换取登录态失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["pending"] != true {
		t.Fatalf("未绑定账号应当返回待补认证会话: %v", data["pending"])
	}
	if data["student"] != nil {
		t.Fatalf("未绑定账号不应返回学生档案: %v", data["student"])
	}
	if data["casdoorUser"] != "wechat_abc" {
		t.Fatalf("账号中心账号错误: %v", data["casdoorUser"])
	}
}

// 账号名恰好等于某个学号时，也不得按学号认领该学生的档案（防止昵称碰撞越权）。
func TestOAuthExchangeNeverTreatsAccountNameAsStudentID(t *testing.T) {
	env := newTestEnv(t)
	seedBinding(t, env, "2026000001", "wechat_abc")
	env.handlers.cache.Set(codeCachePrefix+"code-collision", "2026000001", time.Minute)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", map[string]string{
		"code": "code-collision",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("换取登录态失败: %d %+v", status, response.Error)
	}

	data := decodeData(t, response)
	if data["pending"] != true {
		t.Fatalf("账号名等于学号时不得认领学号档案，应当为待补认证: %v", data["pending"])
	}
	if data["student"] != nil {
		t.Fatalf("待补认证不应返回学生档案: %v", data["student"])
	}

	// 用该待补认证令牌读取档案，不能看到被碰撞学号的任何信息。
	profile := loadProfile(t, env, data["token"].(string))
	if !profile.Pending {
		t.Fatal("碰撞账号必须停留在待补认证状态")
	}
	if profile.Student != nil {
		t.Fatalf("碰撞账号不得读取到学号档案: %+v", profile.Student)
	}
}

func TestOAuthExchangeCodeIsSingleUse(t *testing.T) {
	env := newTestEnv(t)
	env.handlers.cache.Set(codeCachePrefix+"code-once", "wechat_abc", time.Minute)

	body := map[string]string{"code": "code-once"}
	if status, response := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", body, ""); status != http.StatusOK {
		t.Fatalf("首次换取失败: %d %+v", status, response.Error)
	}

	status, _ := call(t, env.router, http.MethodPost, "/api/auth/oauth-exchange", body, "")
	if status != http.StatusBadRequest {
		t.Fatalf("一次性换取码不应重复使用，实际状态码 %d", status)
	}
}
