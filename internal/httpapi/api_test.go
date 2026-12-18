package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/db"
	"github.com/njust-store/student-verifier/internal/identity"
	mailer "github.com/njust-store/student-verifier/internal/mail"
	"github.com/njust-store/student-verifier/internal/schoolauth"
	"github.com/njust-store/student-verifier/internal/settings"
	"github.com/njust-store/student-verifier/internal/store"
)

const testAdminID = "2026000001"

type fakeIdentity struct {
	mu           sync.Mutex
	users        map[string]identity.Student
	passwords    map[string]string
	marked       map[string]string
	markSource   map[string]string
	accounts     map[string]string
	displayNames map[string]string
	customPwd    map[string]bool
	wechat       map[string]string
	qq           map[string]string
	deleted      map[string]bool
	upgrades     []string
	// userCenterTokens 把官方访问令牌映射到其标识的账号，供 X-UserCenter-Token 用例。
	userCenterTokens map[string]*identity.Account
	profileErr       error
	fail             bool
}

func newFakeIdentity() *fakeIdentity {
	return &fakeIdentity{
		users:            make(map[string]identity.Student),
		passwords:        make(map[string]string),
		marked:           make(map[string]string),
		markSource:       make(map[string]string),
		accounts:         make(map[string]string),
		displayNames:     make(map[string]string),
		customPwd:        make(map[string]bool),
		wechat:           make(map[string]string),
		qq:               make(map[string]string),
		deleted:          make(map[string]bool),
		userCenterTokens: make(map[string]*identity.Account),
	}
}

// VerifyUserCenterToken 模拟校验用户中心官方访问令牌并返回其账号。
func (f *fakeIdentity) VerifyUserCenterToken(_ context.Context, rawToken string) (*identity.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("上游不可用")
	}
	account, ok := f.userCenterTokens[rawToken]
	if !ok || account == nil {
		return nil, errors.New("用户中心令牌验签失败")
	}
	return account, nil
}

// accountID 返回测试账号的稳定 uid（模拟 Casdoor 内部用户 Id）。
func (f *fakeIdentity) accountID(casdoorUser string) string {
	return "uid-" + casdoorUser
}

func (f *fakeIdentity) EnsureStudent(_ context.Context, student identity.Student) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return false, "", errors.New("上游不可用")
	}
	account := student.CasdoorUser
	if account == "" {
		account = student.StudentID
	}
	if _, exists := f.users[account]; exists {
		return false, "", nil
	}
	f.users[account] = student
	return true, "temp-password", nil
}

func (f *fakeIdentity) SetPassword(_ context.Context, studentID, newPassword string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.passwords[studentID] = newPassword
	return nil
}

func (f *fakeIdentity) Exists(_ context.Context, studentID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, exists := f.users[studentID]
	return exists, nil
}

// MarkVerified 记录回写的核验标签与来源，供补认证测试断言。
func (f *fakeIdentity) MarkVerified(_ context.Context, casdoorUser, studentID, verifiedBy string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.marked[casdoorUser] = studentID
	f.markSource[casdoorUser] = verifiedBy
	return nil
}

// ExchangeCode 用测试预设的授权码换取账号中心账号。
func (f *fakeIdentity) ExchangeCode(_ context.Context, code string) (*identity.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("上游不可用")
	}
	name, exists := f.accounts[code]
	if !exists {
		return nil, errors.New("授权码无效")
	}
	return &identity.Account{
		ID:     f.accountID(name),
		Name:   name,
		WeChat: f.wechat[name],
		QQ:     f.qq[name],
	}, nil
}

func (f *fakeIdentity) markOf(casdoorUser string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.marked[casdoorUser]
}

// markSourceOf 返回回写时记录的核验来源。
func (f *fakeIdentity) markSourceOf(casdoorUser string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.markSource[casdoorUser]
}

// Profile 返回账号中心账号快照，昵称与密码状态取自测试注入的映射。
func (f *fakeIdentity) Profile(_ context.Context, casdoorUser string) (*identity.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.profileErr != nil {
		return nil, f.profileErr
	}
	if f.fail {
		return nil, errors.New("上游不可用")
	}
	return &identity.Account{
		ID:          f.accountID(casdoorUser),
		Name:        casdoorUser,
		DisplayName: f.displayNames[casdoorUser],
		AvatarURL:   "https://cdn.example.com/" + casdoorUser + ".png",
		WeChat:      f.wechat[casdoorUser],
		QQ:          f.qq[casdoorUser],
		Properties: map[string]string{
			"has_custom_password": boolText(f.customPwd[casdoorUser]),
		},
	}, nil
}

// UpdateDisplayName 记录昵称写回结果，供测试断言。
func (f *fakeIdentity) UpdateDisplayName(_ context.Context, casdoorUser, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.displayNames[casdoorUser] = displayName
	return nil
}

// MarkCustomPassword 记录密码标记，供测试断言下游可见状态。
func (f *fakeIdentity) MarkCustomPassword(_ context.Context, casdoorUser string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.customPwd[casdoorUser] = true
	return nil
}

// DetachForMerge 清空临时账号的核验标记、社交绑定与自定义密码标记。
func (f *fakeIdentity) DetachForMerge(_ context.Context, casdoorUser string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	delete(f.marked, casdoorUser)
	delete(f.markSource, casdoorUser)
	delete(f.wechat, casdoorUser)
	delete(f.qq, casdoorUser)
	delete(f.customPwd, casdoorUser)
	return nil
}

// AttachSocial 把社交绑定写到目标账号。
func (f *fakeIdentity) AttachSocial(_ context.Context, casdoorUser, wechat, qq string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	if wechat != "" {
		f.wechat[casdoorUser] = wechat
	}
	if qq != "" {
		f.qq[casdoorUser] = qq
	}
	return nil
}

// DeleteAccount 记录临时账号已被删除。
func (f *fakeIdentity) DeleteAccount(_ context.Context, casdoorUser string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.deleted[casdoorUser] = true
	delete(f.users, casdoorUser)
	delete(f.displayNames, casdoorUser)
	return nil
}

// RecordStudentUpgrade 记录学号升级后的账号属性同步。
func (f *fakeIdentity) RecordStudentUpgrade(_ context.Context, casdoorUser, newStudentID, oldStudentID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("上游不可用")
	}
	f.upgrades = append(f.upgrades, casdoorUser+":"+oldStudentID+">"+newStudentID)
	return nil
}

func (f *fakeIdentity) nicknameOf(casdoorUser string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.displayNames[casdoorUser]
}

func (f *fakeIdentity) hasCustomPassword(casdoorUser string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.customPwd[casdoorUser]
}

type captureMailer struct {
	mu    sync.Mutex
	count int
	last  mailer.Message
	fail  bool
}

func (m *captureMailer) Send(_ context.Context, _ settings.SMTPConfig, msg mailer.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("发信失败")
	}
	m.count++
	m.last = msg
	return nil
}

func (m *captureMailer) lastMessage() mailer.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last
}

type testEnv struct {
	router   *gin.Engine
	handlers *Handlers
	settings *settings.Service
	store    *store.Store
	identity *fakeIdentity
	mailer   *captureMailer
	issuer   *auth.Issuer
	casURL   string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()

	casServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ticket := r.URL.Query().Get("ticket")
		w.Header().Set("Content-Type", "application/json")
		switch ticket {
		case "ST-good", "ST-good-second", "ST-good-verify":
			io.WriteString(w, `{"serviceResponse":{"authenticationSuccess":{"user":"2026000001","attributes":{"cn":"张三"}}}}`)
		case "ST-student", "ST-student-second":
			io.WriteString(w, `{"serviceResponse":{"authenticationSuccess":{"user":"2026000002","attributes":{}}}}`)
		default:
			io.WriteString(w, `{"serviceResponse":{"authenticationFailure":{"code":"INVALID_TICKET","description":"expired"}}}`)
		}
	}))
	t.Cleanup(casServer.Close)

	workDir, err := os.MkdirTemp("", "student-verifier-api-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	handle, err := db.Open(ctx, filepath.Join(workDir, "api.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() {
		handle.Close()
		removeWithRetry(workDir)
	})
	if err := db.Migrate(ctx, handle); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	settingsService, err := settings.New(ctx, handle, config.SettingsSeed{
		SchoolAuthBaseURL:  casServer.URL,
		AllowedSchoolHosts: []string{"bkjw.njust.edu.cn"},
		EmailSuffix:        "@njust.edu.cn",
		SMTPHost:           "smtp.example.com",
		SMTPPort:           465,
		SMTPUsername:       "noreply@njust.store",
		SMTPPassword:       "smtp-secret",
		SMTPFrom:           "南理工校园账号中心 <noreply@njust.store>",
	}, nil)
	if err != nil {
		t.Fatalf("初始化配置失败: %v", err)
	}
	if err := settingsService.Set(ctx, settings.KeySMTPMockEnabled, "true"); err != nil {
		t.Fatalf("开启 Mock 失败: %v", err)
	}

	cfg := &config.Config{
		AppEnv:          config.EnvDevelopment,
		Port:            8080,
		PublicBaseURL:   "http://localhost:8080",
		SessionSecret:   "0123456789abcdef0123456789abcdef",
		AdminStudentIDs: []string{testAdminID},
		Casdoor: config.Casdoor{
			Endpoint:     "https://auth2.example.com",
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Organization: "built-in",
			Application:  "student-verifier",
		},
	}

	issuer, err := auth.NewIssuer(cfg.SessionSecret, "student-verifier")
	if err != nil {
		t.Fatalf("创建签发器失败: %v", err)
	}

	provider := newFakeIdentity()
	capture := &captureMailer{}
	env := &testEnv{
		settings: settingsService,
		store:    store.New(handle),
		identity: provider,
		mailer:   capture,
		issuer:   issuer,
		casURL:   casServer.URL,
	}

	engine, handlers := newEngine(Deps{
		Config:     cfg,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Settings:   settingsService,
		Store:      env.store,
		Tokens:     issuer,
		Identity:   provider,
		Mailer:     capture,
		SchoolAuth: schoolauth.NewValidator(schoolauth.StaticBaseURL(casServer.URL), 3*time.Second),
		Version:    "test",
	})
	env.router = engine
	env.handlers = handlers
	return env
}

type apiResponse struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func call(t *testing.T, router *gin.Engine, method, path string, body any, token string) (int, apiResponse) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(payload)
	}

	request := httptest.NewRequest(method, path, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	var parsed apiResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("解析响应失败: %v，响应体: %s", err, recorder.Body.String())
	}
	return recorder.Code, parsed
}

// callWithHeaders 发送可自定义请求头的请求，供 X-UserCenter-Token 等用例使用。
func callWithHeaders(t *testing.T, router *gin.Engine, method, path string, body any, headers map[string]string) (int, apiResponse) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(payload)
	}
	request := httptest.NewRequest(method, path, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	var parsed apiResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("解析响应失败: %v，响应体: %s", err, recorder.Body.String())
	}
	return recorder.Code, parsed
}

func login(t *testing.T, router *gin.Engine, ticket string) (string, map[string]any) {
	t.Helper()
	status, response := call(t, router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":  ticket,
		"service": "https://bkjw.njust.edu.cn/index",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("登录失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	token, _ := data["token"].(string)
	if token == "" {
		t.Fatal("登录响应缺少 token")
	}
	return token, data
}

// seedBinding 预置一条学号与账号中心账号的绑定（含 users、uid 与主档案）。
func seedBinding(t *testing.T, env *testEnv, studentID, casdoorUser string) {
	t.Helper()
	ctx := context.Background()
	uid := env.identity.accountID(casdoorUser)
	if _, err := env.store.EnsureUserWithStatus(ctx, uid, casdoorUser, store.UserStatusActive); err != nil {
		t.Fatalf("预置账号记录失败: %v", err)
	}
	if _, _, err := env.store.BindProfile(ctx, store.ProfileBinding{
		StudentID:     studentID,
		UID:           uid,
		CasdoorUser:   casdoorUser,
		Email:         studentID + "@njust.edu.cn",
		EmailVerified: true,
	}); err != nil {
		t.Fatalf("预置账号绑定失败: %v", err)
	}
}

func TestHealthz(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodGet, "/healthz", nil, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("健康检查失败: %d", status)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析健康检查响应失败: %v", err)
	}
	if data["status"] != "ok" {
		t.Fatalf("健康状态错误: %v", data["status"])
	}
}

func TestCampusLoginCreatesAccount(t *testing.T) {
	env := newTestEnv(t)

	_, data := login(t, env.router, "ST-good")

	if created, _ := data["isNewUser"].(bool); !created {
		t.Fatal("首次登录应标记为新用户")
	}
	student, _ := data["student"].(map[string]any)
	if student["studentId"] != testAdminID {
		t.Fatalf("学号错误: %v", student["studentId"])
	}
	if student["email"] != testAdminID+"@njust.edu.cn" {
		t.Fatalf("邮箱错误: %v", student["email"])
	}
	if student["role"] != auth.RoleAdmin {
		t.Fatalf("管理员角色错误: %v", student["role"])
	}

	profile, err := env.store.GetProfile(context.Background(), testAdminID)
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.LoginCount != 1 || profile.CasdoorUser != testAdminID {
		t.Fatalf("档案写入异常: %+v", profile)
	}
}

// TestCampusLoginReusesBoundCasdoorAccount 覆盖账号归并边界：
// 学生先用微信注册得到账号中心账号 user_qs38p7，再用教育邮箱绑定学号，
// 之后在 App 端走校园直登时必须复用该账号，不得按学号新建第二个账号。
func TestCampusLoginReusesBoundCasdoorAccount(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	const boundAccount = "user_qs38p7"
	seedBinding(t, env, testAdminID, boundAccount)
	// 账号中心侧该账号由微信注册时建立，已存在。
	env.identity.users[boundAccount] = identity.Student{
		StudentID:   testAdminID,
		CasdoorUser: boundAccount,
	}

	token, data := login(t, env.router, "ST-good")

	if created, _ := data["isNewUser"].(bool); created {
		t.Fatal("复用既有账号的登录不应标记为新用户")
	}
	student, _ := data["student"].(map[string]any)
	if student["studentId"] != testAdminID {
		t.Fatalf("学号错误: %v", student["studentId"])
	}

	if _, exists := env.identity.users[testAdminID]; exists {
		t.Fatal("校园直登按学号新建了账号，同一学生被分裂成两个账号中心账号")
	}
	if len(env.identity.users) != 1 {
		t.Fatalf("账号中心账号数量应为 1，实际 %d", len(env.identity.users))
	}

	claims, err := env.issuer.Parse(token)
	if err != nil {
		t.Fatalf("解析登录令牌失败: %v", err)
	}
	if claims.StudentID != testAdminID {
		t.Fatalf("令牌学号错误: %q", claims.StudentID)
	}
	if claims.CasdoorUser != boundAccount {
		t.Fatalf("令牌账号中心账号错误: %q", claims.CasdoorUser)
	}

	profile, err := env.store.GetProfile(ctx, testAdminID)
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if profile.CasdoorUser != boundAccount {
		t.Fatalf("档案中的账号绑定被覆盖: %q", profile.CasdoorUser)
	}
	if profile.LoginCount != 2 {
		t.Fatalf("登录次数应为 2（绑定 1 次加登录 1 次），实际 %d", profile.LoginCount)
	}
}

func TestCampusLoginRejectsReplay(t *testing.T) {
	env := newTestEnv(t)

	login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":  "ST-good",
		"service": "https://bkjw.njust.edu.cn/index",
	}, "")
	if status != http.StatusConflict {
		t.Fatalf("重放应当返回 409，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeConflict {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestCampusLoginRejectsForeignService(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":  "ST-good",
		"service": "https://evil.example.com/index",
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("非白名单域名应当返回 400，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeInvalidRequest {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestCampusLoginRejectsInvalidTicket(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":  "ST-bad",
		"service": "https://bkjw.njust.edu.cn/index",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("无效票据应当返回 401，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeUnauthorized {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestProfileRequiresToken(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodGet, "/api/user/profile", nil, "")
	if status != http.StatusUnauthorized || response.Error == nil {
		t.Fatalf("缺少令牌应当返回 401，实际 %d", status)
	}

	studentToken, _ := login(t, env.router, "ST-student")
	status, response = call(t, env.router, http.MethodGet, "/api/user/profile", nil, studentToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("携带令牌应当返回 200，实际 %d", status)
	}

	status, _ = call(t, env.router, http.MethodGet, "/api/user/profile", nil, "broken.token.value")
	if status != http.StatusUnauthorized {
		t.Fatalf("非法令牌应当返回 401，实际 %d", status)
	}
}

func TestSetPasswordValidation(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	weak := []map[string]string{
		{"password": "12345678", "confirmPassword": "12345678"},
		{"password": "abcdefgh", "confirmPassword": "abcdefgh"},
		{"password": "a1", "confirmPassword": "a1"},
		{"password": "abc12345", "confirmPassword": "abc123456"},
	}
	for _, payload := range weak {
		status, _ := call(t, env.router, http.MethodPost, "/api/user/set-password", payload, token)
		if status != http.StatusBadRequest {
			t.Fatalf("弱密码 %v 应当被拒绝，实际 %d", payload["password"], status)
		}
	}

	status, response := call(t, env.router, http.MethodPost, "/api/user/set-password", map[string]string{
		"password":        "Nj2026pass",
		"confirmPassword": "Nj2026pass",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("合法密码应当设置成功，实际 %d", status)
	}
	if env.identity.passwords["2026000002"] != "Nj2026pass" {
		t.Fatal("密码未同步到身份中心")
	}
}

func TestEmailVerificationFlow(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	status, response := call(t, env.router, http.MethodPost, "/api/verify/email/send", map[string]string{}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("发送验证码失败，状态码 %d，错误 %+v", status, response.Error)
	}
	if env.mailer.count != 1 {
		t.Fatalf("应发送一封邮件，实际 %d", env.mailer.count)
	}
	if env.mailer.lastMessage().To != "2026000002@njust.edu.cn" {
		t.Fatalf("收件人错误: %s", env.mailer.lastMessage().To)
	}

	code := extractCode(t, env.mailer.lastMessage().Body)

	status, _ = call(t, env.router, http.MethodPost, "/api/verify/email/confirm", map[string]string{"code": "000000"}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("错误验证码应当返回 400，实际 %d", status)
	}

	status, response = call(t, env.router, http.MethodPost, "/api/verify/email/confirm", map[string]string{"code": code}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("正确验证码应当通过，状态码 %d，错误 %+v", status, response.Error)
	}

	status, _ = call(t, env.router, http.MethodPost, "/api/verify/email/confirm", map[string]string{"code": code}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("重复使用验证码应当返回 400，实际 %d", status)
	}

	profile, err := env.store.GetProfile(context.Background(), "2026000002")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if !profile.EmailVerified {
		t.Fatal("邮箱验证状态未落库")
	}
}

func TestEmailCodeRejectsForeignMailbox(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	status, _ := call(t, env.router, http.MethodPost, "/api/verify/email/send", map[string]string{
		"email": "someone@njust.edu.cn",
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("非本人邮箱应当被拒绝，实际 %d", status)
	}

	status, _ = call(t, env.router, http.MethodPost, "/api/verify/email/send", map[string]string{
		"email": "2026000002@example.com",
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("非教育邮箱应当被拒绝，实际 %d", status)
	}
}

func TestAdminSettingsRequiresAdminRole(t *testing.T) {
	env := newTestEnv(t)

	studentToken, _ := login(t, env.router, "ST-student")
	status, _ := call(t, env.router, http.MethodGet, "/api/admin/settings", nil, studentToken)
	if status != http.StatusForbidden {
		t.Fatalf("学生访问后台应当返回 403，实际 %d", status)
	}

	adminToken, _ := login(t, env.router, "ST-good")
	status, response := call(t, env.router, http.MethodGet, "/api/admin/settings", nil, adminToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("管理员访问后台失败，实际 %d", status)
	}

	var data struct {
		Items []settings.Item `json:"items"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析配置列表失败: %v", err)
	}
	for _, item := range data.Items {
		if item.Key == settings.KeySMTPPassword && item.Value != "" && item.Value != "******" {
			t.Fatalf("授权码未脱敏: %s", item.Value)
		}
	}
}

func TestAdminSettingsHotUpdate(t *testing.T) {
	env := newTestEnv(t)
	adminToken, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodPut, "/api/admin/settings", map[string]any{
		"items": map[string]string{
			settings.KeyEmailSuffix:     "@smail.njust.edu.cn",
			settings.KeySMTPMockEnabled: "false",
		},
	}, adminToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("热更新失败，状态码 %d，错误 %+v", status, response.Error)
	}

	if got := env.settings.EmailSuffix(context.Background()); got != "@smail.njust.edu.cn" {
		t.Fatalf("热更新未生效: %s", got)
	}
	if env.settings.SMTP(context.Background()).Mock {
		t.Fatal("Mock 开关未关闭")
	}
}

func TestAdminSettingsRejectsUnknownKey(t *testing.T) {
	env := newTestEnv(t)
	adminToken, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodPut, "/api/admin/settings", map[string]any{
		"items": map[string]string{"unknown.key": "value"},
	}, adminToken)
	if status != http.StatusBadRequest {
		t.Fatalf("未知配置键应当返回 400，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeInvalidRequest {
		t.Fatalf("错误码错误: %+v", response.Error)
	}
}

func TestAdminOverview(t *testing.T) {
	env := newTestEnv(t)
	adminToken, _ := login(t, env.router, "ST-good")

	status, response := call(t, env.router, http.MethodGet, "/api/admin/overview", nil, adminToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("概览接口失败，实际 %d", status)
	}

	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析概览响应失败: %v", err)
	}
	if students, _ := data["students"].(float64); students < 1 {
		t.Fatalf("学生统计错误: %v", data["students"])
	}
	configData, _ := data["config"].(map[string]any)
	if configData["smtpPassword"] != "true" {
		t.Fatalf("授权码状态应只返回布尔值: %v", configData["smtpPassword"])
	}
}

func TestUnknownRouteReturnsJSON(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodGet, "/api/not-exists", nil, "")
	if status != http.StatusNotFound || response.Error == nil {
		t.Fatalf("未知路由应当返回 404 JSON，实际 %d", status)
	}
}

func TestBodyLimitRejectsUnknownFields(t *testing.T) {
	env := newTestEnv(t)

	status, _ := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":  "ST-good",
		"service": "https://bkjw.njust.edu.cn/index",
		"extra":   "unexpected",
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("未知字段应当被拒绝，实际 %d", status)
	}
}

func extractCode(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`>\s*([0-9]{6})\s*<`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("未能从邮件正文提取验证码: %s", body)
	}
	return match[1]
}

// removeWithRetry 在 Windows 上重试删除临时目录，
// SQLite 关闭连接后文件句柄可能延迟释放，直接删除会报目录非空。
func removeWithRetry(dir string) {
	for attempt := 0; attempt < 20; attempt++ {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
